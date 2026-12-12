// Trader game page: the live game state and the event log.
// No game logic here: the state shown is the `state` carried by the newest event.
'use strict';

(() => {
  const MAX_ROWS = 1000; // older rows are dropped from the table (the log file keeps everything)
  const params = Pages.gameParams();
  const teamNames = { home: params.home || 'HOME', away: params.away || 'AWAY' };
  const $ = (id) => document.getElementById(id);
  const teamPanel = { home: $('team-home'), away: $('team-away') };
  const eventRows = $('event-rows');
  const eventLog = $('event-log');

  const matchup = teamNames.away + ' @ ' + teamNames.home;
  document.title = matchup + ' · Trader';
  $('game-title').textContent = matchup;
  for (const team of Rules.TEAMS) teamPanel[team].querySelector('.team-name').textContent = teamNames[team];

  let eventsBySeq = {};         // seq -> event
  let rowsBySeq = {};           // seq -> <tr>, only rows currently in the table
  let serverClockOffset = 0;    // server clock - this browser's clock (ms), from history.serverTime
  let webSocket = null;

  function setPill(element, text, className) {
    element.textContent = text;
    element.className = 'pill ' + className;
  }

  function showCallerStatus(connected, since) {
    const element = $('caller-status');
    if (connected) setPill(element, 'Caller connected', 'good');
    else setPill(element, 'Caller disconnected' + (since ? ' since ' + Pages.formatTime(since).slice(0, 8) : ''), 'bad');
  }

  // Show the game state carried by the newest event (or the starting state if there is none yet).
  function showState(latestEvent) {
    const state = latestEvent ? latestEvent.state : Rules.initialState();
    const shootout = Rules.isShootout(state.period);
    const regulation = Rules.isRegulation(state.period);

    // Highlighted team: possession in OT, the shooter in the shootout.
    const highlighted = shootout ? state.shootout.shooter : Rules.isOvertime(state.period) ? state.possession : null;
    for (const team of Rules.TEAMS) {
      const panel = teamPanel[team];
      const shootoutGoals = state.shootout.goals[team];
      panel.querySelector('.score').textContent = state.score[team];
      panel.classList.toggle('highlighted', highlighted === team);
      panel.querySelector('.highlight-caption').textContent = shootout ? 'Shooting' : 'Possession';
      panel.querySelector('.shootout-goals').textContent = shootout || shootoutGoals ? 'Shootout ' + shootoutGoals : '';
      panel.querySelector('.delayed-penalty-badge').hidden = !state.delayedPenalty[team];
      panel.querySelector('.goalie-pulled-badge').hidden = !state.goaliePulled[team];
    }

    $('period').textContent = Rules.periodLabel(state.period);
    const safety = regulation ? state.safety : null; // danger / safe is shown in regulation only
    $('safety').textContent = safety === 'danger' ? 'Danger' : safety === 'safe' ? 'Safe' : '';
    $('safety').className = 'safety' + (safety ? ' ' + safety : '');
    $('review-notice').textContent = state.potentialReview ? 'Potential review' : '';
    $('puck-notice').textContent = shootout ? '' : state.puckLive ? 'Puck live' : 'Puck dead';
    $('shot-notice').textContent = shootout && state.shootout.shotInProgress
      ? 'Shot started (' + (teamNames[state.shootout.shooter] || '') + ')' : '';

    $('last-event-label').textContent = latestEvent ? Rules.describe(latestEvent, teamNames, eventsBySeq) : 'No events yet';
    $('last-event-time').textContent = latestEvent ? 'server ' + Pages.formatTime(latestEvent.receivedAt) : '';
    $('last-event').classList.toggle('undo', !!latestEvent && latestEvent.type === Rules.EVENT.UNDO);
  }

  function flashLastEvent() {
    const element = $('last-event');
    element.classList.remove('flash');
    void element.offsetWidth; // restart the animation
    element.classList.add('flash');
  }

  // One table row. `receivedHere` (this browser's time) is only known for events that arrived live.
  function makeRow(event, receivedHere) {
    const row = document.createElement('tr');
    const delay = receivedHere ? Math.max(0, Math.round(receivedHere + serverClockOffset - event.receivedAt)) : '';
    const cells = [
      [event.seq, 'number'],
      [Rules.describe(event, teamNames, eventsBySeq), 'event-name'],
      [Pages.formatTime(event.tappedAt), ''],
      [Pages.formatTime(event.receivedAt), ''],
      [receivedHere ? Pages.formatTime(receivedHere) : '', 'trader-received'],
      [delay, 'number'],
    ];
    for (const [text, className] of cells) {
      const cell = document.createElement('td');
      cell.textContent = text;
      if (className) cell.className = className;
      row.appendChild(cell);
    }
    row.dataset.seq = event.seq;
    if (event.type === Rules.EVENT.UNDO) row.classList.add('undo');
    if (!receivedHere) row.classList.add('from-history');
    rowsBySeq[event.seq] = row;
    return row;
  }

  // The whole game so far (on connect and on every reconnect): rebuild the table, newest first.
  function onHistory(message) {
    serverClockOffset = message.serverTime - Date.now();
    showCallerStatus(!!message.callerConnected);
    eventsBySeq = {};
    rowsBySeq = {};
    const events = message.events || [];
    const undoneSeqs = new Set();
    for (const event of events) {
      eventsBySeq[event.seq] = event;
      if (event.type === Rules.EVENT.UNDO) undoneSeqs.add(event.undoes);
    }
    const rows = document.createDocumentFragment();
    for (let i = events.length - 1; i >= 0 && events.length - i <= MAX_ROWS; i--) {
      const row = makeRow(events[i], 0);
      if (undoneSeqs.has(events[i].seq)) row.classList.add('undone');
      rows.appendChild(row);
    }
    eventRows.replaceChildren(rows);
    eventLog.scrollTop = 0;
    showState(events[events.length - 1]);
  }

  // One new event, live.
  function onEvent(event) {
    if (!event || eventsBySeq[event.seq]) return; // duplicate
    const receivedHere = Date.now();
    eventsBySeq[event.seq] = event;
    if (event.type === Rules.EVENT.UNDO && rowsBySeq[event.undoes]) rowsBySeq[event.undoes].classList.add('undone');

    // Add at the top without moving what the user is looking at if they have scrolled down.
    const heightBefore = eventLog.scrollHeight;
    eventRows.prepend(makeRow(event, receivedHere));
    if (eventLog.scrollTop > 0) eventLog.scrollTop += eventLog.scrollHeight - heightBefore;
    while (eventRows.childElementCount > MAX_ROWS) {
      const oldest = eventRows.lastElementChild;
      delete rowsBySeq[oldest.dataset.seq];
      oldest.remove();
    }

    showState(event);
    flashLastEvent();
  }

  function connect() {
    setPill($('feed-status'), webSocket ? 'Feed reconnecting' : 'Feed connecting', 'warning');
    const socket = new WebSocket(Pages.webSocketUrl('/trader/ws?' + Pages.gameQuery(params)));
    webSocket = socket;
    socket.onopen = () => setPill($('feed-status'), 'Feed connected', 'good');
    socket.onmessage = (incoming) => {
      let message;
      try { message = JSON.parse(incoming.data); } catch (_) { return; }
      if (message.type === 'history') onHistory(message);
      else if (message.type === 'event') onEvent(message.event);
      else if (message.type === 'caller_status') showCallerStatus(!!message.connected, message.at);
    };
    socket.onclose = () => {
      if (webSocket !== socket) return;
      setPill($('feed-status'), 'Feed reconnecting', 'warning');
      setTimeout(connect, 1000);
    };
  }

  setPill($('caller-status'), 'Caller …', '');
  showState(null);
  connect();
})();
