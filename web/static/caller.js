// Caller game page. Game logic lives in common.js (NBA.reduce); this file is UI + offline queue + transport.
// Every event frame goes out twice with identical bytes: on the WebSocket and by HTTP POST (server dedupes by seq).
// Frame = text `s,e,t,x,z` (x only for U, z = NBA.zStr snapshot). Acks: bare seq on the WebSocket, 204 on the POST.
'use strict';
(function () {
  const P = NBA.params();
  if (!P.g || !P.h || !P.a) { location.replace('/caller/'); return; }

  const teams = { H: P.h, A: P.a };
  const KEY = 'ev:' + P.g;   // full event list for the game
  const AKEY = 'ak:' + P.g;  // highest acked seq (only for the indicator before the first hist)
  const $ = (id) => document.getElementById(id);
  const other = (c) => (c === 'H' ? 'A' : c === 'A' ? 'H' : '');

  let events = load();
  let acked = +localStorage.getItem(AKEY) || 0;
  let R = NBA.reduce(events);  // {stack, st}
  let lastTap = -1e9;
  let setupLeft = 'A', inSetup = false; // sides screen: team shown on the left (not sent until CONFIRM)
  let real = null, heldHist = null;      // demo tour running: the real event list / a hist that arrived meanwhile
  let penFor = null;                     // penalty-length popup open for this team ('H' / 'A'), else null
  let gpOpen = false;                    // pulled-goalie bar opened into its two team buttons

  // ---------- storage ----------
  function load() {
    try {
      const v = JSON.parse(localStorage.getItem(KEY));
      return Array.isArray(v) ? v.sort((a, b) => a.s - b.s) : [];
    } catch (_) { return []; }
  }
  function save() {
    try { localStorage.setItem(KEY, JSON.stringify(events)); localStorage.setItem(AKEY, String(acked)); } catch (_) {}
  }
  const maxSeq = () => (events.length ? events[events.length - 1].s : 0);
  const top = () => R.stack[R.stack.length - 1];
  const store = () => real || events;    // the real event list, also while the tour shows a scripted one
  const pending = () => store().filter((x) => x.s > acked);
  function label(ev) {
    if (!ev) return '';
    try {
      const bySeq = {};
      for (const x of events) bySeq[x.s] = x;
      return NBA.label(ev, teams, bySeq);
    } catch (_) { return ev.e; }
  }

  // ---------- validity (event-code table) ----------
  function valid(e) {
    const st = R.st, q = st.q;
    if (e === 'U') return R.stack.length > 0;
    if (e === 'LA' || e === 'LH') return R.stack.length === 0; // sides: only as the first event
    if (/^Q[1-5]$/.test(e)) return +e[1] !== q;    // period select: any time
    if (q === 5) {                                 // shootout: shooter -> SHOT START -> YES / NO
      if (e === 'SH' || e === 'SA') return !st.shot && st.k !== e[1];
      if (e === 'SS') return !!st.k && !st.shot;
      if (e === 'SY' || e === 'SN') return st.shot;
      return false;
    }
    if (e === 'D1') return q <= 3 && st.d !== 'D'; // danger / safe: regulation
    if (e === 'D0') return q <= 3;                 // SAFE again while SAFE: allowed, re-sends SAFE to Ubiq
    if (e === 'H' || e === 'A') return NBA.isOT(q) && st.p !== e; // possession: OT
    if (/^DP[HA][245]$/.test(e)) return st.dp[e[2]];  // delayed penalty off, with its length: only while on
    if (e === 'PL1') return !st.pl;                  // puck live / dead toggle: regulation and OT
    if (e === 'PL0') return st.pl;
    if (/^GP[HA][01]$/.test(e)) return st.gp[e[2]] !== (e[3] === '1'); // goalie pulled / back: regulation and OT
    return /^(DP[HA][01]|RV[01]|G[HA])$/.test(e);
  }
  function codeOf(b) {
    const e = b.dataset.e;
    if (e === 'L') return 'L' + setupLeft; // CONFIRM on the sides screen
    if (e === 'DPH' || e === 'DPA') return e + (R.st.dp[e[2]] ? '0' : '1'); // toggle: on -> off, off -> on
    if (e === 'RV') return R.st.rv ? 'RV0' : 'RV1';
    if (e === 'PL') return R.st.pl ? 'PL0' : 'PL1'; // puck toggle: live -> dead, dead -> live
    if (e === 'GPH' || e === 'GPA') return e + (R.st.gp[e[2]] ? '0' : '1'); // toggle: pulled -> back, in -> pulled
    if (/^P[245]$/.test(e)) return 'DP' + (penFor || '') + e[1]; // penalty-length popup: 2 / 4 / 5 min
    return e;
  }

  // ---------- tap ----------
  function tap(code) {
    const now = performance.now();
    if (real || now - lastTap < 200 || !valid(code)) return;
    lastTap = now;
    const ev = { s: maxSeq() + 1, e: code, t: Date.now() };
    if (code === 'U') ev.x = top().s;
    penFor = null; // a length was picked: the popup closes
    gpOpen = false; // any tap closes the pulled-goalie bar back to one button
    events.push(ev);
    R = NBA.reduce(events);
    ev.z = NBA.snapshot(R.st);
    save();
    render();
    flash(ev);
    send(ev);
  }

  document.addEventListener('click', (e) => {
    const b = e.target.closest('button[data-e]');
    if (!b || b.disabled) return;
    const code = codeOf(b);
    if (/^DP[HA]0$/.test(code)) openPen(code[2]); // ending a delayed penalty: ask for its length first
    else tap(code);
  });

  // ---------- penalty-length popup (ending a delayed penalty) ----------
  function openPen(c) {
    if (real || !R.st.dp[c]) return;
    penFor = c;
    lastTap = performance.now(); // a double tap on the penalty button must not also pick a length
    render();
  }
  function closePen() { penFor = null; render(); }
  $('pcancel').addEventListener('click', closePen);

  // ---------- pulled goalie (the bar opens into one button per team; nothing is sent until a team is tapped) ----------
  $('gpb').addEventListener('click', () => {
    gpOpen = true;
    lastTap = performance.now(); // a double tap on the bar must not also hit the team button that appears under it
    render();
  });
  $('gpx').addEventListener('click', () => { gpOpen = false; render(); });
  const qSel = $('q');
  qSel.addEventListener('change', () => { tap(qSel.value); qSel.value = 'Q' + R.st.q; qSel.blur(); });
  document.addEventListener('contextmenu', (e) => e.preventDefault());
  document.addEventListener('gesturestart', (e) => e.preventDefault());

  // ---------- render ----------
  const el = { conn: $('conn'), last: $('last'), undo: $('undo'), uc: $('uc'), reg: $('reg'), so: $('so'), flash: $('flash') };
  const buttons = Array.from(document.querySelectorAll('button[data-e]'));
  $('title').textContent = $('stitle').textContent = P.a + ' @ ' + P.h;
  $('flip').addEventListener('click', () => { setupLeft = other(setupLeft); render(); });
  // Team colours (picked per matchup for contrast): fill on [data-c] buttons and the sides screen; logo + code in [data-t].
  const looks = NBA.matchLook(P.h, P.a);
  const abbr = { A: P.a, H: P.h };
  for (const btn of [...document.querySelectorAll('[data-c]'), $('sdA'), $('sdH')]) {
    const look = looks[btn.dataset.c || btn.id.slice(-1)];
    btn.classList.add('tc');
    btn.style.setProperty('--tbg', look.bg);
    btn.style.setProperty('--tfg', look.fg);
  }
  for (const name of [...document.querySelectorAll('[data-t]'), $('snA'), $('snH')]) {
    const c = name.dataset.t || name.id.slice(-1);
    name.textContent = abbr[c];
    if (!looks[c].logo) continue;
    const img = new Image();
    img.className = 'logo';
    img.alt = '';
    img.onerror = () => img.remove(); // offline / CDN down: just the team code
    img.src = looks[c].logo;
    name.prepend(img);
  }
  document.title = P.a + ' @ ' + P.h + ' · Caller';

  function render() {
    const st = R.st, p = st.p;
    // Sides screen: before the first event of a game, and again when UNDO takes the sides choice back.
    const setup = R.stack.length === 0;
    if (setup && !inSetup) { // start from the last confirmed choice, if any
      const lastL = events.filter((x) => x.e === 'LA' || x.e === 'LH').pop();
      setupLeft = lastL ? lastL.e[1] : 'A';
    }
    inSetup = setup;
    $('setup').hidden = !setup;
    $('sides').classList.toggle('flip', setupLeft === 'H');
    const flip = NBA.leftTeam(st) === 'H'; // home buttons on the left (swaps every period)
    el.reg.classList.toggle('flip', flip);
    el.so.classList.toggle('flip', flip);
    // Regulation: DANGER / SAFE on top. OT: possession cards instead. Shootout: its own board.
    const so = st.q === 5, ot = NBA.isOT(st.q);
    el.reg.hidden = so;
    el.so.hidden = !so;
    $('dz').hidden = ot;
    $('poss').hidden = !ot;
    $('dD').classList.toggle('on', st.d === 'D');
    $('dS').classList.toggle('on', st.d === 'S');
    for (const c of ['A', 'H']) {
      $('t' + c).classList.toggle('on', p === c);
      $('c' + c).textContent = p === c ? 'POSSESSION' : '';
      $('s' + c).textContent = st.sc[c];
      $('k' + c).classList.toggle('on', st.k === c);
      $('kc' + c).textContent = st.k === c ? 'SHOOTING' : '';
      $('o' + c).textContent = st.so[c];
    }
    $('ss').classList.toggle('on', st.shot);
    // Delayed penalty: names the team it is on; lit while active, with the state spelled out.
    // Potential review (header): lit while on.
    for (const c of ['A', 'H']) {
      $('dp' + c).classList.toggle('on', st.dp[c]);
      $('dpl' + c).textContent = 'DELAYED PEN ON ' + teams[c];
      $('dps' + c).textContent = st.dp[c] ? 'ACTIVE · TAP TO END' : 'OFF';
    }
    $('rv').hidden = so; // regulation and OT only, as before
    $('rv').classList.toggle('on', st.rv);
    $('rv').setAttribute('aria-pressed', String(st.rv));
    // Puck toggle (bottom bar): says the state in force, filled while live. Not in the shootout.
    $('pk').hidden = so;
    $('pk').classList.toggle('on', st.pl);
    $('pk').setAttribute('aria-pressed', String(st.pl));
    $('pkl').textContent = st.pl ? 'PUCK LIVE' : 'PUCK DEAD';
    $('pk').querySelector('small').textContent = st.pl ? 'TAP FOR DEAD' : 'TAP FOR LIVE';
    // Pulled goalie (bottom bar): closed = one button, lit amber and naming the team(s) while a goalie is pulled.
    // Open = a toggle per team (ringed while pulled) + close. Not in the shootout.
    if (so) gpOpen = false;
    $('gp').hidden = so;
    $('gp').classList.toggle('flip', flip);
    $('gpb').hidden = gpOpen;
    $('gpt').hidden = !gpOpen;
    const pulled = ['A', 'H'].filter((c) => st.gp[c]);
    $('gpb').classList.toggle('on', pulled.length > 0);
    $('gpc').textContent = pulled.map((c) => teams[c] + ' PULLED').join(' · ');
    for (const c of ['A', 'H']) {
      $('gp' + c).classList.toggle('on', st.gp[c]);
      $('gps' + c).textContent = st.gp[c] ? 'PULLED' : 'TAP TO PULL';
    }
    if (penFor && !st.dp[penFor]) penFor = null; // ended meanwhile (undo, hist)
    $('pen').hidden = !penFor;
    if (penFor) $('pent').textContent = teams[penFor];
    qSel.value = 'Q' + st.q;
    el.uc.textContent = label(top());
    for (const b of buttons) b.disabled = !valid(codeOf(b));

    const lastEv = events[events.length - 1];
    el.last.textContent = lastEv ? 'LAST: ' + label(lastEv) + ' · ' + NBA.fmtTime(lastEv.t) : 'NO ACTIONS YET';
    renderConn();
  }

  function renderConn() {
    const n = pending().length;
    let cls, txt;
    if (!ready) { cls = 'off'; txt = n ? 'OFFLINE · ' + n + ' QUEUED' : 'OFFLINE'; }
    else if (n) { cls = 'warn'; txt = 'SENDING ' + n; }
    else { cls = 'ok'; txt = 'LIVE'; }
    el.conn.className = 'conn ' + cls;
    el.conn.textContent = txt;
  }

  function flash(ev) {
    const e = ev.e;
    const cls = (e === 'GH' || e === 'GA' || e === 'SY' || e === 'D0') ? 'ok'
      : (e === 'DPH1' || e === 'DPA1' || e === 'RV1' || e === 'GPH1' || e === 'GPA1') ? 'warn'
      : (e === 'D1' || e === 'SN' || e === 'U') ? 'bad' : '';
    const f = el.flash;
    f.textContent = label(ev);
    f.className = 'flash ' + cls;
    void f.offsetWidth; // restart the animation
    f.classList.add('go');
    if (navigator.vibrate) navigator.vibrate(15);
  }

  // ---------- transport: WebSocket + redundant HTTP POST ----------
  let ws = null, ready = false, retry = 0;
  let synced = false;        // a hist arrived this page load: local events now include all the server's
  const sentAt = new Map();  // seq -> ms when last sent on the current socket
  const postedAt = new Map(); // seq -> ms when last POSTed
  const GQ = '?g=' + encodeURIComponent(P.g) + '&h=' + encodeURIComponent(P.h) + '&a=' + encodeURIComponent(P.a);
  let histAt = Date.now();   // last HTTP hist request (the WebSocket gets the first 3 s to deliver one)
  // Resume: if this phone holds every event 1..acked, the server sends only the lines after it.
  const since = () => (acked > 0 && store()[acked - 1] && store()[acked - 1].s === acked ? acked : 0);

  function connect() {
    clearTimeout(retry);
    if (ws) { ws.onclose = ws.onerror = ws.onmessage = null; try { ws.close(); } catch (_) {} }
    ws = null; ready = false; sentAt.clear();
    renderConn();
    let s;
    try {
      s = new WebSocket(NBA.wsUrl('/caller/ws' + GQ + '&since=' + since()));
    } catch (_) { retry = setTimeout(connect, 1000); return; }
    ws = s;
    s.onmessage = (m) => {
      let d;
      try { d = JSON.parse(m.data); } catch (_) { return; }
      if (typeof d === 'number') onAck(d);
      else if (d && d.k === 'hist') { ready = true; onHist(d); }
    };
    s.onerror = () => { try { s.close(); } catch (_) {} };
    s.onclose = () => {
      if (ws !== s) return;
      ws = null; ready = false;
      renderConn();
      retry = setTimeout(connect, 1000);
    };
  }

  // From the WebSocket, or GET /caller/hist while no socket hist has come (WebSocket blocked): either way the POST channel can start.
  // d.from > 0: resumed, d.ev holds only the lines after `from` (this phone already has 1..from).
  function onHist(d) {
    if (real) { heldHist = d; return; } // tour running: applied when it ends
    synced = true;
    const from = d.from || 0;
    const srv = (d.ev || []).filter((x) => x && x.e);
    for (const x of srv) x.z = NBA.zObj(x.z);
    acked = srv.reduce((m, x) => Math.max(m, x.s), from);
    events = events.filter((x) => x.s <= from).concat(srv, events.filter((x) => x.s > acked)).sort((a, b) => a.s - b.s);
    R = NBA.reduce(events);
    save();
    render();
    for (const ev of pending()) send(ev);
  }

  function onAck(s) {
    if (!(s > acked)) return;
    acked = s;
    for (const k of sentAt.keys()) if (k <= acked) sentAt.delete(k);
    for (const k of postedAt.keys()) if (k <= acked) postedAt.delete(k);
    try { localStorage.setItem(AKEY, String(acked)); } catch (_) {}
    renderConn();
  }

  const frame = (ev) => ev.s + ',' + ev.e + ',' + ev.t + ',' + (ev.x === undefined ? '' : ev.x) + ',' + NBA.zStr(ev.z);

  // Same frame on both channels. Before the first hist the local seqs may clash with the server's, so wait.
  function send(ev) {
    if (!synced || ev.s <= acked) return;
    const msg = frame(ev);
    if (ready && ws && ws.readyState === 1) {
      ws.send(msg);
      sentAt.set(ev.s, Date.now());
    }
    post(ev.s, msg);
  }

  // HTTP copy. 204 = ack of s (also for the copy that lost the race); 409 = an earlier seq is still missing.
  // An ack that moves forward POSTs the next queued event at once, so an HTTP-only backlog drains in order, one round trip each.
  function post(s, msg) {
    postedAt.set(s, Date.now());
    const opt = { method: 'POST', body: msg, keepalive: true, referrerPolicy: 'no-referrer' };
    if (window.AbortSignal && AbortSignal.timeout) opt.signal = AbortSignal.timeout(5000);
    fetch('/caller/ev' + GQ, opt).then((r) => {
      if (!r.ok || s <= acked) return;
      onAck(s);
      const next = store().find((x) => x.s === s + 1);
      if (next) post(next.s, frame(next));
    }).catch(() => {});
  }

  setInterval(() => {
    const now = Date.now();
    // No hist yet this page load (WebSocket blocked or slow): get it over HTTP so the POST channel can start.
    if (!synced && now - histAt > 3000) {
      histAt = now;
      const opt = { cache: 'no-store', referrerPolicy: 'no-referrer' };
      if (window.AbortSignal && AbortSignal.timeout) opt.signal = AbortSignal.timeout(5000);
      fetch('/caller/hist' + GQ + '&since=' + since(), opt)
        .then((r) => (r.ok ? r.json() : null))
        .then((d) => { if (d && d.k === 'hist' && !synced) onHist(d); })
        .catch(() => {});
    }
    // HTTP resend: the oldest unacked event, if not POSTed in the last 2 s (its ack then pulls the rest).
    const first = synced && store().find((x) => x.s > acked);
    if (first && now - (postedAt.get(first.s) || 0) > 2000) post(first.s, frame(first));
    // Stuck-socket watchdog: oldest unacked event sent > 3 s ago -> drop and reconnect now.
    if (ready && first && sentAt.has(first.s) && now - sentAt.get(first.s) > 3000) connect();
  }, 1000);

  const reviveIfClosed = () => { if (!ws || ws.readyState !== 1) connect(); };
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') reviveIfClosed(); });
  window.addEventListener('online', reviveIfClosed);

  if ('serviceWorker' in navigator) navigator.serviceWorker.register('/caller/sw.js').catch(() => {});

  // ---------- demo-game tour (tour.js) ----------
  // show(codes) displays the state after those event codes; nothing is saved, sent or tappable until end().
  if (P.g === NBA.DEMO.g) window.CallerTour = {
    show(codes) {
      if (!real) real = events;
      const t0 = Date.now() - 60000 * (codes.length + 1); // a minute apart
      events = [];
      for (const e of codes) {
        const ev = { s: events.length + 1, e, t: t0 + 60000 * events.length };
        events.push(ev);
        ev.z = NBA.snapshot(NBA.reduce(events).st);
      }
      R = NBA.reduce(events);
      render();
    },
    end() {
      if (!real) return;
      events = real;
      real = null;
      R = NBA.reduce(events);
      render();
      if (heldHist) { const d = heldHist; heldHist = null; onHist(d); }
    },
  };

  render();
  connect();
})();
