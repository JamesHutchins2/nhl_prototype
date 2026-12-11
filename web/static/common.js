// Shared helpers + the game reducer. The ONLY place game logic lives (see ARCHITECTURE.md).
'use strict';

const NBA = (() => {
  // {g, h, a} from the page's query string.
  function params() {
    const q = new URLSearchParams(location.search);
    return { g: q.get('g') || '', h: q.get('h') || '', a: q.get('a') || '' };
  }

  // Team colours [primary, secondary] (ESPN, keyed by the ESPN abbreviation the schedule uses) and logo.
  const COLORS = {
    ANA:['fc4c02','000000'], BOS:['231f20','fdb71a'], BUF:['00468b','fdb71a'], CGY:['dd1a32','000000'],
    CAR:['e30426','000000'], CHI:['e31937','000000'], COL:['860038','005ea3'], CBJ:['002d62','e31937'],
    DAL:['20864c','000000'], DET:['e30526','ffffff'], EDM:['00205b','ff4c00'], FLA:['e51937','002d62'],
    LA:['121212','a2aaad'],  MIN:['124734','ae122a'], MTL:['c41230','013a81'], NSH:['fdba31','002d62'],
    NJ:['e30b2b','000000'],  NYI:['00529b','f47d31'], NYR:['0056ae','e51937'], OTT:['dd1a32','b79257'],
    PHI:['fe5823','000000'], PIT:['000000','fdb71a'], SJ:['00788a','070707'],  SEA:['000d33','a3dce4'],
    STL:['0070b9','fdb71a'], TB:['003e7e','ffffff'],  TOR:['003e7e','ffffff'], UTAH:['000000','7ab2e1'],
    VAN:['003e7e','008752'], VGK:['344043','b4975a'], WSH:['d71830','0b1f41'], WPG:['002d62','c41230'],
  };
  const FALLBACK = { A: ['2f5fb3', 'e0e0e0'], H: ['b3412f', 'e0e0e0'] }; // demo game / unknown code
  const rgb = (hex) => [0, 2, 4].map((i) => parseInt(hex.slice(i, i + 2), 16));
  function lab([r, g, b]) { // sRGB -> CIE Lab (D65)
    const lin = (v) => { v /= 255; return v > 0.04045 ? ((v + 0.055) / 1.055) ** 2.4 : v / 12.92; };
    const [R, G, B] = [lin(r), lin(g), lin(b)];
    const f = (t) => (t > 0.008856 ? Math.cbrt(t) : 7.787 * t + 16 / 116);
    const x = f((0.4124 * R + 0.3576 * G + 0.1805 * B) / 0.95047), y = f(0.2126 * R + 0.7152 * G + 0.0722 * B),
      z = f((0.0193 * R + 0.1192 * G + 0.9505 * B) / 1.08883);
    return [116 * y - 16, 500 * (x - y), 200 * (y - z)];
  }
  // Pastel version of a team colour: blend 45% toward a soft white, which also lifts very dark colours
  // (PIT, UTAH, LA, BOS, navy teams) so a card still reads on the grey page.
  const lifted = (hex) => rgb(hex).map((v) => Math.round(v + (240 - v) * 0.45));
  const dE = (a, b) => Math.hypot(...lab(a).map((v, i) => v - lab(b)[i]));
  const look = (abbr, c) => {
    const lum = (0.299 * c[0] + 0.587 * c[1] + 0.114 * c[2]) / 255;
    return {
      bg: 'rgb(' + c.join(',') + ')',
      fg: lum > 0.6 ? '#2b2c2f' : '#f0f0f0',
      logo: COLORS[abbr] ? 'https://a.espncdn.com/i/teamlogos/nhl/500/' + abbr.toLowerCase() + '.png' : '',
    };
  };
  // Colours for a matchup: each team's primary or secondary, whichever pair is furthest apart (CIE76 colour
  // difference), with a cost for using a secondary so primaries win unless they clash. A black secondary
  // only becomes a flat grey, so it costs more.
  const cost = (hex, i) => (i === 0 ? 0 : hex === '000000' ? 40 : 20);
  function matchLook(h, a) {
    const raw = (abbr, side) => COLORS[abbr] || FALLBACK[side];
    const hr = raw(h, 'H'), ar = raw(a, 'A'), H = hr.map(lifted), A = ar.map(lifted);
    let best = null;
    for (let i = 0; i < 2; i++) for (let j = 0; j < 2; j++) {
      const score = dE(H[i], A[j]) - cost(hr[i], i) - cost(ar[j], j);
      if (!best || score > best.score) best = { score, H: H[i], A: A[j] };
    }
    return { H: look(h, best.H), A: look(a, best.A) };
  }

  // Undo-aware fold of the event list into the current game state.
  // events: [{s, e, ...}] in seq order (lines without `e`, e.g. the meta line, are ignored).
  // Returns {stack, st}: stack = effective (not undone) events, st = state.
  function reduce(events) {
    const stack = [];
    for (const ev of events) {
      if (!ev || !ev.e) continue;
      if (ev.e === 'U') stack.pop();
      else stack.push(ev);
    }

    // q: period, 1-3 regulation, 4 = OT, 5 = shootout (SO).
    // d: '' | 'D' danger | 'S' safe (regulation). Central danger state: a goal or a delayed penalty going on
    //    pushes it to DANGER (in regulation); only SAFE (D0) takes it back. A period change leaves it as is. p: possession (OT).
    // so: shootout goals; k: team shooting; shot: shot started, result (goal yes / no) pending.
    // dp: delayed penalty on (per team); rv: potential review on. Toggles: they stay on until turned off.
    // pl: puck live (true) / dead (false, the start of the game). A plain toggle, independent of danger / safe.
    // gp: goalie pulled (per team). A toggle like dp: stays pulled until the caller marks the goalie back.
    // left: 'A' | 'H' = team whose card is on the left in the 1st period (set on the sides screen).
    const st = { p: null, d: '', sc: { H: 0, A: 0 }, q: 1, left: null, so: { H: 0, A: 0 }, k: null, shot: false,
                 dp: { H: false, A: false }, rv: false, pl: false, gp: { H: false, A: false } };
    for (const { e } of stack) {
      switch (e) {
        case 'LA': case 'LH': st.left = e[1]; break; // sides confirmed at game start
        case 'Q1': case 'Q2': case 'Q3': case 'Q4': case 'Q5':
          st.q = +e[1]; break;                      // period select (danger / safe carries over)
        case 'D1': st.d = 'D'; break;                // danger
        case 'D0': st.d = 'S'; break;                // safe
        case 'H': case 'A': st.p = e; break;         // possession (OT)
        case 'GH': case 'GA':                        // goal home / away: +1, and DANGER in regulation
          st.sc[e[1]]++; if (st.q <= 3) st.d = 'D'; break;
        case 'SH': case 'SA': st.k = e[1]; break;    // shootout: team shooting
        case 'SS': if (st.k) st.shot = true; break;  // shootout: shot started (puck off the red line)
        case 'SY': case 'SN':                        // shootout: goal yes / no; the other team shoots next
          if (st.shot) { if (e === 'SY') st.so[st.k]++; st.shot = false; st.k = st.k === 'H' ? 'A' : 'H'; }
          break;
        // Delayed penalty on home / away: on (1) = DANGER in regulation; off with the penalty length in minutes
        // (2 / 4 / 5), or plain off (0, older logs). Turning it off leaves DANGER as is.
        case 'DPH1': case 'DPA1': st.dp[e[2]] = true; if (st.q <= 3) st.d = 'D'; break;
        case 'DPH0': case 'DPA0': case 'DPH2': case 'DPA2': case 'DPH4': case 'DPA4': case 'DPH5': case 'DPA5':
          st.dp[e[2]] = false; break;
        case 'RV1': case 'RV0': st.rv = e[2] === '1'; break;  // potential review: on / off
        case 'PL1': case 'PL0': st.pl = e[2] === '1'; break;  // puck live / dead
        case 'GPH1': case 'GPA1': case 'GPH0': case 'GPA0': st.gp[e[2]] = e[3] === '1'; break; // goalie pulled / back
      }
    }
    return { stack, st };
  }

  // Compact snapshot sent with every event (`z`), so traders and logs need no game logic.
  function snapshot(st) {
    return { p: st.p || '', d: st.d, q: st.q, h: st.sc.H, a: st.sc.A, k: st.k || '', sh: st.so.H, sa: st.so.A, f: st.shot ? 'S' : '',
             dp: (st.dp.H ? 'H' : '') + (st.dp.A ? 'A' : ''), rv: st.rv ? 1 : 0, pl: st.pl ? 1 : 0,
             gp: (st.gp.H ? 'H' : '') + (st.gp.A ? 'A' : '') };
  }

  // On the wire and in the log `z` is the positional string "p,d,q,h,a,k,sh,sa,f,dp,rv,pl,gp" (e.g. ",D,2,3,1,,0,0,,A,0,1,H").
  // zObj turns it back into the object above (an object is returned as is). Older lines have no `pl`: it reads as '';
  // nor `gp`: it reads as '' (no goalie pulled).
  const zStr = (z) => [z.p, z.d, z.q, z.h, z.a, z.k, z.sh, z.sa, z.f, z.dp, z.rv, z.pl, z.gp || ''].join(',');
  function zObj(z) {
    if (typeof z !== 'string') return z;
    const v = z.split(',');
    return { p: v[0], d: v[1] || '', q: +v[2], h: +v[3], a: +v[4], k: v[5] || '', sh: +v[6] || 0, sa: +v[7] || 0, f: v[8] || '', dp: v[9] || '', rv: +v[10] || 0, pl: v[11] === undefined || v[11] === '' ? '' : +v[11], gp: v[12] || '' };
  }

  // Period name: 1-3 -> P1-P3, 4 -> OT, 5 -> SHO.
  const qName = (q) => (q === 5 ? 'SHO' : q === 4 ? 'OT' : 'P' + q);
  const isOT = (q) => q === 4;
  // Team on the left of the caller's screen. Teams change ends every period (OT included), so the
  // 1st-period sides hold in odd periods and swap in even ones.
  const leftTeam = (st) => (!st.left ? 'A' : st.q % 2 === 0 ? (st.left === 'A' ? 'H' : 'A') : st.left); // no sides set: away left

  // Human label for an event. teams = {H:'TOR', A:'BOS'}; bySeq = optional {seq: event} for undo targets.
  function label(ev, teams, bySeq) {
    if (/^Q[1-5]$/.test(ev.e)) return qName(+ev.e[1]);
    const z = ev.z || {};
    switch (ev.e) {
      case 'LA': case 'LH': return 'SIDES ' + teams[ev.e[1]] + ' LEFT';
      case 'D1': return 'DANGER';
      case 'D0': return 'SAFE';
      case 'H': return 'POSS ' + teams.H;
      case 'A': return 'POSS ' + teams.A;
      case 'DPH1': case 'DPA1': return 'DELAYED PENALTY ' + teams[ev.e[2]];
      case 'DPH0': case 'DPA0': return 'DELAYED PENALTY ' + teams[ev.e[2]] + ' OFF';
      case 'DPH2': case 'DPA2': case 'DPH4': case 'DPA4': case 'DPH5': case 'DPA5':
        return 'DELAYED PENALTY ' + teams[ev.e[2]] + ' OFF · ' + ev.e[3] + ' MIN';
      case 'GH': return 'GOAL ' + teams.H;
      case 'GA': return 'GOAL ' + teams.A;
      case 'RV1': return 'POTENTIAL REVIEW';
      case 'RV0': return 'POTENTIAL REVIEW OFF';
      case 'PL1': return 'PUCK LIVE';
      case 'PL0': return 'PUCK DEAD';
      case 'GPH1': case 'GPA1': return 'GOALIE PULLED ' + teams[ev.e[2]];
      case 'GPH0': case 'GPA0': return 'GOALIE BACK ' + teams[ev.e[2]];
      case 'SH': return 'SHOOTER ' + teams.H;
      case 'SA': return 'SHOOTER ' + teams.A;
      case 'SS': return ('SHOT START ' + (teams[z.k] || '')).trim();
      // z is the state AFTER the event: the shooter has already switched, so the one who shot is the other team.
      case 'SY': case 'SN': return ((ev.e === 'SY' ? 'SO GOAL ' : 'SO NO GOAL ') + (teams[z.k === 'H' ? 'A' : z.k === 'A' ? 'H' : ''] || '')).trim();
      case 'U': {
        const tgt = bySeq && ev.x != null ? bySeq[ev.x] : null;
        return tgt ? 'UNDO ' + label(tgt, teams, bySeq) : 'UNDO #' + (ev.x != null ? ev.x : '?');
      }
      default: return ev.e || '';
    }
  }

  const pad = (n, w = 2) => String(n).padStart(w, '0');
  // Local wall-clock time with milliseconds: HH:MM:SS.mmm
  function fmtTime(ms) {
    if (ms == null || ms === '') return '';
    const d = new Date(ms);
    return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()) + '.' + pad(d.getMilliseconds(), 3);
  }

  function wsUrl(path) {
    return (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + path;
  }

  // Ubiq / ESPN team codes -> the codes these pages use (the COLORS keys); others pass through.
  const ALIAS = { NJD: 'NJ', SJS: 'SJ', LAK: 'LA', TBL: 'TB', TAM: 'TB', WNP: 'WPG', NAS: 'NSH', WAS: 'WSH', UTA: 'UTAH' };
  const team = (c) => { c = String(c || '').toUpperCase(); return ALIAS[c] || c; };

  async function getJSON(url, opts) {
    const res = await fetch(url, Object.assign({ cache: 'no-store' }, opts));
    if (!res.ok) throw new Error((await res.text().catch(() => '')).trim() || 'HTTP ' + res.status);
    return res.json();
  }

  // Today's games. The list and the game ids (= Ubiq event ids, the log names) come from Ubiq via our server
  // (`schedule`, relative to /caller/ or /trader/: it needs credentials, so the server fetches it).
  // ESPN's public scoreboard (CORS: *) only adds the live status text; it is fetched by the browser because
  // ESPN refuses datacenter IPs (e.g. Fly.io), and the list still shows without it.
  const ESPN = 'https://site.api.espn.com/apis/site/v2/sports/hockey/nhl/scoreboard';
  async function fetchSchedule() {
    const espnOpts = typeof AbortSignal !== 'undefined' && AbortSignal.timeout ? { signal: AbortSignal.timeout(5000) } : {};
    const [u, e] = await Promise.allSettled([getJSON('schedule'), getJSON(ESPN, espnOpts)]);
    if (u.status === 'rejected') throw u.reason;
    const espn = (e.status === 'fulfilled' && e.value.events || []).map((ev) => {
      const x = { t: Date.parse(ev.date), status: ev.status && ev.status.type && ev.status.type.shortDetail };
      for (const c of (ev.competitions && ev.competitions[0] && ev.competitions[0].competitors) || []) {
        x[c.homeAway === 'home' ? 'h' : 'a'] = team(c.team && c.team.abbreviation);
      }
      return x;
    });
    const fallback = (g) => g.st === 'STARTED' ? 'Live' : g.st === 'FINAL' ? 'Final'
      : new Date(g.t).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
    return {
      date: u.value.date,
      games: (u.value.games || []).map((g) => {
        const x = { id: g.id, h: team(g.h), a: team(g.a), t: g.t, st: g.st };
        // Same teams, starts within 6 h of each other (Ubiq's start is a few minutes after ESPN's).
        const m = espn.find((s) => s.h === x.h && s.a === x.a && Math.abs(s.t - x.t) < 6 * 3600e3);
        x.status = (m && m.status) || fallback(x);
        return x;
      }),
    };
  }

  // Demo game: on both schedule pages; opening it starts the guided tour (tour.js). Id `test` keeps the old practice log.
  const DEMO = { g: 'test', h: 'HOM', a: 'AWY' };

  // Schedule page: fills `el` with today's games + the demo game.
  async function renderSchedule(el) {
    const link = (g, h, a, main, side, cls) => {
      const el = document.createElement('a');
      el.className = 'game' + (cls ? ' ' + cls : '');
      el.href = 'game.html?' + new URLSearchParams({ g, h, a });
      el.innerHTML = '<span></span><span class="st"></span>';
      el.children[0].textContent = main;
      el.children[1].textContent = side;
      return el;
    };
    const frag = document.createDocumentFragment();
    try {
      const d = await fetchSchedule();
      const sub = document.querySelector('.sub');
      if (sub) sub.textContent = d.date || '';
      if (!d.games.length) {
        const p = document.createElement('p');
        p.className = 'dim';
        p.textContent = 'No NHL games today.';
        frag.appendChild(p);
      }
      for (const x of d.games) frag.appendChild(link(x.id, x.h, x.a, x.a + ' @ ' + x.h, x.status));
    } catch (err) {
      const p = document.createElement('p');
      p.className = 'err';
      p.textContent = 'Could not load schedule (' + err.message + '). Pull down / reload to retry.';
      frag.appendChild(p);
    }
    frag.appendChild(link(DEMO.g, DEMO.h, DEMO.a, 'Demo game', 'Guided tour · ' + DEMO.a + ' @ ' + DEMO.h, 'demo'));
    el.replaceChildren(frag);
  }

  return { DEMO, qName, isOT, params, matchLook, leftTeam, reduce, snapshot, zStr, zObj, label, fmtTime, wsUrl, renderSchedule };
})();
