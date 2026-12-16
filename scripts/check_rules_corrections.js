// Checks accept_theirs keeps state.goals in step with the score (goal_team, extra_goal, missing_goal): the price
// selection service reads state.goals. Run: node scripts/check_rules_corrections.js web/static/rules.js
const fs = require('fs'); const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8') + '\n;globalThis.Rules = Rules;';
vm.runInThisContext(src);
const assert = require('assert');
const goal = (seq, team) => ({ seq, type: 'goal', team, tappedAt: seq * 1000 });
const answer = (seq, ref, a) => ({ seq, type: 'prompt_answer', ref, answer: a, tappedAt: seq * 1000 });
const prompt = (id, field, about, theirs, afterSeq) => ({ type: 'prompt', id, afterSeq, prompt: { id, field, about, theirs } });
const base = [{ seq: 1, type: 'sides_confirmed', leftTeam: 'home', tappedAt: 1000 }, goal(2, 'home')];
let g = Rules.applyEvents([...base, answer(3, 'x1', 'accept_theirs')], [prompt('x1', 'goal_team', { kind: 'goal', seq: 2 }, 'away', 2)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 1 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.team, x.overturned]), [['away', false]]);
g = Rules.applyEvents([...base, answer(3, 'x2', 'accept_theirs')], [prompt('x2', 'extra_goal', { kind: 'goal', seq: 2 }, undefined, 2)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 0 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.team, x.overturned]), [['home', true]]);
g = Rules.applyEvents([...base, answer(3, 'x3', 'accept_theirs')], [prompt('x3', 'missing_goal', { kind: 'none' }, 'away', 2)]);
assert.deepStrictEqual(g.state.score, { home: 1, away: 1 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.id, x.team]), [[g.state.goals[0].id, 'home'], ['gc3', 'away']]);
g = Rules.applyEvents([...base, answer(3, 'x4', 'keep_mine')], [prompt('x4', 'goal_team', { kind: 'goal', seq: 2 }, 'away', 2)]);
assert.deepStrictEqual(g.state.goals.map((x) => x.team), ['home']);
// A goal a review overturned is off the score: a prompt about it finds nothing, and accepting it changes nothing.
const review = (seq, ref, targetRef, team) => ({ seq, type: 'review_opened', ref, targetKind: targetRef ? 'goal' : 'none', targetRef, team, tappedAt: seq * 1000 });
const result = (seq, ref, value, team) => ({ seq, type: 'review_result', ref, result: value, team, tappedAt: seq * 1000 });
const overturned = [...base, review(3, 'r3', 'g2', 'away'), result(4, 'r3', 'overturned')];
g = Rules.applyEvents([...overturned, answer(5, 'x5', 'accept_theirs')], [prompt('x5', 'goal_team', { kind: 'goal', seq: 2 }, 'away', 4)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 0 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.team, x.overturned]), [['home', true]]);
assert.deepStrictEqual([g.prompts[0].subject, g.prompts[0].changed], ['gone', false]);
g = Rules.applyEvents([...overturned, goal(5, 'home'), answer(6, 'x6', 'accept_theirs')], [prompt('x6', 'extra_goal', { kind: 'goal', seq: 2 }, undefined, 5)]);
assert.deepStrictEqual(g.state.score, { home: 1, away: 0 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.seq, x.overturned]), [[2, true], [5, false]]);
g = Rules.applyEvents(overturned, [prompt('x7', 'extra_goal', { kind: 'goal', seq: 2 }, undefined, 4)]);
assert.deepStrictEqual([g.prompts[0].subject, g.prompts[0].matches, g.prompts[0].actionable], ['gone', true, false]);

