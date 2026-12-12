// Caller game page: the tapping screen, the offline queue, and delivery to the server.
//
// Game logic lives in rules.js. This file turns taps into events, keeps them on the phone (localStorage) until the server
// has acknowledged them, and sends each one twice with identical JSON: on the WebSocket and by HTTP POST.
// The server drops duplicates by seq. See ARCHITECTURE.md, "Delivery".
'use strict';
(function () {
  const params = Pages.gameParams();
  if (!params.game || !params.home || !params.away) { location.replace('/caller/'); return; }

  const EVENT = Rules.EVENT;
  const teamNames = { home: params.home, away: params.away };
  const EVENTS_KEY = 'events:' + params.game;      // localStorage: every event of this game
  const ACKED_SEQ_KEY = 'ackedSeq:' + params.game; // localStorage: highest seq the server has acknowledged
  const DOUBLE_TAP_GUARD_MS = 200;
  const $ = (id) => document.getElementById(id);

  // ---------- page state ----------
  let events = loadEvents();                     // every event of the game, oldest first (undone ones included)
  let ackedSeq = Number(localStorage.getItem(ACKED_SEQ_KEY)) || 0;
  let game = Rules.applyEvents(events);          // { standing, state }
  let lastTapTime = -Infinity;

  // Screen-only state (never sent).
  let sidesChoiceLeft = Rules.AWAY;  // sides screen: team shown on the left, sent only on CONFIRM
  let sidesScreenShown = false;
  let penaltyPopupTeam = null;       // the penalty-length popup is open for this team
  let goalieBarOpen = false;         // the pulled-goalie bar is open into its two team buttons

  // Demo tour (tour.js): while it runs the screen shows a scripted game; the real events wait here.
  let realEventsDuringTour = null;
  let historyHeldDuringTour = null;

  // ---------- storage ----------
  function loadEvents() {
    try {
      const saved = JSON.parse(localStorage.getItem(EVENTS_KEY));
      return Array.isArray(saved) ? saved.sort((a, b) => a.seq - b.seq) : [];
    } catch (_) {
      return [];
    }
  }

  function saveEvents() {
    try {
      localStorage.setItem(EVENTS_KEY, JSON.stringify(events));
      localStorage.setItem(ACKED_SEQ_KEY, String(ackedSeq));
    } catch (_) { /* storage full or blocked: the events are still in memory */ }
  }

  const realEvents = () => realEventsDuringTour || events;
  const lastSeq = () => (events.length ? events[events.length - 1].seq : 0);
  const newestStandingEvent = () => game.standing[game.standing.length - 1];
  const unacknowledgedEvents = () => realEvents().filter((event) => event.seq > ackedSeq);

  function describe(event) {
    if (!event) return '';
    const eventsBySeq = {};
    for (const each of events) eventsBySeq[each.seq] = each;
    return Rules.describe(event, teamNames, eventsBySeq);
  }

  // ---------- buttons -> events ----------
  // The event a button would send now. Toggles look at the current state to pick on or off.
  function eventForButton(button) {
    const team = button.dataset.team;
    const state = game.state;
    switch (button.dataset.action) {
      case 'confirm-sides': return { type: EVENT.SIDES_CONFIRMED, leftTeam: sidesChoiceLeft };
      case 'danger': return { type: EVENT.DANGER };
      case 'safe': return { type: EVENT.SAFE };
      case 'possession': return { type: EVENT.POSSESSION, team };
      case 'goal': return { type: EVENT.GOAL, team };
      case 'delayed-penalty':
        // Ending a delayed penalty opens the penalty-length popup first (see the click handler).
        return { type: state.delayedPenalty[team] ? EVENT.DELAYED_PENALTY_OFF : EVENT.DELAYED_PENALTY_ON, team };
      case 'penalty-length':
        return { type: EVENT.DELAYED_PENALTY_OFF, team: penaltyPopupTeam, minutes: Number(button.dataset.minutes) };
      case 'review': return { type: state.potentialReview ? EVENT.REVIEW_OFF : EVENT.REVIEW_ON };
      case 'puck': return { type: state.puckLive ? EVENT.PUCK_DEAD : EVENT.PUCK_LIVE };
      case 'goalie': return { type: state.goaliePulled[team] ? EVENT.GOALIE_BACK : EVENT.GOALIE_PULLED, team };
      case 'shootout-shooter': return { type: EVENT.SHOOTOUT_SHOOTER, team };
      case 'shootout-shot-started': return { type: EVENT.SHOOTOUT_SHOT_STARTED };
      case 'shootout-goal': return { type: EVENT.SHOOTOUT_GOAL };
      case 'shootout-miss': return { type: EVENT.SHOOTOUT_MISS };
      case 'undo': return { type: EVENT.UNDO };
      default: return { type: '' };
    }
  }

  // ---------- tap ----------
  // Record a new event: store it, redraw, flash it, send it.
  function tap(fields) {
    const now = performance.now();
    const tooSoon = now - lastTapTime < DOUBLE_TAP_GUARD_MS; // a double tap must not send twice
    if (realEventsDuringTour || tooSoon || !Rules.isAllowed(fields, game)) return;
    lastTapTime = now;

    const event = Object.assign({ seq: lastSeq() + 1 }, fields);
    if (event.type === EVENT.UNDO) event.undoes = newestStandingEvent().seq;
    event.tappedAt = Date.now();

    penaltyPopupTeam = null; // a length was picked: the popup closes
    goalieBarOpen = false;   // any tap closes the pulled-goalie bar
    events.push(event);
    game = Rules.applyEvents(events);
    event.state = JSON.parse(JSON.stringify(game.state)); // a copy: the state after this event
    saveEvents();
    render();
    flash(event);
    send(event);
  }

  document.addEventListener('click', (click) => {
    const button = click.target.closest('button[data-action]');
    if (!button || button.disabled) return;
    const event = eventForButton(button);
    if (event.type === EVENT.DELAYED_PENALTY_OFF && !event.minutes) openPenaltyPopup(event.team);
    else tap(event);
  });

  // ---------- penalty-length popup ----------
  function openPenaltyPopup(team) {
    if (realEventsDuringTour || !game.state.delayedPenalty[team]) return;
    penaltyPopupTeam = team;
    lastTapTime = performance.now(); // a double tap on the penalty button must not also pick a length
    render();
  }
  $('penalty-cancel-button').addEventListener('click', () => { penaltyPopupTeam = null; render(); });

  // ---------- pulled-goalie bar ----------
  $('goalie-open-button').addEventListener('click', () => {
    goalieBarOpen = true;
    lastTapTime = performance.now(); // a double tap on the bar must not also hit the team button that appears under it
    render();
  });
  $('goalie-close-button').addEventListener('click', () => { goalieBarOpen = false; render(); });

  // ---------- period dropdown ----------
  const periodSelect = $('period-select');
  periodSelect.addEventListener('change', () => {
    tap({ type: EVENT.PERIOD_CHANGED, period: periodSelect.value });
    periodSelect.value = game.state.period; // shows the period in force, also when the tap was refused
    periodSelect.blur();
  });

  // ---------- sides screen ----------
  $('flip-button').addEventListener('click', () => { sidesChoiceLeft = Rules.otherTeam(sidesChoiceLeft); render(); });

  // No long-press menus or pinch zoom on the tapping screen.
  document.addEventListener('contextmenu', (event) => event.preventDefault());
  document.addEventListener('gesturestart', (event) => event.preventDefault());

  // ---------- team names, logos and colours (set once) ----------
  const looks = Teams.matchupLooks(params.home, params.away);
  for (const element of document.querySelectorAll('[data-team-colour]')) {
    const look = looks[element.dataset.teamColour];
    element.classList.add('team-coloured');
    element.style.setProperty('--team-background', look.background);
    element.style.setProperty('--team-text', look.text);
  }
  for (const element of document.querySelectorAll('[data-team-name]')) {
    const team = element.dataset.teamName;
    element.textContent = teamNames[team];
    if (!looks[team].logo) continue;
    const logo = new Image();
    logo.className = 'logo';
    logo.alt = '';
    logo.onerror = () => logo.remove(); // offline / CDN down: just the team code
    logo.src = looks[team].logo;
    element.prepend(logo);
  }
  const matchup = params.away + ' @ ' + params.home;
  $('game-title').textContent = $('sides-title').textContent = matchup;
  document.title = matchup + ' · Caller';

  // ---------- render ----------
  const actionButtons = Array.from(document.querySelectorAll('button[data-action]'));
  const setText = (id, text) => { $(id).textContent = text; };
  const setActive = (id, active) => { $(id).classList.toggle('active', active); };

  function render() {
    const state = game.state;
    renderSidesScreen();

    const homeOnLeft = Rules.leftTeam(state) === Rules.HOME; // teams change ends every period
    for (const id of ['regulation-board', 'shootout-board', 'goalie-bar']) $(id).classList.toggle('home-on-left', homeOnLeft);

    // Regulation: DANGER / SAFE on top. OT: possession cards instead. Shootout: its own board.
    const shootout = Rules.isShootout(state.period);
    const overtime = Rules.isOvertime(state.period);
    $('regulation-board').hidden = shootout;
    $('shootout-board').hidden = !shootout;
    $('danger-safe-row').hidden = overtime;
    $('possession-row').hidden = !overtime;
    setActive('danger-button', state.safety === 'danger');
    setActive('safe-button', state.safety === 'safe');

    for (const team of Rules.TEAMS) {
      const hasPossession = state.possession === team;
      setActive('possession-' + team, hasPossession);
      setText('possession-caption-' + team, hasPossession ? 'POSSESSION' : '');
      setText('score-' + team, state.score[team]);

      const isShooter = state.shootout.shooter === team;
      setActive('shooter-' + team, isShooter);
      setText('shooter-caption-' + team, isShooter ? 'SHOOTING' : '');
      setText('shootout-goals-' + team, state.shootout.goals[team]);

      const penaltyOn = state.delayedPenalty[team];
      setActive('delayed-penalty-' + team, penaltyOn);
      setText('delayed-penalty-label-' + team, 'DELAYED PEN ON ' + teamNames[team]);
      setText('delayed-penalty-state-' + team, penaltyOn ? 'ACTIVE · TAP TO END' : 'OFF');

      setActive('goalie-' + team, state.goaliePulled[team]);
      setText('goalie-state-' + team, state.goaliePulled[team] ? 'PULLED' : 'TAP TO PULL');
    }
    setActive('shot-start-button', state.shootout.shotInProgress);

    // Potential review (header) and the puck toggle: regulation and OT only.
    const review = $('review-button');
    review.hidden = shootout;
    review.classList.toggle('active', state.potentialReview);
    review.setAttribute('aria-pressed', String(state.potentialReview));

    const puck = $('puck-button');
    puck.hidden = shootout;
    puck.classList.toggle('active', state.puckLive);
    puck.setAttribute('aria-pressed', String(state.puckLive));
    setText('puck-label', state.puckLive ? 'PUCK LIVE' : 'PUCK DEAD');
    setText('puck-hint', state.puckLive ? 'TAP FOR DEAD' : 'TAP FOR LIVE');

    // Pulled goalie: closed = one bar, lit and naming the team(s) while a goalie is pulled; open = a toggle per team + close.
    if (shootout) goalieBarOpen = false;
    $('goalie-bar').hidden = shootout;
    $('goalie-open-button').hidden = goalieBarOpen;
    $('goalie-team-buttons').hidden = !goalieBarOpen;
    const pulledTeams = Rules.TEAMS.filter((team) => state.goaliePulled[team]);
    setActive('goalie-open-button', pulledTeams.length > 0);
    setText('goalie-pulled-teams', pulledTeams.map((team) => teamNames[team] + ' PULLED').join(' · '));

    if (penaltyPopupTeam && !state.delayedPenalty[penaltyPopupTeam]) penaltyPopupTeam = null; // ended meanwhile (undo, history)
    $('penalty-popup').hidden = !penaltyPopupTeam;
    if (penaltyPopupTeam) setText('penalty-team', teamNames[penaltyPopupTeam]);

    periodSelect.value = state.period;
    setText('undo-target', describe(newestStandingEvent()));
    for (const button of actionButtons) button.disabled = !Rules.isAllowed(eventForButton(button), game);

    const lastEvent = events[events.length - 1];
    setText('last-action', lastEvent ? 'LAST: ' + describe(lastEvent) + ' · ' + Pages.formatTime(lastEvent.tappedAt) : 'NO ACTIONS YET');
    renderConnectionStatus();
  }

  // The sides screen shows before the first event of a game, and again when UNDO takes the sides back.
  function renderSidesScreen() {
    const show = game.standing.length === 0;
    if (show && !sidesScreenShown) { // start from the last confirmed choice, if any
      const lastConfirmed = events.filter((event) => event.type === EVENT.SIDES_CONFIRMED).pop();
      sidesChoiceLeft = lastConfirmed ? lastConfirmed.leftTeam : Rules.AWAY;
    }
    sidesScreenShown = show;
    $('sides-screen').hidden = !show;
    $('sides').classList.toggle('home-on-left', sidesChoiceLeft === Rules.HOME);
  }

  function renderConnectionStatus() {
    const waiting = unacknowledgedEvents().length;
    let className, text;
    if (!webSocketReady) { className = 'offline'; text = waiting ? 'OFFLINE · ' + waiting + ' QUEUED' : 'OFFLINE'; }
    else if (waiting) { className = 'sending'; text = 'SENDING ' + waiting; }
    else { className = 'live'; text = 'LIVE'; }
    const status = $('connection-status');
    status.className = 'connection-status ' + className;
    status.textContent = text;
  }

  // Full-screen flash of what was just tapped, coloured by kind.
  const FLASH_GOOD = [EVENT.GOAL, EVENT.SHOOTOUT_GOAL, EVENT.SAFE];
  const FLASH_WARNING = [EVENT.DELAYED_PENALTY_ON, EVENT.REVIEW_ON, EVENT.GOALIE_PULLED];
  const FLASH_BAD = [EVENT.DANGER, EVENT.SHOOTOUT_MISS, EVENT.UNDO];
  function flash(event) {
    const kind = FLASH_GOOD.includes(event.type) ? 'good'
      : FLASH_WARNING.includes(event.type) ? 'warning'
      : FLASH_BAD.includes(event.type) ? 'bad' : '';
    const element = $('flash');
    element.textContent = describe(event);
    element.className = 'flash ' + kind;
    void element.offsetWidth; // restart the animation
    element.classList.add('play');
    if (navigator.vibrate) navigator.vibrate(15);
  }

  // ---------- delivery: WebSocket + HTTP POST ----------
  const gameQuery = Pages.gameQuery(params);
  let webSocket = null;
  let webSocketReady = false;   // open, and its history has arrived
  let reconnectTimer = 0;
  let synced = false;           // a history arrived this page load: our events now include all the server's
  const sentOnSocketAt = new Map(); // seq -> when last sent on the current socket
  const postedAt = new Map();       // seq -> when last POSTed
  let lastHistoryRequestAt = Date.now(); // the WebSocket gets the first 3 s to deliver a history

  // Resume: if this phone holds every event 1..ackedSeq, the server only needs to send what came after.
  function resumeAfterSeq() {
    const stored = realEvents();
    return ackedSeq > 0 && stored[ackedSeq - 1] && stored[ackedSeq - 1].seq === ackedSeq ? ackedSeq : 0;
  }

  function connect() {
    clearTimeout(reconnectTimer);
    if (webSocket) {
      webSocket.onclose = webSocket.onerror = webSocket.onmessage = null;
      try { webSocket.close(); } catch (_) {}
    }
    webSocket = null;
    webSocketReady = false;
    sentOnSocketAt.clear();
    renderConnectionStatus();

    let socket;
    try {
      socket = new WebSocket(Pages.webSocketUrl('/caller/ws?' + gameQuery + '&afterSeq=' + resumeAfterSeq()));
    } catch (_) {
      reconnectTimer = setTimeout(connect, 1000);
      return;
    }
    webSocket = socket;
    socket.onmessage = (incoming) => {
      let message;
      try { message = JSON.parse(incoming.data); } catch (_) { return; }
      if (message.type === 'ack') onAcknowledged(message.seq);
      else if (message.type === 'history') { webSocketReady = true; onHistory(message); }
    };
    socket.onerror = () => { try { socket.close(); } catch (_) {} };
    socket.onclose = () => {
      if (webSocket !== socket) return;
      webSocket = null;
      webSocketReady = false;
      renderConnectionStatus();
      reconnectTimer = setTimeout(connect, 1000);
    };
  }

  // The server's events, from the WebSocket or from GET /caller/history (when the WebSocket is blocked).
  // Either way the POST channel may start sending after this.
  // message.resumedAfterSeq: the server sent only the events after it (this phone already has the rest).
  function onHistory(message) {
    if (realEventsDuringTour) { historyHeldDuringTour = message; return; }
    synced = true;
    const resumedAfter = message.resumedAfterSeq || 0;
    const serverEvents = message.events || [];
    ackedSeq = serverEvents.reduce((highest, event) => Math.max(highest, event.seq), resumedAfter);
    // Keep what we already had up to the resume point, take the server's events, then our own not yet acknowledged.
    events = events.filter((event) => event.seq <= resumedAfter)
      .concat(serverEvents, events.filter((event) => event.seq > ackedSeq))
      .sort((a, b) => a.seq - b.seq);
    game = Rules.applyEvents(events);
    saveEvents();
    render();
    for (const event of unacknowledgedEvents()) send(event);
  }

  // The server has every event up to and including `seq`.
  function onAcknowledged(seq) {
    if (!(seq > ackedSeq)) return;
    ackedSeq = seq;
    for (const sentSeq of sentOnSocketAt.keys()) if (sentSeq <= ackedSeq) sentOnSocketAt.delete(sentSeq);
    for (const sentSeq of postedAt.keys()) if (sentSeq <= ackedSeq) postedAt.delete(sentSeq);
    try { localStorage.setItem(ACKED_SEQ_KEY, String(ackedSeq)); } catch (_) {}
    renderConnectionStatus();
  }

  // Send on both channels. Before the first history our seqs might clash with the server's, so wait for it.
  function send(event) {
    if (!synced || event.seq <= ackedSeq) return;
    const body = JSON.stringify(event);
    if (webSocketReady && webSocket && webSocket.readyState === WebSocket.OPEN) {
      webSocket.send(body);
      sentOnSocketAt.set(event.seq, Date.now());
    }
    post(event.seq, body);
  }

  // The HTTP copy. 204 = acknowledged (also when the WebSocket copy got there first); 409 = an earlier event is still missing.
  // An acknowledgement that moves forward POSTs the next queued event at once, so an HTTP-only backlog drains in order.
  function post(seq, body) {
    postedAt.set(seq, Date.now());
    const options = Pages.withTimeout(5000, { method: 'POST', body, keepalive: true, referrerPolicy: 'no-referrer' });
    fetch('/caller/event?' + gameQuery, options).then((response) => {
      if (!response.ok || seq <= ackedSeq) return;
      onAcknowledged(seq);
      const next = realEvents().find((event) => event.seq === seq + 1);
      if (next) post(next.seq, JSON.stringify(next));
    }).catch(() => {});
  }

  // Once a second: fetch the history over HTTP if the WebSocket hasn't delivered one, resend over HTTP, and watch for a stuck socket.
  setInterval(() => {
    const now = Date.now();
    if (!synced && now - lastHistoryRequestAt > 3000) {
      lastHistoryRequestAt = now;
      const options = Pages.withTimeout(5000, { cache: 'no-store', referrerPolicy: 'no-referrer' });
      fetch('/caller/history?' + gameQuery + '&afterSeq=' + resumeAfterSeq(), options)
        .then((response) => (response.ok ? response.json() : null))
        .then((message) => { if (message && message.type === 'history' && !synced) onHistory(message); })
        .catch(() => {});
    }
    // HTTP resend: the oldest unacknowledged event, if not POSTed in the last 2 s (its acknowledgement then pulls the rest).
    const oldestWaiting = synced && realEvents().find((event) => event.seq > ackedSeq);
    if (oldestWaiting && now - (postedAt.get(oldestWaiting.seq) || 0) > 2000) post(oldestWaiting.seq, JSON.stringify(oldestWaiting));
    // Stuck socket: the oldest unacknowledged event went out on it more than 3 s ago -> reconnect now.
    const sentAt = oldestWaiting && sentOnSocketAt.get(oldestWaiting.seq);
    if (webSocketReady && sentAt && now - sentAt > 3000) connect();
  }, 1000);

  const reconnectIfClosed = () => { if (!webSocket || webSocket.readyState !== WebSocket.OPEN) connect(); };
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') reconnectIfClosed(); });
  window.addEventListener('online', reconnectIfClosed);

  if ('serviceWorker' in navigator) navigator.serviceWorker.register('/caller/sw.js').catch(() => {});

  // ---------- demo-game tour (tour.js) ----------
  // show(eventList) displays the state after those events (each { type, team?, … }); nothing is saved, sent or tappable until end().
  if (params.game === Pages.DEMO_GAME.game) {
    window.CallerTour = {
      show(eventList) {
        if (!realEventsDuringTour) realEventsDuringTour = events;
        const oneMinute = 60000;
        const start = Date.now() - oneMinute * (eventList.length + 1);
        events = [];
        for (const fields of eventList) {
          const event = Object.assign({ seq: events.length + 1 }, fields, { tappedAt: start + oneMinute * events.length });
          events.push(event);
          event.state = Rules.applyEvents(events).state;
        }
        game = Rules.applyEvents(events);
        render();
      },
      end() {
        if (!realEventsDuringTour) return;
        events = realEventsDuringTour;
        realEventsDuringTour = null;
        game = Rules.applyEvents(events);
        render();
        if (historyHeldDuringTour) {
          const held = historyHeldDuringTour;
          historyHeldDuringTour = null;
          onHistory(held);
        }
      },
    };
  }

  render();
  connect();
})();
