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
  const INBOUND_KEY = 'inbound:' + params.game;    // localStorage: the inbound messages of this game (prompts)
  const DOUBLE_TAP_GUARD_MS = 200;
  const $ = (id) => document.getElementById(id);

  // ---------- page state ----------
  let events = loadEvents();                     // every event of the game, oldest first (undone ones included)
  let ackedSeq = Number(localStorage.getItem(ACKED_SEQ_KEY)) || 0;
  let inbound = loadInbound();                   // every inbound message (prompts, withdrawals) the server has sent
  let game = Rules.applyEvents(events, inbound); // { standing, state, prompts }
  let lastTapTime = -Infinity;

  // Screen-only state (never sent).
  let sidesChoiceLeft = Rules.AWAY;  // sides screen: team shown on the left, sent only on CONFIRM
  let sidesScreenShown = false;
  let penaltySheetRef = null;        // the sheet (ARM DOWN, length) is open for this penalty id
  let goalieBarOpen = false;         // the pulled-goalie bar is open into its two team buttons
  let menuView = null;               // the menu sheet: null (closed) | 'items' | 'challenge' | 'shot'
  let challengeTargetIndex = 0;      // menu, challenge: which of challengeTargets() it is about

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

  // Inbound messages are kept on the phone too, so open prompts survive a reload with no signal.
  function loadInbound() {
    try {
      const saved = JSON.parse(localStorage.getItem(INBOUND_KEY));
      return Array.isArray(saved) ? saved : [];
    } catch (_) {
      return [];
    }
  }
  function saveInbound() {
    try { localStorage.setItem(INBOUND_KEY, JSON.stringify(inbound)); } catch (_) {}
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
      case 'penalty': return { type: EVENT.PENALTY_CALLED, team, ref: 'p' + (lastSeq() + 1) }; // a new penalty every tap
      case 'penalty-end': return { type: EVENT.DELAYED_PENALTY_ENDED, ref: penaltySheetRef };
      case 'penalty-outcome': return { type: EVENT.PENALTY_OUTCOME, ref: penaltySheetRef, outcome: button.dataset.outcome };
      case 'review': return { type: state.potentialReview ? EVENT.REVIEW_OFF : EVENT.REVIEW_ON };
      case 'puck': return { type: state.puckLive ? EVENT.PUCK_DEAD : EVENT.PUCK_LIVE };
      case 'goalie': return { type: state.goaliePulled[team] ? EVENT.GOALIE_BACK : EVENT.GOALIE_PULLED, team };
      case 'shootout-shooter': return { type: EVENT.SHOOTOUT_SHOOTER, team };
      case 'shootout-shot-started': return { type: EVENT.SHOOTOUT_SHOT_STARTED };
      case 'shootout-goal': return { type: EVENT.SHOOTOUT_GOAL };
      case 'shootout-miss': return { type: EVENT.SHOOTOUT_MISS };
      case 'undo': return { type: EVENT.UNDO };
      // ---- the menu: coach's challenge and penalty shot ----
      case 'challenge': {
        const target = challengeTargets()[challengeTargetIndex] || { kind: 'none' };
        const event = { type: EVENT.REVIEW_OPENED, team, ref: 'r' + (lastSeq() + 1), targetKind: target.kind };
        if (target.ref) event.targetRef = target.ref;
        return event;
      }
      case 'review-stands':
      case 'review-overturned': {
        const review = openChallenge();
        return { type: EVENT.REVIEW_RESULT, ref: review && review.id, result: button.dataset.action === 'review-stands' ? 'stands' : 'overturned' };
      }
      case 'shot-awarded': return { type: EVENT.PENALTY_SHOT_AWARDED, team, ref: 's' + (lastSeq() + 1) };
      case 'shot-start': return { type: EVENT.PENALTY_SHOT_STARTED, ref: (Rules.activeShot(state) || {}).id };
      case 'shot-goal':
      case 'shot-miss':
        return { type: EVENT.PENALTY_SHOT_RESULT, ref: (Rules.activeShot(state) || {}).id, scored: button.dataset.action === 'shot-goal' };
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

    // A choice in a penalty's sheet closes it. A new penalty opens its sheet at once, so the length can be picked
    // straight away; LATER or a tap outside the box puts it off (the chip stays), and nothing waits for it.
    penaltySheetRef = event.type === EVENT.PENALTY_CALLED ? event.ref : null;
    goalieBarOpen = false;   // any tap closes the pulled-goalie bar
    menuView = null;         // and the menu
    events.push(event);
    game = Rules.applyEvents(events, inbound);
    if (game.safetySet) event.safetySet = true; // this event set level 1 (danger / safe): the server sends it to Ubiq
    event.state = JSON.parse(JSON.stringify(game.state)); // a copy: the state after this event
    saveEvents();
    render();
    flash(event);
    send(event);
  }

  document.addEventListener('click', (click) => {
    const chip = click.target.closest('button[data-penalty-ref]');
    if (chip) { openPenaltySheet(chip.dataset.penaltyRef); return; }
    const button = click.target.closest('button[data-action]');
    if (!button || button.disabled) return;
    if (button.dataset.action === 'challenge' && game.state.potentialReview) {
      // POTENTIAL REVIEW is on and it turns out to be a challenge: one review at a time, so the toggle goes off first.
      tap({ type: EVENT.REVIEW_OFF });
      lastTapTime = -Infinity; // the second event of the same tap is not a double tap
    }
    tap(eventForButton(button));
  });

  // ---------- the menu (header ☰): rarer events, two taps away. Add an item: a button in #menu-items, a view, a case below ----------
  // The coach's challenge still open, if any (POTENTIAL REVIEW is a review too, but has no team and its own toggle).
  function openChallenge() {
    const review = Rules.openReview(game.state);
    return review && review.challengeBy ? review : null;
  }
  // What a challenge can be about: the newest goals and penalties still in force, newest first, then nothing entered.
  function challengeTargets() {
    const state = game.state;
    const targets = [];
    for (const goal of state.goals) if (!goal.overturned) targets.push({ seq: goal.seq, kind: 'goal', ref: goal.id, label: 'GOAL ' + teamNames[goal.team] });
    for (const penalty of state.penalties) {
      if (penalty.outcome !== 'rescinded') targets.push({ seq: penalty.calledSeq, kind: 'penalty', ref: penalty.id, label: 'PENALTY ' + teamNames[penalty.team] });
    }
    targets.sort((a, b) => b.seq - a.seq);
    return targets.slice(0, 4).concat([{ kind: 'none', ref: null, label: 'NOTHING ENTERED' }]);
  }
  function openMenu(view) {
    if (realEventsDuringTour) return;
    menuView = view;
    challengeTargetIndex = 0;
    lastTapTime = performance.now(); // a double tap must not also hit the button that appears under the finger
    render();
  }
  const closeMenu = () => { menuView = null; render(); };
  $('menu-button').addEventListener('click', () => openMenu('items'));
  $('menu-challenge-button').addEventListener('click', () => openMenu('challenge'));
  $('menu-shot-button').addEventListener('click', () => openMenu('shot'));
  $('menu-close-button').addEventListener('click', closeMenu);
  $('menu-popup').addEventListener('click', (click) => {
    if (click.target === click.currentTarget && performance.now() - lastTapTime >= DOUBLE_TAP_GUARD_MS) closeMenu();
  });
  $('challenge-target-button').addEventListener('click', () => {
    challengeTargetIndex = (challengeTargetIndex + 1) % challengeTargets().length;
    render();
  });

  function renderMenu() {
    const state = game.state;
    const regulation = Rules.isRegulation(state.period);
    const challenge = openChallenge();
    const shot = Rules.activeShot(state);
    if (Rules.isShootout(state.period)) menuView = null;
    $('menu-button').hidden = Rules.isShootout(state.period);
    $('menu-popup').hidden = !menuView;
    $('menu-items').hidden = menuView !== 'items';
    $('menu-challenge').hidden = menuView !== 'challenge';
    $('menu-shot').hidden = menuView !== 'shot';
    $('menu-challenge-button').disabled = !regulation || !!challenge;
    setText('menu-challenge-hint', challenge ? 'ONE IS OPEN' : regulation ? 'PICK THE TEAM' : 'REGULATION ONLY');
    $('menu-shot-button').disabled = !!shot;
    setText('menu-shot-hint', shot ? 'ONE IS OPEN' : 'PICK THE TEAM');
    const targets = challengeTargets();
    if (challengeTargetIndex >= targets.length) challengeTargetIndex = 0;
    setText('challenge-target', targets[challengeTargetIndex].label);
    setText('challenge-target-hint', targets.length > 1 ? 'TAP TO CHANGE' : '');

    // While a challenge or a penalty shot is open its result is one tap away, in a row at the foot of the board.
    $('pending-review').hidden = !challenge;
    if (challenge) {
      setText('pending-review-label', 'CHALLENGE ' + teamNames[challenge.challengeBy] + ' · ' + Rules.reviewTargetLabel(state, challenge, teamNames));
    }
    $('pending-shot').hidden = !shot;
    if (shot) setText('pending-shot-label', 'PENALTY SHOT ' + teamNames[shot.team]);
    setActive('shot-start-pending', !!shot && shot.stage === 'in_progress');
  }

  // ---------- one delayed penalty's sheet: ARM DOWN and its length, both optional ----------
  function openPenaltySheet(ref) {
    if (realEventsDuringTour || !Rules.findPenalty(game.state, ref)) return;
    penaltySheetRef = ref;
    lastTapTime = performance.now(); // a double tap on the chip must not also hit a button that appears under it
    render();
  }
  const closePenaltySheet = () => { penaltySheetRef = null; render(); };
  $('penalty-cancel-button').addEventListener('click', closePenaltySheet);
  // A tap on the dimmed screen around the box also puts the sheet off, except straight after it opened
  // (a double tap on PENALTY must not close it again).
  $('penalty-popup').addEventListener('click', (click) => {
    if (click.target === click.currentTarget && performance.now() - lastTapTime >= DOUBLE_TAP_GUARD_MS) closePenaltySheet();
  });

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
    for (const id of ['regulation-board', 'shootout-board', 'goalie-bar', 'menu-popup']) $(id).classList.toggle('home-on-left', homeOnLeft);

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

      renderPenalties(team);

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

    renderPenaltySheet();
    renderMenu();
    renderPrompts();

    periodSelect.value = state.period;
    setText('undo-target', describe(newestStandingEvent()));
    for (const button of actionButtons) button.disabled = !Rules.isAllowed(eventForButton(button), game);
    if (state.potentialReview && Rules.isRegulation(state.period)) { // a challenge may replace POTENTIAL REVIEW (see the click handler)
      for (const button of document.querySelectorAll('[data-action="challenge"]')) button.disabled = false;
    }

    const lastEvent = events[events.length - 1];
    setText('last-action', lastEvent ? 'LAST: ' + describe(lastEvent) + ' · ' + Pages.formatTime(lastEvent.tappedAt) : 'NO ACTIONS YET');
    renderConnectionStatus();
  }

  // A team's PENALTY button (lit while any of its penalties has the arm up) and its chips, oldest first.
  // A chip shows while its delayed call still needs the caller: the arm is up, or the length is not known yet.
  // Once the arm is down and the length is set it drops off (UNDO brings it back).
  function renderPenalties(team) {
    const state = game.state;
    const penalties = state.penalties.filter((penalty) => penalty.team === team);
    const armUp = penalties.filter((penalty) => penalty.delayed).length;
    setActive('penalty-' + team, armUp > 0);
    setText('penalty-state-' + team, armUp ? armUp + ' ARM UP' : 'TAP TO ADD');
    const chips = penalties.filter((penalty) => penalty.delayed || !penalty.outcome)
      .map((penalty) => {
        const chip = document.createElement('button');
        chip.className = 'penalty-chip' + (penalty.delayed ? ' delayed' : '');
        chip.dataset.penaltyRef = penalty.id;
        chip.textContent = chipLabel(penalty);
        return chip;
      });
    $('penalty-chips-' + team).replaceChildren(...chips);
  }

  // A chip's text, short enough for three side by side: "UP · ?" / "UP · 2" while the arm is up (the chip is filled),
  // then just the length still missing: "? MIN".
  const CHIP_LENGTHS = { minor: '2', double_minor: '4', major: '5', no_penalty: 'NO PEN' };
  function chipLabel(penalty) {
    const length = penalty.outcome ? CHIP_LENGTHS[penalty.outcome] || Rules.OUTCOME_LABELS[penalty.outcome] : '?';
    return penalty.delayed ? 'UP · ' + length : length + ' MIN';
  }

  // The open penalty sheet. It closes by itself when its penalty is gone (undo, a new history) or in the shootout.
  function renderPenaltySheet() {
    const state = game.state;
    const penalty = penaltySheetRef && !Rules.isShootout(state.period) ? Rules.findPenalty(state, penaltySheetRef) : null;
    if (!penalty) penaltySheetRef = null;
    $('penalty-popup').hidden = !penalty;
    if (!penalty) return;
    setText('penalty-team', teamNames[penalty.team]);
    setText('penalty-status', Rules.penaltyLabel(penalty));
    $('penalty-end-button').hidden = !penalty.delayed;
    for (const button of document.querySelectorAll('[data-action="penalty-outcome"]')) {
      button.classList.toggle('active', button.dataset.outcome === penalty.outcome);
    }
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
  const FLASH_WARNING = [EVENT.PENALTY_CALLED, EVENT.REVIEW_ON, EVENT.GOALIE_PULLED];
  const FLASH_BAD = [EVENT.DANGER, EVENT.SHOOTOUT_MISS, EVENT.UNDO];
  function flash(event) {
    const kind = FLASH_GOOD.includes(event.type) ? 'good'
      : FLASH_WARNING.includes(event.type) ? 'warning'
      : FLASH_BAD.includes(event.type) ? 'bad' : '';
    flashText(describe(event), kind, 15);
  }
  function flashText(text, kind, vibration) {
    const element = $('flash');
    element.textContent = text;
    element.className = 'flash ' + kind;
    void element.offsetWidth; // restart the animation
    element.classList.add('play');
    if (navigator.vibrate) navigator.vibrate(vibration);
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
      else if (message.type === 'inbound') onInbound(message.inbound);
      else if (message.type === 'replay') ReplayBar.update(message);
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
    if (Array.isArray(message.inbound)) { // the server's list is complete: it replaces ours
      inbound = message.inbound;
      saveInbound();
      promptsSeenByServer = new Set(Object.keys(message.seen || {}));
    }
    game = Rules.applyEvents(events, inbound);
    saveEvents();
    render();
    for (const event of unacknowledgedEvents()) send(event);
  }

  // ---------- prompts (inbound messages; rules.js "Prompts", prompts.js for the words) ----------
  // One inbound message, live. A new prompt flashes and buzzes; it never takes the screen away from the buttons.
  let promptsSeenByServer = new Set(); // prompt ids the server knows this phone has shown
  function onInbound(message) {
    if (!message || !message.id || inbound.some((each) => each.id === message.id)) return;
    inbound.push(message);
    saveInbound();
    if (realEventsDuringTour) return; // shown when the tour ends
    game = Rules.applyEvents(events, inbound);
    render();
    if (message.type === 'prompt') flashText('QUESTION', 'warning', [120, 80, 120]);
  }

  // The open prompts as cards between the header and the buttons: the oldest in full, the rest counted.
  function renderPrompts() {
    const open = realEventsDuringTour ? [] : game.prompts.filter((record) => record.status === 'open');
    const stack = $('prompt-stack');
    stack.hidden = open.length === 0;
    $('last-action').hidden = open.length > 0; // the cards take its row
    if (!open.length) { stack.replaceChildren(); return; }
    const eventsBySeq = {};
    for (const each of events) eventsBySeq[each.seq] = each;
    const record = open[0];
    const text = Prompts.cardText(record, game.state, teamNames, eventsBySeq);
    const line = (className, content) => {
      const element = document.createElement('div');
      element.className = className;
      element.textContent = content;
      return element;
    };
    const card = document.createElement('div');
    card.className = 'prompt-card';
    card.dataset.promptId = record.id;
    if (text.context) card.append(line('prompt-context', text.context));
    if (text.since) card.append(line('prompt-since', text.since));
    if (text.question) card.append(line('prompt-question', text.asker + ' asks: ' + text.question));
    if (text.text) card.append(line(text.question ? 'prompt-text' : 'prompt-question', (text.question ? '' : text.asker + ': ') + text.text));
    if (text.status) card.append(line('prompt-status', text.status));
    const buttons = document.createElement('div');
    buttons.className = 'prompt-buttons';
    for (const each of text.buttons) {
      const button = document.createElement('button');
      button.className = each.answer === Rules.ANSWER.ACCEPT_THEIRS ? 'prompt-accept' : 'prompt-keep';
      button.dataset.promptRef = record.id;
      button.dataset.promptAnswer = each.answer;
      button.textContent = each.label;
      buttons.append(button);
    }
    card.append(buttons);
    if (open.length > 1) card.append(line('prompt-more', '+' + (open.length - 1) + ' MORE QUESTION' + (open.length > 2 ? 'S' : '')));
    stack.replaceChildren(card);
    reportPromptsSeen(open.map((each) => each.id));
  }

  // Tell the server which prompts this phone has shown, so the trader sees "delivered". WebSocket, or HTTP without one.
  function reportPromptsSeen(ids) {
    const fresh = ids.filter((id) => !promptsSeenByServer.has(id));
    if (!fresh.length || !synced) return;
    const body = JSON.stringify({ type: 'inbound_seen', ids: fresh });
    if (webSocketReady && webSocket && webSocket.readyState === WebSocket.OPEN) webSocket.send(body);
    else fetch('/caller/seen?' + gameQuery, Pages.withTimeout(5000, { method: 'POST', body, referrerPolicy: 'no-referrer' })).catch(() => {});
    for (const id of fresh) promptsSeenByServer.add(id); // a report that got lost is made again after the next history
  }

  document.addEventListener('click', (click) => {
    const button = click.target.closest('button[data-prompt-answer]');
    if (button) tap({ type: EVENT.PROMPT_ANSWER, ref: button.dataset.promptRef, answer: button.dataset.promptAnswer });
  });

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
    // No WebSocket: prompts cannot be pushed, so ask for them every 5 s (only the inbound part of the answer is used).
    if (synced && !webSocketReady && !realEventsDuringTour && now - lastHistoryRequestAt > 5000) {
      lastHistoryRequestAt = now;
      const options = Pages.withTimeout(5000, { cache: 'no-store', referrerPolicy: 'no-referrer' });
      fetch('/caller/history?' + gameQuery + '&afterSeq=' + resumeAfterSeq(), options)
        .then((response) => (response.ok ? response.json() : null))
        .then((message) => { for (const each of (message && message.inbound) || []) onInbound(each); })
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
        game = Rules.applyEvents(events, inbound);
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