// Every kind of goal record can be named by its seq: a goal awarded on review, a penalty-shot goal, a correction's goal.
const awarded = [base[0], review(2, 'r2', null), result(3, 'r2', 'goal_awarded', 'home')];
g = Rules.applyEvents([...awarded, answer(4, 'x8', 'accept_theirs')], [prompt('x8', 'extra_goal', { kind: 'goal', seq: 3 }, undefined, 3)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 0 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.id, x.overturned]), [['g3', true]]);
assert.strictEqual(g.prompts[0].changed, true);
const shot = [base[0], { seq: 2, type: 'penalty_shot_awarded', team: 'home', ref: 's2', tappedAt: 2000 },
  { seq: 3, type: 'penalty_shot_result', ref: 's2', scored: true, tappedAt: 3000 }];
g = Rules.applyEvents([...shot, answer(4, 'x9', 'accept_theirs')], [prompt('x9', 'goal_team', { kind: 'goal', seq: 3 }, 'away', 3)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 1 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.id, x.team, x.penaltyShot]), [['g3', 'away', true]]);
g = Rules.applyEvents([...base, answer(3, 'x10', 'accept_theirs'), answer(4, 'x11', 'accept_theirs')],
  [prompt('x10', 'missing_goal', { kind: 'none' }, 'away', 2), prompt('x11', 'extra_goal', { kind: 'goal', seq: 3 }, undefined, 3)]);
assert.deepStrictEqual(g.state.score, { home: 1, away: 0 });
assert.deepStrictEqual(g.state.goals.map((x) => [x.id, x.overturned]), [['g2', false], ['gc3', true]]);

// An accepted extra_goal reopens the penalty that goal washed out, as a review that overturns the goal does.
const penalty = (seq, team) => ({ seq, type: 'penalty_called', team, tappedAt: seq * 1000 });
const outcome = (seq, ref, value) => ({ seq, type: 'penalty_outcome', ref, outcome: value, tappedAt: seq * 1000 });
const washed = [base[0], penalty(2, 'away'), goal(3, 'home'), outcome(4, 'p2', 'no_penalty')];
g = Rules.applyEvents([...washed, answer(5, 'x12', 'accept_theirs')], [prompt('x12', 'extra_goal', { kind: 'goal', seq: 3 }, undefined, 4)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 0 });
assert.deepStrictEqual([g.state.penalties[0].outcome, g.state.penalties[0].washedOutBy], [null, null]);
const byReview = Rules.applyEvents([...washed, review(5, 'r5', 'g3', 'away'), result(6, 'r5', 'overturned')], []);
assert.deepStrictEqual(g.state.penalties, byReview.state.penalties);

// Corrections make and change records as the taps do: the same keys on every record.
const keys = (record) => Object.keys(record).sort();
const tapped = Rules.applyEvents([base[0], penalty(2, 'home'), goal(3, 'away')], []).state;
g = Rules.applyEvents([...base, answer(3, 'x13', 'accept_theirs'), answer(4, 'x14', 'accept_theirs')],
  [prompt('x13', 'missing_penalty', { kind: 'none' }, { team: 'away', outcome: 'minor' }, 2), prompt('x14', 'missing_goal', { kind: 'none' }, 'away', 3)]);
