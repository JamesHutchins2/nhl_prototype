// The game rules: event types, the game state, how events change it, what may be tapped when, and how to describe events.
// This is the ONLY place game logic lives (see ARCHITECTURE.md). The caller page runs it; the trader page only reads the
// `state` that every event carries.
'use strict';

const Rules = (() => {
  const HOME = 'home';
  const AWAY = 'away';
  const TEAMS = [AWAY, HOME];
  const PERIODS = ['P1', 'P2', 'P3', 'OT', 'SHOOTOUT'];

  // Every event type the caller can send. The extra field each one carries is listed in ARCHITECTURE.md.
  const EVENT = {
    SIDES_CONFIRMED: 'sides_confirmed',          // leftTeam
    PERIOD_CHANGED: 'period_changed',            // period
    DANGER: 'danger',
    SAFE: 'safe',
    POSSESSION: 'possession',                    // team
    DELAYED_PENALTY_ON: 'delayed_penalty_on',    // team
    DELAYED_PENALTY_OFF: 'delayed_penalty_off',  // team, minutes (2 / 4 / 5)
    GOAL: 'goal',                                // team
    REVIEW_ON: 'review_on',
    REVIEW_OFF: 'review_off',
    PUCK_LIVE: 'puck_live',
    PUCK_DEAD: 'puck_dead',
    GOALIE_PULLED: 'goalie_pulled',              // team
    GOALIE_BACK: 'goalie_back',                  // team
    SHOOTOUT_SHOOTER: 'shootout_shooter',        // team
    SHOOTOUT_SHOT_STARTED: 'shootout_shot_started',
    SHOOTOUT_GOAL: 'shootout_goal',
    SHOOTOUT_MISS: 'shootout_miss',
    UNDO: 'undo',                                // undoes
  };

  const PERIOD_LABELS = { P1: 'P1', P2: 'P2', P3: 'P3', OT: 'OT', SHOOTOUT: 'SHO' };

  const otherTeam = (team) => (team === HOME ? AWAY : team === AWAY ? HOME : null);
  const isRegulation = (period) => period === 'P1' || period === 'P2' || period === 'P3';
  const isOvertime = (period) => period === 'OT';
  const isShootout = (period) => period === 'SHOOTOUT';
  const periodLabel = (period) => PERIOD_LABELS[period] || period || '';

  // The state at the start of every game.
  function initialState() {
    return {
      period: 'P1',
      safety: null,                                // null (not called yet) | 'danger' | 'safe'
      score: { home: 0, away: 0 },
      possession: null,                            // OT only: null | 'home' | 'away'
      delayedPenalty: { home: false, away: false },
      potentialReview: false,
      puckLive: false,
      goaliePulled: { home: false, away: false },
      shootout: { shooter: null, shotInProgress: false, goals: { home: 0, away: 0 } },
      leftTeamInFirstPeriod: null,                 // caller layout only; null = away on the left
    };
  }

  // Apply one event to the state (changes `state` in place).
  function applyEvent(state, event) {
    const team = event.team;
    switch (event.type) {
      case EVENT.SIDES_CONFIRMED: state.leftTeamInFirstPeriod = event.leftTeam; break;
      case EVENT.PERIOD_CHANGED: state.period = event.period; break; // danger / safe carries over
      case EVENT.DANGER: state.safety = 'danger'; break;
      case EVENT.SAFE: state.safety = 'safe'; break;                  // the only way back from danger
      case EVENT.POSSESSION: state.possession = team; break;
      case EVENT.GOAL:
        state.score[team] += 1;
        if (isRegulation(state.period)) state.safety = 'danger';
        break;
      case EVENT.DELAYED_PENALTY_ON:
        state.delayedPenalty[team] = true;
        if (isRegulation(state.period)) state.safety = 'danger';
        break;
      case EVENT.DELAYED_PENALTY_OFF: state.delayedPenalty[team] = false; break; // danger stays as it is
      case EVENT.REVIEW_ON: state.potentialReview = true; break;
      case EVENT.REVIEW_OFF: state.potentialReview = false; break;
      case EVENT.PUCK_LIVE: state.puckLive = true; break;
      case EVENT.PUCK_DEAD: state.puckLive = false; break;
      case EVENT.GOALIE_PULLED: state.goaliePulled[team] = true; break;
      case EVENT.GOALIE_BACK: state.goaliePulled[team] = false; break;
      case EVENT.SHOOTOUT_SHOOTER: state.shootout.shooter = team; break;
      case EVENT.SHOOTOUT_SHOT_STARTED:
        if (state.shootout.shooter) state.shootout.shotInProgress = true;
        break;
      case EVENT.SHOOTOUT_GOAL:
      case EVENT.SHOOTOUT_MISS: {
        const shootout = state.shootout;
        if (!shootout.shotInProgress) break;
        if (event.type === EVENT.SHOOTOUT_GOAL) shootout.goals[shootout.shooter] += 1;
        shootout.shotInProgress = false;
        shootout.shooter = otherTeam(shootout.shooter); // the other team shoots next
        break;
      }
    }
  }

  // Replay a game's events (in seq order) into its current state.
  // Returns { standing, state }: `standing` = the events still in force (not undone), oldest first.
  // An undo removes the newest standing event; an undo is never itself undone.
  function applyEvents(events) {
    const standing = [];
    for (const event of events) {
      if (!event || !event.type) continue;
      if (event.type === EVENT.UNDO) standing.pop();
      else standing.push(event);
    }
    const state = initialState();
    for (const event of standing) applyEvent(state, event);
    return { standing, state };
  }

  // Team on the left of the caller's screen. Teams change ends every period (OT included), so the
  // 1st-period sides hold in P1, P3 and the shootout, and swap in P2 and OT.
  function leftTeam(state) {
    const firstPeriodLeft = state.leftTeamInFirstPeriod;
    if (!firstPeriodLeft) return AWAY;
    const swapped = state.period === 'P2' || state.period === 'OT';
    return swapped ? otherTeam(firstPeriodLeft) : firstPeriodLeft;
  }

  // May this event be tapped now? `game` = the result of applyEvents. The caller page greys out what returns false.
  function isAllowed(event, game) {
    const { standing, state } = game;
    const period = state.period;
    const team = event.team;
    switch (event.type) {
      case EVENT.UNDO: return standing.length > 0;
      case EVENT.SIDES_CONFIRMED: return standing.length === 0;      // only as the first event of the game
      case EVENT.PERIOD_CHANGED: return PERIODS.includes(event.period) && event.period !== period;
    }
    if (isShootout(period)) {
      const shootout = state.shootout;
      switch (event.type) {
        case EVENT.SHOOTOUT_SHOOTER: return !shootout.shotInProgress && shootout.shooter !== team;
        case EVENT.SHOOTOUT_SHOT_STARTED: return !!shootout.shooter && !shootout.shotInProgress;
        case EVENT.SHOOTOUT_GOAL:
        case EVENT.SHOOTOUT_MISS: return shootout.shotInProgress;
        default: return false;                                       // nothing else exists in the shootout
      }
    }
    // Regulation and overtime.
    switch (event.type) {
      case EVENT.DANGER: return isRegulation(period) && state.safety !== 'danger';
      case EVENT.SAFE: return isRegulation(period);                  // SAFE again while safe re-sends SAFE to Ubiq
      case EVENT.POSSESSION: return isOvertime(period) && state.possession !== team;
      case EVENT.GOAL: return true;
      case EVENT.DELAYED_PENALTY_ON: return !state.delayedPenalty[team];
      case EVENT.DELAYED_PENALTY_OFF: return state.delayedPenalty[team];
      case EVENT.REVIEW_ON: return !state.potentialReview;
      case EVENT.REVIEW_OFF: return state.potentialReview;
      case EVENT.PUCK_LIVE: return !state.puckLive;
      case EVENT.PUCK_DEAD: return state.puckLive;
      case EVENT.GOALIE_PULLED: return !state.goaliePulled[team];
      case EVENT.GOALIE_BACK: return state.goaliePulled[team];
      default: return false;                                         // shootout events outside the shootout
    }
  }

  // Human description of an event, e.g. "GOAL TOR", "DELAYED PENALTY BOS OFF · 2 MIN", "UNDO GOAL TOR".
  // teamNames = { home: 'TOR', away: 'BOS' }; eventsBySeq = optional { seq: event }, to name what an undo took back.
  function describe(event, teamNames, eventsBySeq) {
    const name = teamNames[event.team] || '';
    switch (event.type) {
      case EVENT.SIDES_CONFIRMED: return 'SIDES ' + teamNames[event.leftTeam] + ' LEFT';
      case EVENT.PERIOD_CHANGED: return periodLabel(event.period);
      case EVENT.DANGER: return 'DANGER';
      case EVENT.SAFE: return 'SAFE';
      case EVENT.POSSESSION: return 'POSSESSION ' + name;
      case EVENT.DELAYED_PENALTY_ON: return 'DELAYED PENALTY ' + name;
      case EVENT.DELAYED_PENALTY_OFF:
        return 'DELAYED PENALTY ' + name + ' OFF' + (event.minutes ? ' · ' + event.minutes + ' MIN' : '');
      case EVENT.GOAL: return 'GOAL ' + name;
      case EVENT.REVIEW_ON: return 'POTENTIAL REVIEW';
      case EVENT.REVIEW_OFF: return 'POTENTIAL REVIEW OFF';
      case EVENT.PUCK_LIVE: return 'PUCK LIVE';
      case EVENT.PUCK_DEAD: return 'PUCK DEAD';
      case EVENT.GOALIE_PULLED: return 'GOALIE PULLED ' + name;
      case EVENT.GOALIE_BACK: return 'GOALIE BACK ' + name;
      case EVENT.SHOOTOUT_SHOOTER: return 'SHOOTER ' + name;
      case EVENT.SHOOTOUT_SHOT_STARTED: {
        const shooter = event.state && event.state.shootout.shooter;
        return ('SHOT START ' + (teamNames[shooter] || '')).trim();
      }
      case EVENT.SHOOTOUT_GOAL:
      case EVENT.SHOOTOUT_MISS: {
        // `state` is the state AFTER the event: the shooter has already switched, so the team that shot is the other one.
        const shooter = event.state && otherTeam(event.state.shootout.shooter);
        const result = event.type === EVENT.SHOOTOUT_GOAL ? 'SO GOAL ' : 'SO NO GOAL ';
        return (result + (teamNames[shooter] || '')).trim();
      }
      case EVENT.UNDO: {
        const target = eventsBySeq && eventsBySeq[event.undoes];
        return target ? 'UNDO ' + describe(target, teamNames, eventsBySeq) : 'UNDO #' + event.undoes;
      }
      default: return event.type || '';
    }
  }

  return {
    HOME, AWAY, TEAMS, PERIODS, EVENT,
    otherTeam, isRegulation, isOvertime, isShootout, periodLabel,
    initialState, applyEvent, applyEvents, leftTeam, isAllowed, describe,
  };
})();
