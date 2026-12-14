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
console.log('rules.js corrections: ok');
