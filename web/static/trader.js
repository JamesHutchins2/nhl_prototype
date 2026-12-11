// Trader game page: live game state + event log. No game logic here: state comes from each line's `z`.
'use strict';

(() => {
  const MAX_ROWS = 1000;
  const P = NBA.params();
  const teams = { H: P.h || 'HOME', A: P.a || 'AWAY' };
  const $ = (id) => document.getElementById(id);

  const els = {
    callerPill: $('callerPill'), feedPill: $('feedPill'),
    teamA: $('teamA'), teamH: $('teamH'), danger: $('danger'), ft: $('ft'),
    last: $('last'), lastLbl: $('lastLbl'), lastTime: $('lastTime'),
    rows: $('rows'), log: document.querySelector('.log'),
  };

  document.title = teams.A + ' @ ' + teams.H + ' · Trader';
  $('title').textContent = teams.A + ' @ ' + teams.H;
  els.teamA.querySelector('.tri').textContent = teams.A;
  els.teamH.querySelector('.tri').textContent = teams.H;

  let bySeq = {};   // seq -> log line
  let rowBySeq = {}; // seq -> <tr> (only rows currently displayed)
  let offset = 0;   // server clock - local clock (ms), from hist.now
  let ws = null;

  function setPill(el, text, cls) {
    el.textContent = text;
    el.className = 'pill ' + cls;
  }

  function setCaller(on, since) {
    if (on) setPill(els.callerPill, 'Caller connected', 'ok');
    else setPill(els.callerPill, 'Caller disconnected' + (since ? ' since ' + NBA.fmtTime(since).slice(0, 8) : ''), 'bad');
  }

  // Render current state from the last event line (or blank state if none).
  function showState(ev) {
    const z = (ev && ev.z) || { p: '', d: '', q: 1, h: 0, a: 0, k: '', sh: 0, sa: 0, f: '', dp: '', rv: 0, pl: 0, gp: '' };
    const so = z.q === 5;
    els.teamA.querySelector('.score').textContent = z.a;
    els.teamH.querySelector('.score').textContent = z.h;
    // Lit team: possession in OT, the shooter in the shootout.
    const lit = so ? z.k : NBA.isOT(z.q) ? z.p : '';
    for (const [el, c, n] of [[els.teamA, 'A', z.sa], [els.teamH, 'H', z.sh]]) {
      el.classList.toggle('on', lit === c);
      el.querySelector('.poss').textContent = so ? 'Shooting' : 'Possession';
      el.querySelector('.so').textContent = so || n ? 'Shootout ' + (n || 0) : '';
      el.querySelector('.dpen').hidden = !(z.dp || '').includes(c);
      el.querySelector('.gpul').hidden = !(z.gp || '').includes(c);
    }
    $('qtr').textContent = NBA.qName(z.q || 1);
    els.danger.textContent = z.q <= 3 && z.d ? (z.d === 'D' ? 'Danger' : 'Safe') : '';
    els.danger.className = 'danger' + (z.q <= 3 && z.d ? (z.d === 'D' ? ' bad' : ' ok') : '');
    $('rv').textContent = z.rv ? 'Potential review' : '';
    // Puck live / dead: regulation and OT. Lines from before the toggle existed have no `pl`: show nothing.
    $('pk').textContent = so || z.pl === '' || z.pl === undefined ? '' : z.pl ? 'Puck live' : 'Puck dead';
    els.ft.textContent = so && z.f === 'S' ? 'Shot started (' + (teams[z.k] || '') + ')' : '';

    els.lastLbl.textContent = ev ? NBA.label(ev, teams, bySeq) : 'No events yet';
    els.lastTime.textContent = ev ? 'server ' + NBA.fmtTime(ev.r) : '';
    els.last.classList.toggle('undo', !!ev && ev.e === 'U');
  }

  function flash() {
    els.last.classList.remove('flash');
    void els.last.offsetWidth; // restart animation
    els.last.classList.add('flash');
  }

  // Build one table row. recv/delay only for live rows.
  function makeRow(ev, recv) {
    const tr = document.createElement('tr');
    const cells = [
      ev.s,
      NBA.label(ev, teams, bySeq),
      NBA.fmtTime(ev.t),
      NBA.fmtTime(ev.r),
      recv ? NBA.fmtTime(recv) : '',
      recv ? Math.max(0, Math.round(recv + offset - ev.r)) : '',
    ];
    for (let i = 0; i < cells.length; i++) {
      const td = document.createElement('td');
      td.textContent = cells[i];
      if (i === 0 || i === 5) td.className = 'n';
      tr.appendChild(td);
    }
    if (ev.e === 'U') tr.classList.add('undo');
    if (!recv) tr.classList.add('hist');
    rowBySeq[ev.s] = tr;
    return tr;
  }

  function onHist(m) {
    offset = m.now - Date.now();
    setCaller(!!m.caller);
    bySeq = {};
    rowBySeq = {};
    const evs = (m.ev || []).filter((x) => x && x.e);
    const undone = new Set();
    for (const ev of evs) {
      ev.z = NBA.zObj(ev.z);
      bySeq[ev.s] = ev;
      if (ev.e === 'U') undone.add(ev.x);
    }
    const frag = document.createDocumentFragment();
    for (let i = evs.length - 1; i >= 0 && evs.length - i <= MAX_ROWS; i--) {
      const tr = makeRow(evs[i], 0);
      if (undone.has(evs[i].s)) tr.classList.add('undone');
      frag.appendChild(tr);
    }
    els.rows.replaceChildren(frag);
    els.log.scrollTop = 0;
    showState(evs[evs.length - 1]);
  }

  function onEv(ev) {
    if (!ev || !ev.e || bySeq[ev.s]) return; // meta line or duplicate
    ev.z = NBA.zObj(ev.z);
    const recv = Date.now();
    bySeq[ev.s] = ev;
    if (ev.e === 'U' && rowBySeq[ev.x]) rowBySeq[ev.x].classList.add('undone');

    // Prepend without moving what the user is looking at if they have scrolled down.
    const log = els.log;
    const h0 = log.scrollHeight;
    els.rows.prepend(makeRow(ev, recv));
    if (log.scrollTop > 0) log.scrollTop += log.scrollHeight - h0;
    while (els.rows.childElementCount > MAX_ROWS) {
      const old = els.rows.lastElementChild;
      delete rowBySeq[old.firstChild.textContent];
      old.remove();
    }

    showState(ev);
    flash();
  }

  function connect() {
    setPill(els.feedPill, ws ? 'Feed reconnecting' : 'Feed connecting', 'warn');
    const q = new URLSearchParams({ g: P.g, h: P.h, a: P.a });
    const sock = new WebSocket(NBA.wsUrl('/trader/ws?' + q));
    ws = sock;
    sock.onopen = () => setPill(els.feedPill, 'Feed connected', 'ok');
    sock.onmessage = (e) => {
      let m;
      try { m = JSON.parse(e.data); } catch (_) { return; }
      if (m.k === 'hist') onHist(m);
      else if (m.k === 'ev') onEv(m.ev);
      else if (m.k === 'caller') setCaller(!!m.on, m.r);
    };
    sock.onclose = () => {
      if (ws !== sock) return;
      setPill(els.feedPill, 'Feed reconnecting', 'warn');
      setTimeout(connect, 1000);
    };
  }

  setPill(els.callerPill, 'Caller …', '');
  connect();
})();
