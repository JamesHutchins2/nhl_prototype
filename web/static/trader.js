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

  // The team's penalties still in play (arm up, or no length yet), e.g. "Penalty ARM UP · ? · Penalty 2 MIN".
  // Logs from before penalty records carry delayedPenalty instead.
  function penaltySummary(state, team) {
    if (!state.penalties) return state.delayedPenalty && state.delayedPenalty[team] ? 'Delayed penalty' : '';
    return state.penalties.filter((penalty) => penalty.team === team && (penalty.delayed || !penalty.outcome))
      .map((penalty) => 'Penalty ' + Rules.penaltyLabel(penalty)).join(' · ');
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
      const penaltyBadge = panel.querySelector('.penalty-badge');
      const penaltyText = penaltySummary(state, team);
      penaltyBadge.hidden = !penaltyText;
      penaltyBadge.textContent = penaltyText;
      panel.querySelector('.goalie-pulled-badge').hidden = !state.goaliePulled[team];
    }

    $('period').textContent = Rules.periodLabel(state.period);
    const safety = regulation ? state.safety : null; // danger / safe is shown in regulation only
    $('safety').textContent = safety === 'danger' ? 'Danger' : safety === 'safe' ? 'Safe' : '';
    $('safety').className = 'safety' + (safety ? ' ' + safety : '');
    // Potential review, an open coach's challenge and an open penalty shot (states from older logs have no such lists).
    const challenge = (state.reviews || []).find((review) => review.result === null && review.challengeBy);
    const shot = (state.penaltyShots || []).find((each) => each.stage === 'awarded' || each.stage === 'in_progress');
    $('review-notice').textContent = [
      state.potentialReview ? 'Potential review' : '',
      challenge ? "Coach's challenge " + (teamNames[challenge.challengeBy] || '') + ' · ' + Rules.reviewTargetLabel(state, challenge, teamNames) : '',
      shot ? 'Penalty shot ' + (teamNames[shot.team] || '') + (shot.stage === 'in_progress' ? ' · started' : '') : '',
    ].filter(Boolean).join(' · ');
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
    if (event.type === Rules.EVENT.GOAL || event.type === Rules.EVENT.PENALTY_CALLED) { // see "prompts" below
      const ask = document.createElement('button');
      ask.className = 'ask-button';
      ask.dataset.askSeq = event.seq;
      ask.textContent = 'Ask caller';
      row.children[1].prepend(ask);
    }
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
    inbound = message.inbound || [];
    promptsSeen = message.seen || {};
    renderPrompts();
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
    renderPrompts(); // the event may be an answer, or change what a prompt is about
  }

  // ---------- prompts: questions sent to the caller (rules.js "Prompts", prompts.js for the words) ----------
  // The trader page stands in for the selection service here: it sends a prompt with POST /trader/prompt, the server
  // logs it and passes it to the caller, and the caller's answer comes back as a normal event.
  let inbound = [];       // every inbound message of the game, in log order
  let promptsSeen = {};   // prompt id -> when the caller's phone showed it
  let askSubject = null;  // the form is open for: { kind: 'goal' | 'penalty' | 'none', seq?, ref?, team? }

  const allEvents = () => Object.values(eventsBySeq).sort((a, b) => a.seq - b.seq);
  const lengthOptions = () => Rules.PICKER_OUTCOMES.map((outcome) => [outcome, Rules.OUTCOME_LABELS[outcome]]);

  function onInbound(message) {
    if (!message || inbound.some((each) => each.id === message.id)) return;
    inbound.push(message);
    renderPrompts();
  }

  function promptStatus(record) {
    if (record.status === 'withdrawn') return ['Withdrawn', ''];
    if (record.status === 'answered') {
      if (!Rules.PROMPT_FIELDS.includes(record.prompt.field)) return ['Acknowledged', 'good'];
      if (record.answer === Rules.ANSWER.ACCEPT_THEIRS) return ['Accepted' + (record.changed ? '' : ' · no change'), 'good'];
      return ['Kept mine', 'bad'];
    }
    return promptsSeen[record.id] ? ['Delivered', 'warning'] : ['Sent', ''];
  }

  // Every prompt of the game, newest first, with its context (the sender's view when it was made) and its status.
  function renderPrompts() {
    const events = allEvents();
    const game = Rules.applyEvents(events, inbound);
    const rows = game.prompts.slice().reverse().map((record) => {
      const card = Prompts.cardText(record, game.state, teamNames, eventsBySeq);
      const row = document.createElement('div');
      row.className = 'prompt-row ' + record.status;
      const text = document.createElement('div');
      text.className = 'prompt-text';
      const sentence = document.createElement('div');
      sentence.className = 'sentence';
      sentence.textContent = Pages.formatTime(record.receivedAt).slice(0, 8) + ' · ' + Prompts.sentence(card);
      const context = document.createElement('div');
      context.className = 'context';
      context.textContent = [card.context && 'Sent with: ' + card.context, record.status === 'open' && card.since].filter(Boolean).join(' · ');
      text.append(sentence, context);
      const [label, className] = promptStatus(record);
      const status = document.createElement('span');
      setPill(status, label, className);
      row.append(text, status);
      if (record.status === 'open') {
        const withdraw = document.createElement('button');
        withdraw.dataset.withdraw = record.id;
        withdraw.textContent = 'Withdraw';
        row.append(withdraw);
      }
      return row;
    });
    $('prompt-list').replaceChildren(...rows);
    $('prompt-count').textContent = rows.length ? '(' + game.prompts.filter((record) => record.status === 'open').length + ' open)' : '';
  }

  // The claims the form offers for a subject: [label, field, theirs, mine, needsLength].
  function claimsFor(subject) {
    const other = Rules.otherTeam(subject.team);
    if (subject.kind === 'goal') return [
      ['Confirm it was for ' + teamNames[subject.team], 'goal_team', subject.team, subject.team],
      ['It should be for ' + teamNames[other], 'goal_team', other, subject.team],
      ['It should not be there', 'extra_goal', null, subject.team],
    ];
    if (subject.kind === 'penalty') return [
      ['Confirm it is on ' + teamNames[subject.team], 'penalty_team', subject.team, subject.team],
      ['It should be on ' + teamNames[other], 'penalty_team', other, subject.team],
      ['Confirm its length is…', 'penalty_outcome', null, subject.outcome || null, true],
      ['It should not be there', 'extra_penalty', null, subject.team],
    ];
    const claims = [];
    for (const team of Rules.TEAMS) claims.push(['A goal for ' + teamNames[team] + ' is missing', 'missing_goal', team, null]);
    for (const team of Rules.TEAMS) claims.push(['A penalty on ' + teamNames[team] + ' is missing (length optional)', 'missing_penalty', { team }, null, true]);
    claims.push(['Just a note (text only)', 'note', null, null]);
    return claims;
  }

  function openAskForm(subject, title) {
    askSubject = subject;
    $('ask-title').textContent = title;
    const options = claimsFor(subject).map(([label], index) => new Option(label, index));
    $('ask-claim').replaceChildren(...options);
    const lengths = lengthOptions().map(([value, label]) => new Option(label, value));
    if (subject.kind === 'none') lengths.unshift(new Option('length unknown', ''));
    $('ask-length').replaceChildren(...lengths);
    if (subject.outcome) $('ask-length').value = subject.outcome;
    $('ask-text').value = '';
    $('ask-error').textContent = '';
    $('ask-form').hidden = false;
    showAskLength();
  }
  function showAskLength() {
    const claim = askSubject && claimsFor(askSubject)[$('ask-claim').value];
    $('ask-length').hidden = !(claim && claim[4]);
  }

  function postInbound(body) {
    return fetch('/trader/prompt?' + Pages.gameQuery(params), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
    }).then(async (response) => {
      if (!response.ok) throw new Error((await response.text()).trim() || 'HTTP ' + response.status);
      onInbound(await response.json()); // it also arrives on the feed; whichever is second is dropped
    });
  }

  function sendPrompt() {
    const subject = askSubject;
    const [, field, theirsOfClaim, mine, needsLength] = claimsFor(subject)[$('ask-claim').value];
    let theirs = theirsOfClaim;
    const length = $('ask-length').value;
    if (needsLength && field === 'penalty_outcome') theirs = length;
    if (needsLength && field === 'missing_penalty' && length) theirs = Object.assign({ outcome: length }, theirs);
    const text = $('ask-text').value.trim();
    if (field === 'note' && !text) { $('ask-error').textContent = 'Write the note first.'; return; }

    // The context is this page's view of the game right now: the state after the newest event it has.
    const events = allEvents();
    const latest = events[events.length - 1];
    const game = Rules.applyEvents(events, inbound);
    const goalSeqs = game.standing.filter((event) => event.type === Rules.EVENT.GOAL).map((event) => event.seq);
    const about = { kind: subject.kind };
    if (subject.seq) about.seq = subject.seq;
    if (subject.ref) about.ref = subject.ref;
    const prompt = {
      about, field, text: text || undefined,
      context: Prompts.contextFromState(latest ? latest.state : Rules.initialState(), latest ? latest.seq : 0, about, goalSeqs),
    };
    if (theirs !== null) prompt.theirs = theirs;
    if (mine !== null) prompt.mine = mine;
    $('ask-send').disabled = true;
    postInbound({ type: 'prompt', sentAt: Date.now() + serverClockOffset, prompt })
      .then(() => { $('ask-form').hidden = true; askSubject = null; })
      .catch((error) => { $('ask-error').textContent = 'Not sent: ' + error.message; })
      .finally(() => { $('ask-send').disabled = false; });
  }

  document.addEventListener('click', (click) => {
    const ask = click.target.closest('button[data-ask-seq]');
    const withdraw = click.target.closest('button[data-withdraw]');
    if (ask) {
      const event = eventsBySeq[ask.dataset.askSeq];
      if (!event) return;
      if (event.type === Rules.EVENT.GOAL) {
        openAskForm({ kind: 'goal', seq: event.seq, team: event.team }, 'Ask about #' + event.seq + ' ' + Rules.describe(event, teamNames, eventsBySeq));
      } else {
        // The penalty as it stands now (its team or length may have changed since the call).
        const ref = event.ref || 'p' + event.seq;
        const events = allEvents();
        const latest = events[events.length - 1];
        const penalty = (latest && latest.state.penalties && Rules.findPenalty(latest.state, ref)) || { team: event.team, outcome: null };
        openAskForm({ kind: 'penalty', seq: event.seq, ref, team: penalty.team, outcome: penalty.outcome },
          'Ask about #' + event.seq + ' PENALTY ' + teamNames[penalty.team] + ' · ' + Rules.penaltyLabel(penalty));
      }
    } else if (withdraw) {
      withdraw.disabled = true;
      postInbound({ type: 'prompt_withdrawn', sentAt: Date.now() + serverClockOffset, promptRef: withdraw.dataset.withdraw })
        .catch(() => { withdraw.disabled = false; });
    }
  });
  $('ask-general').addEventListener('click', () => openAskForm({ kind: 'none' }, 'Ask about something the caller has not entered'));
  $('ask-claim').addEventListener('change', showAskLength);
  $('ask-send').addEventListener('click', sendPrompt);
  $('ask-cancel').addEventListener('click', () => { $('ask-form').hidden = true; askSubject = null; });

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
      else if (message.type === 'inbound') onInbound(message.inbound);
      else if (message.type === 'inbound_seen') { promptsSeen[message.id] = message.at; renderPrompts(); }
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
