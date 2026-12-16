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
    PENALTY_CALLED: 'penalty_called',            // team, ref (new penalty id): the arm goes up
    DELAYED_PENALTY_ENDED: 'delayed_penalty_ended', // ref: the arm comes down (end of the delayed call, not of the time
                                                 // served, which the app never tracks). puck_dead does the same for
                                                 // every delayed penalty that has its length
    PENALTY_OUTCOME: 'penalty_outcome',          // ref, outcome: the length, set at any time, changeable
    GOAL: 'goal',                                // team
    REVIEW_ON: 'review_on',                      // POTENTIAL REVIEW: opens a review of nothing in particular, no team
    REVIEW_OFF: 'review_off',                    // ends it: the call stands
    // ---- the menu (rarer events), see "Reviews and penalty shots" below ----
    REVIEW_OPENED: 'review_opened',              // ref (new review id), targetKind, targetRef?, team? (the challenging team)
    REVIEW_RESULT: 'review_result',              // ref, result; outcome (reduced / upgraded); team (goal_awarded)
    PENALTY_SHOT_AWARDED: 'penalty_shot_awarded', // team, ref (new shot id)
    PENALTY_SHOT_STARTED: 'penalty_shot_started', // ref
    PENALTY_SHOT_RESULT: 'penalty_shot_result',  // ref, scored
    PUCK_LIVE: 'puck_live',
    PUCK_DEAD: 'puck_dead',
    GOALIE_PULLED: 'goalie_pulled',              // team
    GOALIE_BACK: 'goalie_back',                  // team
    SHOOTOUT_SHOOTER: 'shootout_shooter',        // team
    SHOOTOUT_SHOT_STARTED: 'shootout_shot_started',
    SHOOTOUT_GOAL: 'shootout_goal',
    SHOOTOUT_MISS: 'shootout_miss',
    UNDO: 'undo',                                // undoes
    PROMPT_ANSWER: 'prompt_answer',              // ref (the prompt's id), answer: see "Prompts" below
  };

  // Logs written before penalties became records. Still replayed (see applyEvent); never sent any more.
  const LEGACY = { DELAYED_PENALTY_ON: 'delayed_penalty_on', DELAYED_PENALTY_OFF: 'delayed_penalty_off' };

  // What a penalty turned out to be. The caller's picker offers PICKER_OUTCOMES; the rest are accepted for later.
  const OUTCOMES = ['minor', 'double_minor', 'major', 'match', 'misconduct', 'game_misconduct', 'no_penalty', 'rescinded'];
  const PICKER_OUTCOMES = ['minor', 'double_minor', 'major', 'no_penalty'];
  const OUTCOME_LABELS = {
    minor: '2 MIN', double_minor: '4 MIN', major: '5 MIN', match: 'MATCH', misconduct: '10 MIN',
    game_misconduct: 'GAME MISC', no_penalty: 'NO PENALTY', rescinded: 'RESCINDED',
  };
  const OUTCOME_OF_MINUTES = { 2: 'minor', 4: 'double_minor', 5: 'major' };

  // Results a review may have, by what it is attached to (the reference model's REVIEW_RESULTS).
  const REVIEW_RESULTS = {
    goal: ['stands', 'overturned'],
    penalty: ['stands', 'overturned', 'reduced', 'upgraded'],
    none: ['stands', 'goal_awarded', 'overturned'],
    penalty_shot: ['stands', 'overturned'],
  };
  const RESULT_LABELS = { stands: 'STANDS', overturned: 'OVERTURNED', reduced: 'REDUCED', upgraded: 'UPGRADED', goal_awarded: 'GOAL AWARDED' };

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
      goals: [],                                   // { id, team, seq, period, overturned, penaltyShot } oldest first, see addGoal
      possession: null,                            // OT only: null | 'home' | 'away'
      penalties: [],                               // { id, team, calledSeq, delayed, outcome } oldest first, see addPenalty
      reviews: [],                                 // { id, openedSeq, targetKind, targetRef, challengeBy, result } result null = open
      potentialReview: false,                      // a review with no challenging team is open (the POTENTIAL REVIEW toggle)
      penaltyShots: [],                            // { id, team, stage, goalRef, resultSeq } stage: awarded | in_progress | scored | missed
      failedChallenges: { home: 0, away: 0 },      // lost coach's challenges per team: the first costs 2 minutes, later ones 4
      puckLive: false,
      goaliePulled: { home: false, away: false },
      shootout: { shooter: null, shotInProgress: false, goals: { home: 0, away: 0 } },
      leftTeamInFirstPeriod: null,                 // caller layout only; null = away on the left
    };
  }

  const findPenalty = (state, ref) => state.penalties.find((penalty) => penalty.id === ref);

  // A new penalty record. `delayed` = the arm is up; `outcome` = null until the length is known;
  // `whistled` = PUCK DEAD has been tapped since the call (see PUCK_DEAD and PENALTY_OUTCOME).
  // Any number may be open on either team. Sets danger in regulation, like a goal.
  // `auto` = 'failed_challenge' for the penalty a lost challenge adds (never delayed, its length known);
  // `washedOutBy` = the goal that made it NO PENALTY (see setOutcome).
  function addPenalty(state, id, team, seq, options) {
    if (idInUse(state, id)) return; // an id already used: skipped, the log is never refused
    const { delayed = true, outcome = null, auto = null } = options || {};
    state.penalties.push({ id, team, calledSeq: seq, delayed, outcome, whistled: false, auto, washedOutBy: null });
    dangerInRegulation(state);
  }

  // ---------------------------------------------------------------- Reviews and penalty shots (the menu)
  const findGoal = (state, ref) => state.goals.find((goal) => goal.id === ref);
  const findReview = (state, ref) => state.reviews.find((review) => review.id === ref);
  const findShot = (state, ref) => state.penaltyShots.find((shot) => shot.id === ref);
  const openReview = (state) => state.reviews.find((review) => review.result === null);
  const activeShot = (state) => state.penaltyShots.find((shot) => shot.stage === 'awarded' || shot.stage === 'in_progress');
  // Goals, penalties, reviews and penalty shots share one id space.
  function idInUse(state, ref) {
    return [state.goals, state.penalties, state.reviews, state.penaltyShots].some((records) => records.some((record) => record.id === ref));
  }
  const challengePenaltyId = (reviewId) => reviewId + ':penalty'; // the penalty a lost challenge adds

  // Level 1 set by the events of this block and by GOAL / PENALTY / DANGER / SAFE goes through here, so that
  // applyEvents can tell whether the newest event set it, even to the value it already had (`safetySet`, spec 7.2).
  let safetyWasSet = false;
  function setSafety(state, value) { state.safety = value; safetyWasSet = true; }
  function dangerInRegulation(state) { if (isRegulation(state.period)) setSafety(state, 'danger'); }

  // A new goal record, on the score. Sets danger in regulation.
  function addGoal(state, id, team, seq, penaltyShot) {
    state.goals.push({ id, team, seq, period: state.period, overturned: false, penaltyShot: !!penaltyShot });
    state.score[team] += 1;
    dangerInRegulation(state);
  }
  function overturnGoal(state, goal) {                             // off the score; kept in the list, marked
    if (!goal || goal.overturned) return;
    goal.overturned = true;
    state.score[goal.team] = Math.max(0, state.score[goal.team] - 1);
  }
  // A standing goal taken away (a review overturned it, or an accepted extra_goal correction): off the score, and the
  // penalties that goal washed out are owed again, so they go back to open.
  function removeGoal(state, goal) {
    overturnGoal(state, goal);
    reopenWashedOut(state, goal);
  }
  // The penalties a goal washed out are open again: the goal no longer stands, or now belongs to the other team.
  function reopenWashedOut(state, goal) {
    for (const penalty of state.penalties) {
      if (penalty.outcome === 'no_penalty' && penalty.washedOutBy === goal.id) setOutcome(state, penalty, null);
    }
  }
  // A standing goal given to the other team (an accepted goal_team correction): the record and the score move together.
  function moveGoal(state, goal, team) {
    state.score[goal.team] = Math.max(0, state.score[goal.team] - 1);
    goal.team = team;
    state.score[team] += 1;
    reopenWashedOut(state, goal);
  }

  // Set a penalty's outcome (null reopens it). `no_penalty` remembers the goal that washed it out: the newest standing
  // goal by the other team since the call, so that overturning that goal reopens the penalty.
  function setOutcome(state, penalty, outcome) {
    penalty.outcome = outcome;
    // If PUCK DEAD was tapped after the call, the whistle has gone and the length is all the delayed call was waiting
    // for. Otherwise the arm stays up until PUCK DEAD or ARM DOWN. A penalty called while the puck already shows dead
    // has had no whistle tapped since: that caller is taken not to be using the puck button, so nothing ends it for them.
    if (outcome && penalty.whistled) penalty.delayed = false;
    penalty.washedOutBy = null;
    if (outcome === 'no_penalty') {
      const goals = state.goals.filter((goal) => goal.team !== penalty.team && !goal.overturned && goal.seq > penalty.calledSeq);
      if (goals.length) penalty.washedOutBy = goals.reduce((a, b) => (b.seq > a.seq ? b : a)).id;
    }
  }

  // What a review attaches to when the event names nothing: the most recent goal, penalty or resulted penalty shot
  // still in force (a scored penalty shot wins over the goal it made).
  function defaultReviewTarget(state) {
    let newest = null;
    const consider = (seq, rank, kind, ref) => {
      if (!newest || seq > newest.seq || (seq === newest.seq && rank > newest.rank)) newest = { seq, rank, kind, ref };
    };
    for (const goal of state.goals) if (!goal.overturned) consider(goal.seq, 0, 'goal', goal.id);
    for (const penalty of state.penalties) if (penalty.outcome !== 'rescinded') consider(penalty.calledSeq, 0, 'penalty', penalty.id);
    for (const shot of state.penaltyShots) if (shot.resultSeq !== null) consider(shot.resultSeq, 1, 'penalty_shot', shot.id);
    return newest ? { kind: newest.kind, ref: newest.ref } : { kind: 'none', ref: null };
  }

  // The { kind, ref } a review_opened event attaches to, or null when it names something that is not in force.
  function reviewTarget(state, event) {
    switch (event.targetKind) {
      case undefined: case null: return defaultReviewTarget(state);
      case 'none': return { kind: 'none', ref: null };
      case 'goal': {
        const goal = findGoal(state, event.targetRef);
        return goal && !goal.overturned ? { kind: 'goal', ref: goal.id } : null;
      }
      case 'penalty': {
        const penalty = findPenalty(state, event.targetRef);
        return penalty && penalty.outcome !== 'rescinded' ? { kind: 'penalty', ref: penalty.id } : null;
      }
      case 'penalty_shot': {
        const shot = findShot(state, event.targetRef);
        return shot && (shot.stage === 'scored' || shot.stage === 'missed') ? { kind: 'penalty_shot', ref: shot.id } : null;
      }
      default: return null;
    }
  }

  // Why a review may not be opened now (null = it may). One review at a time; a coach's challenge (a team) only in
  // regulation and never of a penalty shot.
  function reviewOpenedProblem(state, event) {
    if (openReview(state)) return 'a review is already open';
    const target = reviewTarget(state, event);
    if (!target) return 'the review names something that is not in force';
    if (event.team != null) {
      if (!TEAMS.includes(event.team)) return 'team must be home or away';
      if (!isRegulation(state.period)) return "no coach's challenge outside regulation";
      if (target.kind === 'penalty_shot') return 'a penalty shot is reviewed, not challenged';
    }
    if (event.ref != null && idInUse(state, event.ref)) return 'that id is already in use';
    return null;
  }

  function reviewResultProblem(state, event) {
    const review = findReview(state, event.ref);
    if (!review || review.result !== null) return 'no open review with that id';
    if (!(REVIEW_RESULTS[review.targetKind] || []).includes(event.result)) return 'that review cannot end that way';
    if (review.targetKind === 'penalty' && (event.result === 'reduced' || event.result === 'upgraded') && !OUTCOMES.includes(event.outcome)) {
      return 'needs the new outcome';
    }
    if (event.result === 'goal_awarded' && !TEAMS.includes(event.team)) return 'an awarded goal needs its team';
    return null;
  }

  // A review's result, applied. An event that cannot be applied changes nothing.
  function applyReviewResult(state, event) {
    if (reviewResultProblem(state, event)) return;
    const review = findReview(state, event.ref);
    const result = event.result;
    if (review.targetKind === 'goal' && result === 'overturned') {
      const goal = findGoal(state, review.targetRef);
      if (!goal) return;
      removeGoal(state, goal);
    } else if (review.targetKind === 'penalty' && result !== 'stands') {
      const penalty = findPenalty(state, review.targetRef);
      if (!penalty) return;
      setOutcome(state, penalty, result === 'overturned' ? 'rescinded' : event.outcome);
    } else if (result === 'goal_awarded') {
      addGoal(state, 'g' + event.seq, event.team, event.seq, false);
    } else if (review.targetKind === 'penalty_shot' && result === 'overturned') {
      const shot = findShot(state, review.targetRef);              // goal <-> no goal
      if (!shot) return;
      if (shot.stage === 'scored') {
        overturnGoal(state, findGoal(state, shot.goalRef));
        shot.stage = 'missed';
      } else {
        shot.stage = 'scored';
        shot.goalRef = 'g' + event.seq;
        addGoal(state, shot.goalRef, shot.team, event.seq, true);
      }
      shot.resultSeq = event.seq;
    }
    review.result = result;
    if (review.challengeBy && result === 'stands') {
      // A lost coach's challenge: 2 minutes the first time, 4 for every later one by that team (rule 38.8).
      const team = review.challengeBy;
      state.failedChallenges[team] += 1;
      addPenalty(state, challengePenaltyId(review.id), team, event.seq,
        { delayed: false, outcome: state.failedChallenges[team] === 1 ? 'minor' : 'double_minor', auto: 'failed_challenge' });
    }
  }

  // potentialReview follows the open review (kept in the state for the toggle and for older readers).
  function syncPotentialReview(state) {
    const review = openReview(state);
    state.potentialReview = !!review && !review.challengeBy;
  }

  // Apply one event to the state (changes `state` in place). `book` = replay's notes beside the state (the prompts,
  // see "Prompts"); without it a prompt_answer changes nothing.
  function applyEvent(state, event, book) {
    const team = event.team;
    switch (event.type) {
      case EVENT.PROMPT_ANSWER: if (book) answerPrompt(state, event, book); break; // see "Prompts"
      case EVENT.SIDES_CONFIRMED: state.leftTeamInFirstPeriod = event.leftTeam; break;
      case EVENT.PERIOD_CHANGED: state.period = event.period; break; // danger / safe carries over
      case EVENT.DANGER: setSafety(state, 'danger'); break;
      case EVENT.SAFE: setSafety(state, 'safe'); break;               // the only way back from danger
      case EVENT.POSSESSION: state.possession = team; break;
      case EVENT.GOAL: {
        const id = event.ref || 'g' + event.seq;
        if (TEAMS.includes(team) && !idInUse(state, id)) addGoal(state, id, team, event.seq, false);
        break;
      }
      case EVENT.PENALTY_CALLED: addPenalty(state, event.ref || 'p' + event.seq, team, event.seq); break;
      case EVENT.DELAYED_PENALTY_ENDED: {                          // danger stays as it is
        const penalty = findPenalty(state, event.ref);
        if (penalty) penalty.delayed = false;
        break;
      }
      case EVENT.PENALTY_OUTCOME: {                                // changes no danger
        const penalty = findPenalty(state, event.ref);
        if (!penalty || !OUTCOMES.includes(event.outcome)) break;
        setOutcome(state, penalty, event.outcome);                 // see setOutcome for when it also ends the delayed call
        break;
      }
      case LEGACY.DELAYED_PENALTY_ON: addPenalty(state, 'p' + event.seq, team, event.seq); break;
      case LEGACY.DELAYED_PENALTY_OFF: {                           // ended the team's delayed penalty, with its length
        const penalty = state.penalties.filter((each) => each.team === team && each.delayed).pop();
        if (!penalty) break;
        penalty.delayed = false;
        if (OUTCOME_OF_MINUTES[event.minutes]) penalty.outcome = OUTCOME_OF_MINUTES[event.minutes];
        break;
      }
      // POTENTIAL REVIEW is a review of nothing in particular with no challenging team; turning it off = the call stands.
      case EVENT.REVIEW_ON:
        if (!openReview(state)) {
          state.reviews.push({ id: 'r' + event.seq, openedSeq: event.seq, targetKind: 'none', targetRef: null, challengeBy: null, result: null });
        }
        syncPotentialReview(state);
        break;
      case EVENT.REVIEW_OFF: {
        const review = openReview(state);
        if (review && !review.challengeBy) applyReviewResult(state, { ref: review.id, result: 'stands', seq: event.seq });
        syncPotentialReview(state);
        break;
      }
      case EVENT.REVIEW_OPENED: {
        if (reviewOpenedProblem(state, event)) break;
        const target = reviewTarget(state, event);
        state.reviews.push({ id: event.ref || 'r' + event.seq, openedSeq: event.seq, targetKind: target.kind, targetRef: target.ref,
          challengeBy: TEAMS.includes(team) ? team : null, result: null });
        syncPotentialReview(state);
        break;
      }
      case EVENT.REVIEW_RESULT: applyReviewResult(state, event); syncPotentialReview(state); break;
      case EVENT.PENALTY_SHOT_AWARDED: {
        const id = event.ref || 's' + event.seq;
        if (!TEAMS.includes(team) || idInUse(state, id) || activeShot(state)) break;
        state.penaltyShots.push({ id, team, stage: 'awarded', goalRef: null, resultSeq: null });
        break;
      }
      case EVENT.PENALTY_SHOT_STARTED: {
        const shot = findShot(state, event.ref);
        if (shot && shot.stage === 'awarded') shot.stage = 'in_progress';
        break;
      }
      case EVENT.PENALTY_SHOT_RESULT: {
        const shot = findShot(state, event.ref);
        if (!shot || (shot.stage !== 'awarded' && shot.stage !== 'in_progress') || typeof event.scored !== 'boolean') break;
        shot.stage = event.scored ? 'scored' : 'missed';
        shot.resultSeq = event.seq;
        if (event.scored) {                                        // a goal like any other for the score and danger; ends no penalty
          shot.goalRef = 'g' + event.seq;
          addGoal(state, shot.goalRef, shot.team, event.seq, true);
        }
        break;
      }
      case EVENT.PUCK_LIVE: state.puckLive = true; break;
      case EVENT.PUCK_DEAD:                                        // the whistle
        state.puckLive = false;
        // It also brings down the arm of every delayed penalty whose length is known. One with no length yet stays up.
        for (const penalty of state.penalties) {
          if (!penalty.delayed) continue;
          penalty.whistled = true;
          if (penalty.outcome) penalty.delayed = false;
        }
        break;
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

  // ---------------------------------------------------------------- Prompts (docs/caller-spec.md 3.1, 6.4, 7.3)
  // A prompt is an inbound message: a question to the caller about one thing in the game, from a trader or (later) the
  // selection service. It is not a caller event: it has no seq and cannot be undone. The server stamps it with
  // `afterSeq`, and replay applies it after that caller event and before the next one, so every reader gets the same
  // result. The caller answers with a normal event, prompt_answer { ref, answer }, which UNDO takes back like any other.
  //
  // prompt = { id, about: { kind, seq?, ref? }, field, theirs?, mine?, text?, context? }. `field` names the claim:
  const PROMPT_FIELDS = ['goal_team', 'extra_goal', 'missing_goal', 'penalty_team', 'penalty_outcome', 'extra_penalty',
    'missing_penalty', 'score', 'period'];
  // Any other field (e.g. "note") is shown with its text and can only be acknowledged.
  const ANSWER = { KEEP_MINE: 'keep_mine', ACCEPT_THEIRS: 'accept_theirs' };
  const isScore = (value) => !!value && TEAMS.every((team) => Number.isInteger(value[team]) && value[team] >= 0);

  // The penalty a prompt is about: by its id, or by the seq of the event that called it.
  function promptPenalty(state, about) {
    if (!about) return undefined;
    return findPenalty(state, about.ref) || (about.seq ? state.penalties.find((penalty) => penalty.calledSeq === about.seq) : undefined);
  }
  // The goal a prompt is about: the standing record in state.goals with the seq of the event that entered it. That
  // covers every kind of goal: a GOAL tap, a goal awarded on review, a penalty-shot goal and a correction's goal.
  // An overturned goal is not found: it is no longer on the score.
  const promptGoal = (state, about) => (about ? state.goals.find((goal) => goal.seq === about.seq && !goal.overturned) : undefined);

  function applyInbound(book, message) {
    if (message.type === 'prompt' && message.prompt) {
      const id = message.prompt.id || message.id;
      if (book.prompts.some((record) => record.id === id)) return;
      book.prompts.push({
        id, from: message.from || '', afterSeq: message.afterSeq || 0, sentAt: message.sentAt, receivedAt: message.receivedAt,
        prompt: message.prompt, status: 'open', answer: null, answeredSeq: null, changed: false,
      });
    } else if (message.type === 'prompt_withdrawn') {
      const record = book.prompts.find((each) => each.id === message.promptRef && each.status === 'open');
      if (record) record.status = 'withdrawn';
    }
  }

  // accept_theirs: take the sender's value, where the rules can express it. Returns whether the state changed.
  // Goals and penalties are added and changed through the same functions the taps use (addGoal, removeGoal, moveGoal,
  // addPenalty, setOutcome), so the score always says what state.goals says (the price selection service reads both)
  // and every record has the same keys.
  // Level-1 danger: a correction that adds or moves a goal or a penalty (missing_goal, goal_team, a score that goes up,
  // missing_penalty, penalty_team) sets danger in regulation, exactly like the GOAL or PENALTY tap it stands for.
  // Removing one, a length and the period change no danger, like their own taps.
  function applyCorrection(state, event, prompt) {
    const theirs = prompt.theirs;
    switch (prompt.field) {
      case 'period':
        if (!PERIODS.includes(theirs) || theirs === state.period) return false;
        state.period = theirs;
        return true;
      case 'score': {
        if (!isScore(theirs) || TEAMS.every((team) => theirs[team] === state.score[team])) return false;
        const wentUp = TEAMS.some((team) => theirs[team] > state.score[team]);
        for (const team of TEAMS) state.score[team] = theirs[team];
        if (wentUp) dangerInRegulation(state);
        return true;
      }
      case 'goal_team': {
        const goal = promptGoal(state, prompt.about);
        if (!goal || !TEAMS.includes(theirs) || goal.team === theirs) return false;
        moveGoal(state, goal, theirs);
        dangerInRegulation(state);
        return true;
      }
      case 'extra_goal': {
        const goal = promptGoal(state, prompt.about);
        if (!goal) return false;
        removeGoal(state, goal);                                     // as a review that overturns it
        return true;
      }
      case 'missing_goal': {
        const team = theirs && theirs.team ? theirs.team : theirs;
        const id = 'gc' + event.seq;
        if (!TEAMS.includes(team) || idInUse(state, id)) return false;
        // As a GOAL tap would record it; its id, like a correction's penalty, names the answer that added it.
        addGoal(state, id, team, event.seq, false);
        return true;
      }
      case 'penalty_team': {
        const penalty = promptPenalty(state, prompt.about);
        if (!penalty || !TEAMS.includes(theirs) || penalty.team === theirs) return false;
        penalty.team = theirs;
        dangerInRegulation(state);
        return true;
      }
      case 'penalty_outcome': {
        const penalty = promptPenalty(state, prompt.about);
        if (!penalty || !OUTCOMES.includes(theirs) || penalty.outcome === theirs) return false;
        setOutcome(state, penalty, theirs);                          // as PENALTY_OUTCOME
        return true;
      }
      case 'extra_penalty': {
        const penalty = promptPenalty(state, prompt.about);
        if (!penalty || penalty.outcome === 'rescinded') return false;
        setOutcome(state, penalty, 'rescinded');
        penalty.delayed = false;
        return true;
      }
      case 'missing_penalty': {
        const team = theirs && theirs.team ? theirs.team : theirs;
        const outcome = (theirs && theirs.outcome) || null;
        const id = 'pc' + event.seq;
        if (!TEAMS.includes(team) || (outcome && !OUTCOMES.includes(outcome)) || idInUse(state, id)) return false;
        // The arm is not known to be up: the chip shows only while the length is missing.
        addPenalty(state, id, team, event.seq, { delayed: false, outcome });
        return true;
      }
      default: return false; // a field the rules do not know: the answer is recorded, nothing changes
    }
  }

  function answerPrompt(state, event, book) {
    const record = book.prompts.find((each) => each.id === event.ref && each.status === 'open');
    if (!record || (event.answer !== ANSWER.KEEP_MINE && event.answer !== ANSWER.ACCEPT_THEIRS)) return;
    if (event.answer === ANSWER.ACCEPT_THEIRS) {
      // A correction's danger shows in the state, but the answer is not flagged as having set level 1 (`safetySet`):
      // the server sends Ubiq a message only if the safety changed, and does not re-send danger while already in danger.
      const wasSet = safetyWasSet;
      record.changed = applyCorrection(state, event, record.prompt);
      safetyWasSet = wasSet;
    }
    record.status = 'answered';
    record.answer = event.answer;
    record.answeredSeq = event.seq;
  }

  // How a prompt stands against the caller's state now:
  //   subject: 'none' (about nothing the caller entered) | 'present' | 'gone' (undone, or removed since)
  //   current: the caller's value for the prompt's field, where there is one
  //   matches: the caller's state already agrees with the sender
  //   actionable: ACCEPT would change the state
  function describePromptState(state, prompt) {
    const theirs = prompt.theirs;
    const view = { subject: 'none', current: undefined, matches: false, actionable: false };
    switch (prompt.field) {
      case 'period': view.current = state.period; view.matches = theirs === state.period; break;
      case 'score':
        view.current = { home: state.score.home, away: state.score.away };
        view.matches = isScore(theirs) && TEAMS.every((team) => theirs[team] === state.score[team]);
        break;
      case 'goal_team':
      case 'extra_goal': {
        const goal = promptGoal(state, prompt.about);
        view.subject = goal ? 'present' : 'gone';
        if (goal) view.current = goal.team;
        view.matches = prompt.field === 'extra_goal' ? !goal : !!goal && goal.team === theirs;
        break;
      }
      case 'penalty_team':
      case 'penalty_outcome':
      case 'extra_penalty': {
        const penalty = promptPenalty(state, prompt.about);
        // A penalty_outcome prompt may be about a penalty the caller rescinded that the sender still has (the price
        // selection service's A4): it is the prompt's subject, not gone, so ACCEPT shows and reinstates it.
        const standing = !!penalty && (penalty.outcome !== 'rescinded' || prompt.field === 'penalty_outcome');
        view.subject = standing ? 'present' : 'gone';
        if (prompt.field === 'extra_penalty') { view.matches = !standing; if (standing) view.current = penalty.team; break; }
        if (!standing) break;
        view.current = prompt.field === 'penalty_team' ? penalty.team : penalty.outcome;
        view.matches = view.current === theirs;
        break;
      }
      case 'missing_goal': view.current = { home: state.score.home, away: state.score.away }; break;
      case 'missing_penalty': break;
      default: return view;
    }
    view.actionable = !view.matches && !(view.subject === 'gone');
    return view;
  }

  // Replay a game's events (in seq order) and inbound messages (in log order) into its current state.
  // Returns { standing, state, prompts }: `standing` = the events still in force (not undone), oldest first;
  // `prompts` = every prompt of the game, oldest first, each { id, from, afterSeq, sentAt, receivedAt, prompt,
  // status: 'open' | 'answered' | 'withdrawn', answer, answeredSeq, changed } plus describePromptState's fields.
  // Prompts are kept beside the state, not in it: the `state` snapshot every event carries is unchanged by them.
  // An undo removes the newest standing event; an undo is never itself undone.
  function applyEvents(events, inbound) {
    const standing = [];
    for (const event of events) {
      if (!event || !event.type) continue;
      if (event.type === EVENT.UNDO) standing.pop();
      else standing.push(event);
    }
    const state = initialState();
    const book = { prompts: [] };
    // Each inbound message goes after the caller event its afterSeq names; ones with the same afterSeq keep log order.
    const messages = (inbound || []).filter((message) => message && message.type)
      .map((message, index) => ({ message, index }))
      .sort((a, b) => (a.message.afterSeq || 0) - (b.message.afterSeq || 0) || a.index - b.index);
    let next = 0;
    for (const event of standing) {
      while (next < messages.length && (messages[next].message.afterSeq || 0) < event.seq) applyInbound(book, messages[next++].message);
      safetyWasSet = false;                                          // see setSafety
      applyEvent(state, event, book);
    }
    while (next < messages.length) applyInbound(book, messages[next++].message);
    const prompts = book.prompts.map((record) => Object.assign(record, describePromptState(state, record.prompt)));
    // safetySet: the newest event set level 1, even to the value it already had (false when the newest is an undo).
    const safetySet = safetyWasSet && standing.length > 0 && standing[standing.length - 1] === events[events.length - 1];
    return { standing, state, prompts, safetySet };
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
      case EVENT.PROMPT_ANSWER: // any period, as long as the prompt is open: answering never waits for anything
        return (event.answer === ANSWER.KEEP_MINE || event.answer === ANSWER.ACCEPT_THEIRS) &&
          (game.prompts || []).some((record) => record.id === event.ref && record.status === 'open');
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
      case EVENT.GOAL: return !event.ref || !idInUse(state, event.ref);
      case EVENT.PENALTY_CALLED: return !event.ref || !idInUse(state, event.ref);    // any number, even with one open
      case EVENT.DELAYED_PENALTY_ENDED: {
        const penalty = findPenalty(state, event.ref);
        return !!penalty && penalty.delayed;
      }
      case EVENT.PENALTY_OUTCOME: {
        const penalty = findPenalty(state, event.ref);
        return !!penalty && OUTCOMES.includes(event.outcome) && penalty.outcome !== event.outcome;
      }
      case EVENT.REVIEW_ON: return !openReview(state);               // one review at a time, a challenge included
      case EVENT.REVIEW_OFF: return state.potentialReview;
      case EVENT.REVIEW_OPENED: return !reviewOpenedProblem(state, event);
      case EVENT.REVIEW_RESULT: return !reviewResultProblem(state, event);
      case EVENT.PENALTY_SHOT_AWARDED:
        return TEAMS.includes(team) && !activeShot(state) && (!event.ref || !idInUse(state, event.ref));
      case EVENT.PENALTY_SHOT_STARTED: {
        const shot = findShot(state, event.ref);
        return !!shot && shot.stage === 'awarded';
      }
      case EVENT.PENALTY_SHOT_RESULT: {
        const shot = findShot(state, event.ref);
        return !!shot && (shot.stage === 'awarded' || shot.stage === 'in_progress') && typeof event.scored === 'boolean';
      }
      case EVENT.PUCK_LIVE: return !state.puckLive;
      case EVENT.PUCK_DEAD: return state.puckLive;
      case EVENT.GOALIE_PULLED: return !state.goaliePulled[team];
      case EVENT.GOALIE_BACK: return state.goaliePulled[team];
      default: return false;                                         // shootout events outside the shootout
    }
  }

  // Short label of one penalty for chips and badges, e.g. "ARM UP · ?", "ARM UP · 2 MIN", "? MIN" (arm down, no length).
  function penaltyLabel(penalty) {
    const outcome = penalty.outcome ? OUTCOME_LABELS[penalty.outcome] || penalty.outcome : '? MIN';
    return penalty.delayed ? 'ARM UP · ' + (penalty.outcome ? outcome : '?') : outcome;
  }

  // What a review is about, e.g. "GOAL TOR", "PENALTY BOS", "NOTHING ENTERED".
  function reviewTargetLabel(state, review, teamNames) {
    const record = review.targetKind === 'goal' ? findGoal(state, review.targetRef)
      : review.targetKind === 'penalty' ? findPenalty(state, review.targetRef)
      : review.targetKind === 'penalty_shot' ? findShot(state, review.targetRef) : null;
    if (!record) return 'NOTHING ENTERED';
    return (review.targetKind.replace('_', ' ').toUpperCase() + ' ' + (teamNames[record.team] || '')).trim();
  }

  // Human description of an event, e.g. "GOAL TOR", "PENALTY BOS · 2 MIN", "UNDO GOAL TOR".
  // teamNames = { home: 'TOR', away: 'BOS' }; eventsBySeq = optional { seq: event }, to name what an undo took back.
  function describe(event, teamNames, eventsBySeq) {
    const name = teamNames[event.team] || '';
    switch (event.type) {
      case EVENT.SIDES_CONFIRMED: return 'SIDES ' + teamNames[event.leftTeam] + ' LEFT';
      case EVENT.PERIOD_CHANGED: return periodLabel(event.period);
      case EVENT.DANGER: return 'DANGER';
      case EVENT.SAFE: return 'SAFE';
      case EVENT.POSSESSION: return 'POSSESSION ' + name;
      case EVENT.PENALTY_CALLED: return 'PENALTY ' + name;
      case EVENT.DELAYED_PENALTY_ENDED:
      case EVENT.PENALTY_OUTCOME: {
        // These name the penalty, not the team: read its team from the state the event carries.
        const penalty = event.state && event.state.penalties && findPenalty(event.state, event.ref);
        const what = event.type === EVENT.DELAYED_PENALTY_ENDED ? 'ARM DOWN' : '· ' + (OUTCOME_LABELS[event.outcome] || event.outcome);
        return ['PENALTY', penalty && teamNames[penalty.team], what].filter(Boolean).join(' ');
      }
      case LEGACY.DELAYED_PENALTY_ON: return 'DELAYED PENALTY ' + name;
      case LEGACY.DELAYED_PENALTY_OFF:
        return 'DELAYED PENALTY ' + name + ' OFF' + (event.minutes ? ' · ' + event.minutes + ' MIN' : '');
      case EVENT.GOAL: return 'GOAL ' + name;
      case EVENT.REVIEW_ON: return 'POTENTIAL REVIEW';
      case EVENT.REVIEW_OFF: return 'POTENTIAL REVIEW OFF';
      case EVENT.REVIEW_OPENED: {
        const review = event.state && event.state.reviews && findReview(event.state, event.ref);
        return (name ? 'CHALLENGE ' + name : 'REVIEW') + (review ? ' · ' + reviewTargetLabel(event.state, review, teamNames) : '');
      }
      case EVENT.REVIEW_RESULT: {
        const review = event.state && event.state.reviews && findReview(event.state, event.ref);
        const challenger = review && review.challengeBy;
        return (challenger ? 'CHALLENGE ' + teamNames[challenger] : 'REVIEW') + ' ' + (RESULT_LABELS[event.result] || event.result) +
          (event.result === 'goal_awarded' ? ' ' + name : '') +
          (challenger && event.result === 'stands' ? ' · PENALTY ' + teamNames[challenger] : '');
      }
      case EVENT.PENALTY_SHOT_AWARDED: return 'PENALTY SHOT ' + name;
      case EVENT.PENALTY_SHOT_STARTED:
      case EVENT.PENALTY_SHOT_RESULT: {
        const shot = event.state && event.state.penaltyShots && findShot(event.state, event.ref);
        const what = event.type === EVENT.PENALTY_SHOT_STARTED ? 'START' : event.scored ? 'GOAL' : 'NO GOAL';
        return ['PENALTY SHOT', shot && teamNames[shot.team], what].filter(Boolean).join(' ');
      }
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
      case EVENT.PROMPT_ANSWER: return event.answer === ANSWER.ACCEPT_THEIRS ? 'PROMPT ACCEPTED' : 'PROMPT KEPT MINE';
      case EVENT.UNDO: {
        const target = eventsBySeq && eventsBySeq[event.undoes];
        return target ? 'UNDO ' + describe(target, teamNames, eventsBySeq) : 'UNDO #' + event.undoes;
      }
      default: return event.type || '';
    }
  }

  return {
    HOME, AWAY, TEAMS, PERIODS, EVENT, OUTCOMES, PICKER_OUTCOMES, OUTCOME_LABELS, PROMPT_FIELDS, ANSWER,
    otherTeam, isRegulation, isOvertime, isShootout, periodLabel,
    initialState, applyEvent, applyEvents, leftTeam, isAllowed, describe, findPenalty, penaltyLabel,
    REVIEW_RESULTS, RESULT_LABELS, findGoal, findReview, findShot, openReview, activeShot, defaultReviewTarget, reviewTargetLabel,
  };
})();