assert.deepStrictEqual(keys(g.state.penalties[0]), keys(tapped.penalties[0]));
assert.deepStrictEqual(g.state.penalties[0], { id: 'pc3', team: 'away', calledSeq: 3, delayed: false, outcome: 'minor', whistled: false, auto: null, washedOutBy: null });
assert.deepStrictEqual(keys(g.state.goals[1]), keys(tapped.goals[0]));
// A goal moved to the other team no longer washes out that team's penalty: the penalty is open again.
g = Rules.applyEvents([...washed, answer(5, 'x17', 'accept_theirs')], [prompt('x17', 'goal_team', { kind: 'goal', seq: 3 }, 'away', 4)]);
assert.deepStrictEqual(g.state.score, { home: 0, away: 1 });
assert.deepStrictEqual([g.state.penalties[0].outcome, g.state.penalties[0].washedOutBy], [null, null]);
// A penalty_outcome correction to no_penalty remembers the goal that washed it out (so removing that goal reopens it),
// and one away from no_penalty forgets it.
const open = [base[0], penalty(2, 'away'), goal(3, 'home')];
g = Rules.applyEvents([...open, answer(4, 'x15', 'accept_theirs')], [prompt('x15', 'penalty_outcome', { kind: 'penalty', ref: 'p2' }, 'no_penalty', 3)]);
assert.deepStrictEqual([g.state.penalties[0].outcome, g.state.penalties[0].washedOutBy], ['no_penalty', 'g3']);
g = Rules.applyEvents([...washed, answer(5, 'x16', 'accept_theirs')], [prompt('x16', 'penalty_outcome', { kind: 'penalty', ref: 'p2' }, 'minor', 4)]);
assert.deepStrictEqual([g.state.penalties[0].outcome, g.state.penalties[0].washedOutBy], ['minor', null]);
// A correction's danger shows in the state but is not flagged as set by the answer (the server sends Ubiq a change only).
g = Rules.applyEvents([...base, { seq: 3, type: 'safe', tappedAt: 3000 }, answer(4, 'x17', 'accept_theirs')], [prompt('x17', 'missing_goal', { kind: 'none' }, 'away', 3)]);
assert.deepStrictEqual([g.state.safety, g.safetySet], ['danger', false]);
g = Rules.applyEvents([...base, { seq: 3, type: 'safe', tappedAt: 3000 }, answer(4, 'x18', 'accept_theirs')], [prompt('x18', 'missing_penalty', { kind: 'none' }, 'away', 3)]);
assert.deepStrictEqual([g.state.safety, g.safetySet], ['danger', false]);
// A penalty the caller rescinded (a review overturned it) that the sender still has: a penalty_outcome prompt about it
// can be accepted (the price selection service's A4), and accepting reinstates it with the sender's length.
const reviewPenalty = (seq, ref, targetRef) => ({ seq, type: 'review_opened', ref, targetKind: 'penalty', targetRef, tappedAt: seq * 1000 });
const rescinded = [base[0], penalty(2, 'away'), reviewPenalty(3, 'r3', 'p2'), result(4, 'r3', 'overturned')];
g = Rules.applyEvents(rescinded, [prompt('x19', 'penalty_outcome', { kind: 'penalty', seq: 2, ref: 'p2' }, 'minor', 4)]);
assert.strictEqual(g.state.penalties[0].outcome, 'rescinded');
assert.deepStrictEqual([g.prompts[0].subject, g.prompts[0].current, g.prompts[0].matches, g.prompts[0].actionable],
  ['present', 'rescinded', false, true]);
g = Rules.applyEvents([...rescinded, answer(5, 'x19', 'accept_theirs')], [prompt('x19', 'penalty_outcome', { kind: 'penalty', seq: 2, ref: 'p2' }, 'minor', 4)]);
assert.deepStrictEqual([g.state.penalties[0].outcome, g.prompts[0].changed], ['minor', true]);
g = Rules.applyEvents([...rescinded, answer(5, 'x19', 'keep_mine')], [prompt('x19', 'penalty_outcome', { kind: 'penalty', seq: 2, ref: 'p2' }, 'minor', 4)]);
assert.strictEqual(g.state.penalties[0].outcome, 'rescinded');
// Other penalty prompts still count a rescinded penalty as gone.
g = Rules.applyEvents(rescinded, [prompt('x20', 'penalty_team', { kind: 'penalty', seq: 2, ref: 'p2' }, 'home', 4),
  prompt('x21', 'extra_penalty', { kind: 'penalty', seq: 2, ref: 'p2' }, undefined, 4)]);
assert.deepStrictEqual(g.prompts.map((p) => [p.subject, p.matches]), [['gone', false], ['gone', true]]);
console.log('rules.js corrections: ok');
