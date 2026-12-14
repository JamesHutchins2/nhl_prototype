# State map: the caller application and the NHL model

12 Dec 2026. Reference for the game-state redesign. It maps every state of the updated caller application
(requirements FR1.1 to FR7.5) and of the NHL live model with its next-play prices, enumerates how the two can
combine, and lists the edge cases that fall out.

**Why the two are mapped together.** The caller is ahead of the data feed. When the caller records an event, the
enrichment unit picks the model's matching next-play price, and that price leaves the trading node until the
feed-built model state catches up.

**Assumed model change.** The model's own state is never "goalie pulled". A pull exists only as a next-play row
(`pull_home`, `pull_away`). This is not in the code yet: `state.py:420-427` still sets the flags from the feed.

**How to read the evidence marks.**

| Mark | Meaning |
|---|---|
| [code] | Read in the code on 12 Dec 2026 (QLT working tree, uncommitted changes included) |
| [rule] | NHL Official Rules 2026-27, via `docs/hockey-rules-kb.md` |
| [design] | Follows from the requirements; the caller design is not built |
| [inference] | My reasoning; not stated in code, rulebook or requirements |
| [script] | Counted by `scripts/state_map/enumerate_states.py` |

**Open questions referred to below** (from the requirements):

| # | Question |
|---|---|
| OQ1 | Level 2 with no trader watching: stay on or time out? |
| OQ2 | Does SAFE still send safe to Ubiq while level 2 is uncleared? |
| OQ3 | Does one "understood" clear all of level 2, or one per cause? |
| OQ4 | Can the caller start a correction, or only answer a prompt? |
| OQ5 | Length of the grace window before a difference is a conflict |
| OQ6 | Transport between the caller server and the enrichment unit |

---

## 1. Caller state map (updated design)

All of this section is [design] unless marked. Current behaviour is from `web/static/rules.js` [code].

### 1.1 Dimensions

| # | Dimension | Values | Moved by | Today |
|---|---|---|---|---|
| C1 | `period` | P1, P2, P3, OT, SHOOTOUT | `period_changed` | Same |
| C2 | `safety` (level 1) | null, danger, safe | `danger`, `safe`; in regulation also `goal` and a penalty opening | Same |
| C3 | `dangerLevel2` | off, on with a list of causes each awaiting "understood" | On: goal, penalty opened, review opened, penalty shot, challenge (FR6.2). Off: trader `understood` (FR6.3) | New |
| C4 | `score.home`, `score.away` | 0 and up | `goal` +1; review result "overturned" -1; penalty-shot goal +1; targetless review "goal" +1; correction | +1 only |
| C5 | `penalties[]` | List of records, see 1.2 | Open, set length, no penalty, rescind, change length | One boolean per team |
| C6 | `review` | none; open with target goal, penalty or none; closed with a result, see 1.3 | `review_on` (attaches to newest goal or penalty), result event | One boolean |
| C7 | `penaltyShot` | none, awarded(team), in progress(team), then goal or no goal | Menu events (FR3.1) | New |
| C8 | `challenge` | none, open(team), result failed or upheld; `failedChallenges.home/away` 0, 1, 2+ | Menu events (FR3.3). Failed: adds a penalty record of 2 (first) or 4 (later) minutes | New |
| C9 | `puckLive` | false, true | `puck_live`, `puck_dead` | Same |
| C10 | `goaliePulled.home/away` | false, true | `goalie_pulled`, `goalie_back` | Same |
| C11 | `possession` (OT) | null, home, away | `possession` | Same |
| C12 | `shootout` | shooter null/home/away; shotInProgress; goals per team | Shootout events | Same |
| C13 | `prompts[]` | Open confirm prompts and conflicts: id, kind (goal team, penalty team, penalty length), the two values, status open / answered "mine" / answered "theirs" / withdrawn | Inbound from the enrichment unit (FR4.2); caller answer (FR4.3) | New |
| C14 | `leftTeamInFirstPeriod` | null, home, away | `sides_confirmed` | Same |
| C15 | Connection (not game state) | LIVE, SENDING n, OFFLINE, OFFLINE n QUEUED; enrichment link up / down (NFR7.1) | Transport | First four exist |

### 1.2 Penalty record (C5)

| Field | Values |
|---|---|
| `id` | Unique in the game |
| `team` | home, away (the penalised team) |
| `openedAt` | Wall-clock tap time. There is no game clock (FR2.3) |
| `status` | `open` (length unknown), `assigned`, `no_penalty` (washed out by a goal), `rescinded` (review) |
| `minutes` | null while open; 2, 4, 5; 10 for a misconduct |
| `affectsStrength` | true; false for misconduct, game misconduct, match logged as non-strength, offsetting fighting majors (FR3.2) |
| `source` | called, failed challenge (FR3.3), correction |
| `delayed` (built 14 Dec) | The arm: true from the call until ARM DOWN, or PUCK DEAD once it has a length, or its length set after a PUCK DEAD |

Transitions:

| From | To | Event | Note |
|---|---|---|---|
| (none) | open | penalty tapped for a team | One tap, no popup (FR1.1). Raises level 2 |
| open | assigned 2 / 4 / 5 | length picked | FR1.2 |
| open | no_penalty | "no penalty" picked | Never automatic on a goal (FR1.4) |
| assigned n | assigned m | length changed | FR1.3: 2 to 4 (blood), 5 to 2 (major reduced) |
| assigned | rescinded | review result | FR5.2 |
| no_penalty | assigned | length changed | Needed when an overturned goal restores a washed-out minor [rule 38.7, inference in KB]. FR1.3 does not say a closed record can be reopened: **gap** |
| (none) | assigned 2 or 4 | challenge failed | Automatic |

**What the record cannot say.** With no clock, a record never ends. The caller state cannot tell a minor still
running from one that expired ten minutes ago, cannot tell which of two penalties is ahead, and cannot say a
power-play goal released a player. Section 4 shows this is the largest source of undecidable comparisons.

### 1.3 Review (C6)

| Target | Possible results | State change on the result (FR5.2) |
|---|---|---|
| Goal | stands; overturned | Overturned: score -1, goal marked overturned, any `no_penalty` record that goal washed out may need to become assigned (caller's choice) |
| Penalty | confirmed; reduced (5 to 2); upgraded (2 to 4); rescinded | Record length changed or status rescinded |
| None (no-goal call checked) | no goal confirmed; goal awarded | Goal awarded: score +1 |
| Goal, in OT | stands; overturned | Stands: game over (the caller has no FINAL state, see 4.3). Overturned: OT continues (FR5.4) |

A coach's challenge is a review with a challenging team; a failed one adds the penalty in C8. No challenge is
available in the last minute of P3 or in OT [rule 38], but the caller has no clock to enforce the last minute.

### 1.4 Danger (C2, C3) and the open questions

| Situation | Level 1 `safety` | Level 2 | Ubiq `safe` |
|---|---|---|---|
| Start of game | null | off | not sent |
| DANGER tapped | danger | unchanged | false |
| SAFE tapped, level 2 off | safe | off | true |
| Goal in regulation | danger (as today) | on, cause goal | false |
| Penalty opened in regulation | danger (as today) | on, cause penalty | false |
| Review opened / penalty shot / challenge | unchanged today | on | unchanged |
| SAFE tapped while level 2 on | safe | on | **OQ2 branch A:** true (FR6.1 as written). **Branch B:** held false until level 2 clears |
| Trader `understood` | unchanged | **OQ3 branch A:** off entirely. **Branch B:** that cause removed; off when none left | unchanged |
| No trader connected, level 2 on | unchanged | **OQ1 branch A:** on indefinitely. **Branch B:** off after a timeout | unchanged |
| Goal or penalty in OT | unchanged (OT has no DANGER / SAFE today) | on | not sent |

Note for OQ2: in overtime level 1 is not set by anything, so level 2 is the only danger signal there.

### 1.5 Which dimensions constrain each other

| Constraint | Kind |
|---|---|
| Shootout: no penalties, puck, pull, penalty shot, possession | App design [code for the existing ones] |
| Review open implies puck dead | [rule 37, 38] Not enforced by the app |
| Penalty shot in progress implies puck dead | [rule 24.2] Not enforced |
| Open penalties on both teams with the puck live cannot last | [rule 15.1] The app can be tapped into it |
| Review target must exist | FR5.1 |
| Level 2 on implies at least one cause since the last `understood` | FR6.2, FR6.3 |
| A prompt refers to an event that still stands | Undo, or a review overturning it, can orphan a prompt: **gap** |
| Possession only in OT; DANGER / SAFE only in regulation | [code] |
| Everything else | Independent: score, each penalty record, goalie flags, puck, level 1 and level 2 move separately |

---

## 2. Model state map

### 2.1 Fields [code: `qlt_nhl/model_state.py:33-48`]

| Field | Values | Note |
|---|---|---|
| `status` | LIVE, INT, FINAL | INT only while the current event is `endperiod`. FINAL is one-way |
| `period`, `period_type` | 1-3 REG; 4+ OT; 5 SO in the regular season | |
| `elapsed` | Game seconds | Moves only when an event with a later clock arrives |
| `home_score`, `away_score` | 0 and up | From the game header. Held level at the lower score in OT and SO until FINAL (`state.py:415-416`) |
| `pp_team` | null, home, away | The team with the advantage |
| `pp_kind` | minor, double, major | The kind of the penalty a power-play goal would end; major when only majors |
| `pp_seconds` | 0-300+ | Until the advantage ends if nothing else happens |
| `pp_two_man_seconds` | 0 to `pp_seconds` | Part of it at 5-on-3 |
| `home_goalie_pulled`, `away_goalie_pulled` | **Always false under the assumed change** | Today: from `on_ice`, suppressed for the non-offending team while a delayed call waits |
| `playoff`, `special_teams` | Fixed per game | |

### 2.2 The power play as a state space

| Class | `pp_team` | `pp_kind` | `pp_two_man_seconds` | Meaning |
|---|---|---|---|---|
| Even | null | - | 0 | 5-on-5. Also 4-on-4 from coincidental minors, and unequal sets while skater counts are level: the wire cannot show these |
| One-man minor | T | minor | 0 | Ends on a power-play goal. Also a double in its second half |
| One-man double | T | double | 0 | More than 2:00 left; a goal leaves 2:00 |
| One-man major | T | major | 0 | Runs in full |
| Two-man | T | kind of the earliest-ending non-major | > 0 | 5-on-3 for that long, then 5-on-4 |
| Queued third penalty | T | as above | > 0, `pp_seconds` extended | The box holds at most two serving and a queue; only the projection is on the wire |

Each non-even class exists for T = home and T = away: nine classes.

### 2.3 Transitions from feed events [code: `penalty_box.py` rules 1-9, `state.py:400-429`]

| Feed event | Effect |
|---|---|
| Any event with a later clock | `elapsed` advances; penalties expire by game time |
| Header score rises | Score taken at once |
| Header score falls | Taken only when the next message repeats it |
| `goal` by the team with the advantage | Minor ends; double over 2:00 drops to 2:00; 5-on-3 drops to 5-on-4; major unchanged |
| `emptynetgoal` | Not read by the box: never ends a power play |
| `penalty` 2 / 4 / 5 | Box adds it. Equal penalties at one second cancel. One player's penalties chain |
| `penalty` misconduct, game misconduct, penalty shot | No strength effect |
| `penalty_delayed` against X (rule 9) | X carries a 2:00 minor that restarts each priced second, until the wait ends |
| `endperiod` | INT |
| First event of a later period | LIVE in that period |
| Game status complete / closed, score not level | FINAL, power play cleared |
| Event deleted or revised | Everything is replayed as if the final version had always been there |

### 2.4 Lateness and feed errors as transitions

| Behaviour | Path through the state | Size (studies in QLT `docs/`) |
|---|---|---|
| Normal lag | Truth changes; model state follows later | Goals median 29 s; penalties about 30 s, p90 79-112 s |
| Placeholder minor | Even to T minor (placeholder "2 minutes for Misconduct") to the true kind, or to even if it was a misconduct | 185 of 2,299 penalties; retyped a median 21 s later, worst 52 min |
| Delayed call, then its penalty | Even to T minor held at 2:00 to the real penalty from its own second | Call leads the penalty on 77%, by a median 19 s |
| Delayed call on the wrong team | Wrong team's power play, then corrected or answered by the real penalty | 2.9% of calls in one study (34 of 1,180), 5.9% in another (50 of 842); wrong for a median 30-47 s |
| Delayed call retracted | T minor, then even on the delete | 3.9% of calls, a median 33 s |
| Delayed call never answered | T minor for 120 game seconds, then even | About 1% |
| Delayed call, goal washes it out | T minor, then goal and even | About 1% |
| Phantom goal | Score +1, later -1 (delete plus a header drop repeated once) | 35 of 2,004 goals; in the score a median of about 2 min; after a lost review a median 143 s |
| Several penalties at one stoppage | One message each: for example even, T minor, even (coincidental pair) | Wrong in 210 of 214 such stoppages, median 10 s |
| End of OT before the goal | OT, "end of OT", then FINAL with the score | 8 of 33 OT wins |
| Review | No state at all | Free text only |

---

## 3. Next-play map

All [code]: `qlt_nhl/versions/engine/next_play.py`, and `pricing_services/nhl/docs/next-play-prices-list.md`.

### 3.1 When rows exist

| Model state | Rows |
|---|---|
| LIVE or INT, periods 1-3, time left | `goal_home`, `goal_away`, `minor_on_home/away`, `double_on_home/away`, `major_on_home/away`: always all eight |
| The same, and P3 with 6:00 or less left, a side down 1 or 2 | Also `pull_<that side>` |
| OT, shootout, final, before the first event, 0:00 of P3 | None. `next_play.status = "not_regulation"` |

Each row is priced as if the event happened at the model's current `elapsed`: the clock does not move.

### 3.2 Next state of each row, by model state class

X is the team with the advantage, Y the other.

| Model state | `goal_X` | `goal_Y` | Penalty on Y (2/4/5) | Penalty on X |
|---|---|---|---|---|
| Even | score +1 (either side) | | Other team's power play, 2:00 / 4:00 / 5:00. Marked "approximate if 4-on-4" | Same rule, by symmetry |
| X minor | Even | Unchanged | 5-on-3 for the shorter, to the longer | Even |
| X double (> 2:00) | X minor 2:00 | Unchanged | 5-on-3 | Even |
| X major | Unchanged | Unchanged | 5-on-3 | Even |
| X two-man | 5-on-4 to the same end, kind minor | Unchanged | Queues: ends at `two_man + d` | 5-on-4 until the earlier of Y's penalties ends |

`pull_T`: only T's pulled flag changes.

### 3.3 Events with no row (checked against the code and the list)

| Event | Row? | What the code offers instead |
|---|---|---|
| Penalty of unknown length (the open record) | No | The feed-side rule 9 prices a waiting delayed call as a minor |
| "No penalty" / wash-out | No | Base price |
| Goal overturned | No | No inverse row. The pre-goal state is not recoverable from the summary in general |
| Penalty rescinded, reduced or upgraded | No | No inverse or "change kind" row |
| Penalty shot awarded / goal / miss | No | A penalty-shot goal is score +1 with **no** power-play change; `goal_X` would wrongly end X's power play |
| Misconduct, game misconduct | No row needed | Base price is right |
| Coincidental penalties | No single row | Two rows chained; the second must be built from the first row's next state |
| Failed-challenge penalty | `minor_on_T` (first) or `double_on_T` (later) fits | Only if the goal it follows is already in the state the row is built from |
| Second penalty on a team already short | Row exists | Correct only if the model already shows the first penalty |
| Penalty on the team with the power play | Row exists | Approximate: always "even", whatever the two lengths |
| Penalty at 4-on-4 | Row exists | Approximate, says so |
| Goal against a pulled goalie (empty net) | `goal_X` from a non-pulled state | The row has no "goalie returns" rule; under the assumed change the model has no pulled state to build it from |
| Goalie back in net | No | |
| Any event in OT or the shootout | No | Model prices OT and SO as a fixed share, `p_ot` |
| Period end, period start | No | |
| Two events before the model catches up | No | Rows are one event deep |

---

## 4. Cross-system mapping

### 4.1 Caller event to row to expected model state

| Caller event | Row selected | Model state the feed should reach | Agreement recognised by |
|---|---|---|---|
| `goal` T, regulation | `goal_T` | Score +1 for T; power play by 3.2 | Model score equals caller score |
| `goal` T, OT | None | FINAL with T ahead | Status FINAL. Score stays level until then |
| Penalty opened on T | None (or `minor_on_T` by a default, see E3) | Usually a waiting call: other team minor 2:00 | `pp_team` = other(T) |
| Length 2 / 4 / 5 on T | `minor_on_T` / `double_on_T` / `major_on_T` | Power play for other(T) of that kind, unless coincidental or T had the advantage | `pp_team` and `pp_kind`; seconds cannot be compared (no caller clock) |
| No penalty on T | None; **withdraw** any row selected for it | No penalty event; the waiting call ends on the goal | Power play absent |
| Length changed n to m | Replace the selected row | Penalty retyped | `pp_kind` |
| Non-strength penalty on T | None | No change. The feed's placeholder may show a minor first | Nothing to compare |
| Penalty rescinded | None; withdraw | Penalty deleted or never posted | Power play absent |
| `review_on` | None | Nothing | Not comparable |
| Review: goal overturned | None; withdraw `goal_T` if still selected | Score back down (after a repeat header) | Score |
| Review: goal stands | None | Nothing | - |
| Penalty shot awarded | None | Possibly a `penalty` event with no strength effect | - |
| Penalty-shot goal | None (**not** `goal_T`) | Score +1, power play unchanged | Score |
| Challenge failed, team T | `minor_on_T` or `double_on_T` | Bench minor to T | `pp_team`, `pp_kind` |
| `goalie_pulled` T | `pull_T` if offered | Nothing: the model state never shows a pull | Cannot be recognised from model state |
| `goalie_back` T | None; withdraw `pull_T` | Nothing | - |
| `period_changed` | None | Period in the next event | `period`; INT is not a caller state |
| `puck_live` / `puck_dead` | None | Nothing | - |
| `danger`, `safe`, `possession`, shootout events | None | Nothing (shootout: `v1-shootout` branch only) | - |
| `undo` | Withdraw whatever the undone event selected | Nothing | - |

### 4.2 Caller states with no model counterpart

| Caller state | Consequence |
|---|---|
| Review open, review result | Model cannot confirm or contradict it |
| Penalty shot (all stages) | Same |
| Goalie pulled (assumed change) | Only a row, and only in the last 6:00 of P3 when down 1 or 2 |
| Open penalty (length unknown) | Nearest thing is the feed's waiting call, which is not on the wire as such |
| `no_penalty`, `rescinded` records | Absence only |
| Non-strength penalties | Absence only |
| Level 1, level 2, prompts, puck, possession, sides | Caller-only |
| Shootout attempts | Not in `main` |
| Failed-challenge count | Not in the model |

### 4.3 Model states the caller cannot express

| Model state | Consequence |
|---|---|
| FINAL | The caller has no "game over". A regulation or OT win leaves the caller in P3 or OT |
| INT | Caller has puck dead plus a period, not an intermission |
| `elapsed`, `pp_seconds`, `pp_two_man_seconds` | No clock: the caller cannot say a penalty has ended, or how long is left |
| Even strength after a power-play goal or an expiry | The caller's record still reads "assigned 2" |
| Which penalty a goal ended; queued third penalty | Not expressible |
| 4-on-4 | Neither side expresses it on the wire; the caller has both records |
| Score held level in OT | The caller's OT goal shows as "caller ahead" until FINAL |

---

## 5. Permutations

[script] `python3 scripts/state_map/enumerate_states.py --full` (Python 3, standard library, about 6 s). Output is
in `scripts/state_map/`: `permutations_summary.md`, `permutation_signatures.csv`, `dimension_pairs.csv`,
`chains.csv`, and `permutations_full.csv.gz` (every surviving pair; written with `--full`, then gzipped). The CSVs
are gitignored: run the script to get them.

**Updated 14 Dec 2026** for penalty records with an arm (`delayed`), as built in the caller that day (commit
a599433): a record's arm is up from `penalty_called` until ARM DOWN, or until PUCK DEAD once it has a length, or
until its length is set after a PUCK DEAD; the length is optional and can come before or after. The 12 Dec run
had one "open" class and ignored the feed's waiting delayed call; both changes move the numbers (compared below).

### 5.1 Classes enumerated

| System | Dimension | Classes |
|---|---|---|
| Caller | Period | REG, OT, SO |
| Caller | Puck | live, dead |
| Caller | Penalty records on home; on away | none; **up** (arm up, length unknown); **up 2 / up 4 / up 5** (arm up, length set); open (arm down, length unknown); 2, 4, 5 (arm down); non-strength; two (two strength records, arms down); **two up** (two arms up, lengths unknown); **short + up** (one being served, a new arm up) |
| Caller | Review | none, goal, penalty, no target |
| Caller | Penalty shot | none, active |
| Caller | Goalie pulled | none, home, away |
| Model | Phase | REG live, REG last 6:00 of P3, REG intermission, OT, SO, FINAL |
| Model | Power play | The nine classes of 2.2 |
| Model | Score against the caller's | equal; caller ahead (home or away goal); model ahead (home or away goal) |

Level 1, level 2, prompts, possession and connection are left out of the product: they are caller-only and
independent, so each would only multiply every count by a constant. They are handled in sections 6 and 7.

### 5.2 Counts

| | Raw product | Pruned | Left | 12 Dec |
|---|---|---|---|---|
| Caller classes | 24,336 | 20,542 | 3,794 | 1,754 |
| Model classes | 270 | 80 | 190 | 190 |
| Pairs | 6,570,720 | 5,849,860 | 720,860 | 333,260 |

| Pruning rule | Classes removed |
|---|---|
| No time penalties in a shootout [rule 84.4] | 8,064 |
| Reviews happen at a stoppage [rule 37, 38] | 6,084 |
| A review and a penalty shot do not overlap [inference] | 3,042 |
| **An arm with a length up at a stoppage** [rule 15.1]: PUCK DEAD takes it down. **App can still reach these**: a penalty tapped with the puck already showing dead | 2,070 |
| A penalty shot is taken with the clock stopped [rule 24.2] | 1,014 |
| **Arms up on both teams with the puck live** [rule 15.1]: the second infraction, by the team in control, stops play. **App can still reach these** (was "open on both teams": 6) | 216 |
| The shootout board has no puck, pull or penalty-shot state [design] | 44 |
| A penalty review needs a penalty record [FR5.1] | 6 |
| A shootout review can only concern an attempt | 2 |
| Model: no power play in a shootout or at final [code] | 80 |

The app can be tapped into 2,286 caller classes the rules forbid (6 on 12 Dec). Nearly all are the second
pruning rule: the arm only comes down by itself on PUCK DEAD, so a caller who taps a penalty while the puck shows
dead and never taps the puck keeps an arm with a length up through the stoppage until ARM DOWN.

### 5.3 Classification of the 720,860 surviving pairs

A pair takes its most serious verdict: conflict, then unmappable, then transient. A new flag, **hazard**, marks a
pair where a row for one of the caller's penalties, applied on top of the model state, would count it twice
(6.1, 6.3); it does not change the class.

| Class | Meaning | Pairs | Share | 12 Dec |
|---|---|---|---|---|
| Conflict | The two disagree in a way lag does not explain | 401,204 | 55.7% | 61.0% |
| Unmappable | A caller state with no row or no model counterpart | 315,502 | 43.8% | 38.0% |
| Transient | Explained by feed lag; expected to resolve | 4,021 | 0.6% | 1.0% |
| Consistent | Agree on every dimension | 133 | 0.02% | 0.03% |

There are 3,081 distinct combinations of verdicts. The shares are of the state space, not of game time. Fully
mappable pairs are still rare: 133, from 61 caller classes. No class with an arm up and the length unknown (up,
two up, short + up) is ever consistent: there is no row for a length the caller does not know. **84 of the 133
consistent pairs and 1,596 of the 4,021 transient pairs carry the hazard flag**: the states agree, so a row still
selected for the caller's penalty would price it a second time. Agreement alone is not a safe time to keep a row.

### 5.4 Notable verdicts (pairs carrying each; a pair can carry several)

| Verdict | Pairs |
|---|---|
| Goalie pulled outside the last 6:00 of P3: no row, never in model state | 342,200 |
| Review open: no model state, no row | 341,050 |
| Penalties on both teams: needs two chained rows; 4-on-4 not on the wire | 328,050 |
| Feed has a goal the caller does not | 242,668 |
| Goal not yet on the feed | 204,876 |
| A penalty with no rows outside regulation | 200,970 |
| Penalty shot: no model state, no row | 114,000 |
| Model gives the power play to the penalised team | 97,920 |
| Caller's OT goal against a model score held level | 75,880 |
| Open penalty (arm up or down): no row for an unknown length | 38,880 |
| Extra attacker on a delayed call: must not select the pull row (now keyed on any arm up) | 31,920 |
| **Hazard: model already shows the penalty; a row still applied double counts** | 25,920 |
| **Two delayed calls on one team, lengths unknown: no row** | 19,440 |
| **Second penalty on a team already short, length unknown: no row** | 19,440 |
| Model has a power play the caller has no penalty for | 19,200 |
| Penalty not on the feed yet, **or expired: the caller has no clock to tell** | 17,280 |
| **Delayed call not yet on the feed** | 15,120 |
| Second penalty needs a row from a state the model has not reached | 10,800 |
| **The feed's waiting call prices one minor for two delayed calls** | 8,640 |
| **Hazard: model already shows the delayed call; the length's row on top double counts (6.3)** | 4,320 |
| Model has a shorter penalty than the caller assigned (split out of "longer" on 14 Dec) | 3,360 |
| Feed placeholder misconduct priced as a minor against a caller non-strength penalty | 2,880 |
| **Model prices the waiting delayed call as a 2:00 minor until the real penalty posts (rule 9)** | 960 |

### 5.5 Chains: counts [script]

Every valid chain of 2 to 5 caller events (goal, penalty called, length 2/4/5, no penalty, goal overturned, pull,
goalie back) is replayed from four start states: even; home power play, minor 1:20; home power play, double
3:20; P3 with 5:00 left and home down one. Length 5 is run from the even start only. The last event selects a
row from the model state as it stands `lag` caller events behind, and the row's next state is compared with the
true state.

**New on 14 Dec: the feed's waiting delayed call** (rule 9). Both the model state and the true state show a 2:00
minor against a team from its penalty call until its first length or wash-out, or until a goal by the other team
ends the wait; one per team however many calls. ARM DOWN and PUCK DEAD are not chain events: they move neither
the model nor any row; they matter only as evidence for a selector (below).

| Model lag (caller events behind) | Row correct | Row exists but wrong | No row | 12 Dec: correct / wrong |
|---|---|---|---|---|
| 0 | 4,520 | 4,504 | 6,521 | 8,714 / 310 |
| 1 | 2,775 | 6,265 | 6,505 | 4,369 / 4,671 |
| 2 | 1,705 | 7,293 | 6,434 | 2,617 / 6,381 |
| 3 | 1,141 | 7,455 | 6,075 | 1,695 / 6,901 |

- **Lag 0 is no longer clean.** Of the 4,504 wrong rows, 3,336 are a length selected on top of the model's own
  waiting call for that penalty: the double count of 6.3, now counted (2:00 gives 5-on-3; 4:00 and 5:00 stack
  likewise). 758 are goals against a waiting call (a waiting call on both teams reads even and hides which wait
  the goal ends; a waiting call against the team on the power play hides that power play until the goal ends
  the wait). 328 have a pull earlier (as on 12 Dec). 82 are lengths with two calls pending on one team.
- **A selector that knows** whether the model already holds the waiting call of the penalty a length resolves
  (a perfect handover test) sends the base price for a 2:00 length and has no row for 4:00 or 5:00 (it needs a
  "replace" row the model does not publish). Then at lag 0: 5,600 correct, 1,108 wrong, 8,837 no row. Every wrong
  length row becomes right (2:00) or honestly missing (4:00, 5:00); it never makes a right row wrong. The gain
  fades with lag (lag 1: 2,905 correct, 4,235 wrong), because what then goes wrong is the score and strength
  the model has not seen yet.
- **No row.** About 42% of chains end in an event with no row: a penalty called (16,530 chain-lag cases),
  "no penalty" (6,156), a goal overturned (2,366), goalie back (334), a pull that is not offered (149).
- **Limits.** The chains have no puck, so they include some sequences the pairs prune: arms up on both teams in
  play, and a goal by the team with its own delayed call pending (an own goal is the only legal way). About 360
  of the 758 goal cases are of that kind.

---

## 6. State chains

Notation: caller state on the left, model state (feed-built) on the right; "row" is what the enrichment unit
would select. H and A are the teams. Rules are from the knowledge base unless marked.

### 6.1 What a chained selection needs

Rows are one event deep and built from the model's current state. If the caller records event e2 before the
model has absorbed e1, the right price is the row for e2 built from the next state of the row for e1. That
price is not in the payload. One of these is needed [inference]:

| Option | What it takes |
|---|---|
| Rows of rows | The model publishes a second level (up to 10 x 10 states), or prices on request |
| Price on request | The enrichment unit sends a composed state to the model's `POST /price` (exists, `lib/qlt/api.py`) and waits |
| Hold | Send no price (or the last one, flagged) until the model catches up by one event |
| Compose and approximate | Pick the row for the newer event from the stale state and accept the error |

It also needs a **handover test**: for each selected row, how to tell that the feed-built state now contains
that event, so the row stops being applied. Without it the event is counted twice (chain 6.3).

### 6.2 Goal during an open delayed penalty

Start: regulation, 0-0, even. Arm up against A (caller opens a penalty on A), then H scores.

| Variant | Rule result | Caller ends with | Row path | Model path |
|---|---|---|---|---|
| a. Minor, A not short | Washed out | Record `no_penalty`, 1-0 | `goal_home` from the stale state | Waiting call: H minor 2:00 held; goal ends the wait; 1-0 even |
| b. Double | 2:00 served | Record assigned... **2 or 4?** | `goal_home`, then `minor_on_away` from a state without the goal | 1-0, H minor. Feed posts a double-minor; box runs 4:00 less the goal |
| c. Major | Served in full | Assigned 5 | `goal_home`, then `major_on_away` | 1-0, H major 5:00 |
| d. A already short by a minor | Signalled minor assessed in full; the running minor ends | Old record still "assigned 2", new record assigned 2 | `goal_home` from "H minor" gives even; then `minor_on_away` gives H minor 2:00: right if chained | 1-0, H minor 2:00 |
| e. A short only by a major | Washed out; major runs on | `no_penalty` | `goal_home` from "H major": unchanged. Right | 1-0, H major |
| f. Own goal by H into its empty net | Goal to A; penalty still assessed | 0-1, assigned 2 | `goal_away` then `minor_on_away` | 0-1, H minor |

Problems: in (a) the model, through rule 9, already shows H on a 2:00 power play while the call waits, so
`goal_home` built from that state reads "power-play goal, minor ends": right by luck. In (b) the caller has no
length that means "double-minor cut to two"; picking 4 selects `double_on_away` (4:00), picking 2 disagrees with
the feed's "double minor". In (d) the caller's first record never ends. In every variant the caller must
remember FR1.4: nothing closes on its own.

### 6.3 The delayed call is already in the model (double count)

Counted since 14 Dec: 3,336 of the 4,504 wrong rows at lag 0 in 5.5, and the `hazard` flag in 5.3. The caller
now knows whether a penalty's arm is up, which says the feed may be showing its waiting call; it does not say
whether the feed has the call yet (the handover test is still needed).

1. Arm up against A. Caller opens a penalty on A. No row.
2. 10 s later the feed posts `penalty_delayed` against A. Model: H minor 2:00 (rule 9).
3. Whistle. Caller picks 2. Row `minor_on_away` is selected, built from the model's current state.
4. That state already has H on a minor, so `minor_on_away` is "penalty on the team short by one": **5-on-3**.

The price sent is for a two-man advantage that does not exist. The same happens with a goal: the caller's
`goal_home` selected after the feed has already raised the score prices 2-0. This is the handover test of 6.1.
The model cannot help as built: the wire does not say whether its power play comes from a waiting call.

### 6.4 Several open penalties, resolved in different orders

Start even. Open on A (record 1), open on A again (record 2), then a whistle.

| Order of taps | Rows | True state | Issue |
|---|---|---|---|
| r1 = 2, r2 = 2 | `minor_on_away`; `minor_on_away` | H 5-on-3 for 2:00 | Second row is right only if built from the first row's next state |
| r1 = 2, r2 = 5 | `minor_on_away`; `major_on_away` | 5-on-3 for 2:00, then 5-on-4 to 5:00 | Same. Order of taps does not matter to the truth but does to which stale row is picked |
| r2 = no penalty, r1 = 2 (goal washed one) | `minor_on_away` | H minor | Captain chooses which is washed [rule 15.2]; the caller's choice of record is arbitrary but harmless |
| Open on A and open on H, both 2 | `minor_on_away`; `minor_on_home` | 4-on-4, even to the model | Second row from the first's next state gives even: right. From the stale state gives A power play: wrong |
| Open on A and H, 2 and 5 | `minor_on_away`; `major_on_home` | 4-on-4 for 2:00, then A 5-on-4 for 3:00 | No row or chain of rows produces this: "penalty on X" always returns even |
| Same player 2 + 2 | One record of 4, or two of 2 | One man short for 4:00 | Two records of 2 select a 5-on-3 |

### 6.5 Length changed after assignment

| Chain | Row path | Issue |
|---|---|---|
| Open on A; 2; blood found, change to 4 | `minor_on_away`, then replace with `double_on_away` | If the feed already shows the placeholder minor, `double_on_away` from that state is a 5-on-3. A "replace" needs the state from before the first row |
| Open on A; 5; review reduces to 2 | `major_on_away`, replace with `minor_on_away` | Same. Review open in between: no row; what is sent while it is open is undefined |
| Assigned 2; rescinded | Withdraw | If the model has absorbed the penalty, there is no row that removes it: base price is wrong until the feed deletes it |
| Assigned 2; a power-play goal; change to 4 afterwards | - | The caller cannot say the goal ended the first minor; the model and the caller differ on what "4" now means |

### 6.6 Goal, review, overturned

Start: arm up against A; H scores; caller picks "no penalty"; review opens on the goal; overturned (offside).

| Step | Caller | Row | Model |
|---|---|---|---|
| Goal | 1-0, level 2 on | `goal_home` | Lagging |
| No penalty | Record `no_penalty` | Withdraw nothing | Waiting call ended by the goal |
| Review on | Target: the goal | None | Nothing |
| Overturned | 0-0. Record is still `no_penalty` | None. Must withdraw `goal_home` | 1-0 for a median 143 s more |
| Rule 38.7 | A's minor is now assessed, from the time of the offside | Caller must turn `no_penalty` back into assigned 2 (not allowed by FR1.3 as written) | Feed posts the penalty eventually |

After the overturn the model is ahead of the caller by a goal that no longer exists: the comparison must not
raise "accept theirs", and base prices from the model are wrong for two minutes with no row to correct them.
If the challenge fails instead: goal stands, bench minor to A (`minor_on_away`, or `double_on_away` for a later
failure), built from a state that must contain the goal.

### 6.7 Failed challenge creating a penalty

1. Home power play (A15 minor). H scores. Caller: goal. Row `goal_home`: even.
2. A challenges. Caller: challenge by A, review open on the goal. Level 2 on.
3. Call stands. Caller: failed; the app adds a 2-minute record on A; `failedChallenges.away` = 1.
4. Row `minor_on_away` is needed from the post-goal state (even): H minor 2:00. From the stale pre-goal state it
   is a 5-on-3.

Second failure in the game: the record is 4 minutes and the row is `double_on_away`. If the first failure was
entered wrongly, or undone, the count and so the length are wrong. A failed puck-over-glass challenge adds its
minor to the existing one: a true 5-on-3.

### 6.8 Penalty shot

| Step | Caller | Row | Issue |
|---|---|---|---|
| Home power play running | Record on A assigned 2 | - | |
| Penalty shot to H | `penaltyShot` awarded; level 2 on | None | Feed may post a `penalty` with no strength effect; with rule 9, a waiting call against A is ended by it |
| Shot scores | Score +1 | None must be used | `goal_home` would end H's power play; the rule keeps it (16.2). The right state is "score +1, power play unchanged", which no row gives |
| Shot misses | Nothing | None | |

### 6.9 Period boundary, overtime, shootout

| Chain | Issue |
|---|---|
| Arm up against A at 19:57 of P1; horn; caller changes to P2; picks 2 | Model is at INT. Rows exist at INT and price "now" = end of P1, which is right for a penalty starting at 0:00 of P2 |
| Penalty assigned late in P3, tied; caller changes to OT | Rows stop. The carried penalty makes OT 4-on-3; the model prices OT as a fixed share whatever the strength |
| Goal in OT | No row. The caller's score is one ahead of a model held level. Agreement is FINAL. The price needed is 0 or 1, which no row carries |
| Caller changes to OT but the feed is still in P3 | Rows are still offered (model in regulation) for a caller in OT: a goal tapped now would select `goal_T` at 60:00 of regulation |
| Caller forgets to change period; feed reaches OT | Caller in REG with DANGER / SAFE, model in OT: every row disappears without the caller doing anything |
| Shootout | No rows, no model state on `main`. Caller shootout goals are not in `score` |
| P3 0:00 exactly | `elapsed` = 3600: no rows, though the caller is still in P3 |

### 6.10 Overtime winner under review

1. OT. H scores. Caller: goal, 1 ahead. Level 2 on. No row; price should be "H wins".
2. Situation Room reviews. Caller: review on, target the goal. FR5.4: provisional.
3. (a) Stands: game over. The caller has no FINAL state and no event for it. (b) Overturned: score -1, OT
   resumes with time put back; the model may already be FINAL, and FINAL is one-way (`state.py:219`), so the
   model cannot come back.

### 6.11 Undo after the backend has acted

1. Caller taps `goal_home` by mistake. Row `goal_home` leaves the node. Ubiq gets `safe: false`. Level 2 on.
2. Caller taps undo. Score back. Row withdrawn; base price returns.
3. Level 2 was raised by an event that no longer stands. Does it clear on its own, or still need "understood"?
4. A trader may have sent "understood" for the goal between steps 1 and 2; a confirm prompt may be open for it.

Also: undo is "newest first". With two open penalties and a goal since, undoing the first penalty means undoing
everything after it. And an undo of a length (assigned back to open) must withdraw a penalty row, which, if the
model has absorbed the penalty, cannot be done with rows.

### 6.12 "Understood" arriving before or after the next event

| Order | OQ3 A (clears all) | OQ3 B (per cause) |
|---|---|---|
| Goal; understood; penalty | Level 2 off, then on | Same |
| Goal; penalty; understood (trader meant the goal) | Off: the penalty is cleared without being seen | Goal cleared, penalty still on |
| Goal; understood in flight; penalty lands first at the server | Off: same fault, caused by timing alone | Needs the "understood" to name the cause or carry the seq it had seen |
| Goal; caller offline; understood sent | The clear must be ordered against queued caller events when they arrive | Same |
| Goal; undo; understood | Clears nothing | Names a cause that no longer exists |

The "understood" message needs to say what it has seen (a caller seq), whichever branch is chosen.

### 6.13 Feed errors against a correct caller

| Feed behaviour | Caller (right) | What the comparison sees | Risk |
|---|---|---|---|
| Phantom goal for H | No goal | Model ahead | A prompt asks the caller to accept a goal that did not happen. "Accept theirs" would be wrong |
| Wrong-team delayed call (against H, truth A) | Open on A | Model: A power play; caller expects H's | Prompt "penalty team?" within the grace window; corrected in 30-47 s by the feed itself |
| Placeholder minor, truth misconduct | Non-strength record | Model: power play; caller: none | Conflict raised for up to 52 min in the worst case |
| Placeholder minor, truth major | Assigned 5 | Kind differs | Prompt "length?" unless the grace window exceeds about 21 s |
| Coincidental pair, one message at a time | Two records | Model flips to a power play and back within about 10 s | Spurious conflict |
| Delayed call never answered (no penalty in truth) | Opened then "no penalty", or never opened | Model shows a power play for up to 120 game seconds | Conflict the feed will drop by itself |
| "End of OT" before the goal | OT goal | Model: OT ended, level | Period conflict |
| Goal deleted after a lost challenge... | Overturned | Model ahead for a median 143 s | See 6.6 |

---

## 7. Edge-case register

Severity: **P** wrong price sent; **D** market stuck in danger (or cleared wrongly); **S** sync noise or a wrong
prompt; **C** cosmetic. "Bears on" names the requirement or open question.

### 7.1 Cases that contradict a requirement or show one is missing

| # | Chain | Caller / model at the key step | What goes wrong | Sev | Bears on |
|---|---|---|---|---|---|
| E1 | Feed absorbs the caller's event, row still applied (6.3) | Caller: assigned 2 on A. Model: already H minor | Row from the updated state counts the event twice: 5-on-3, or 2-0 | P | **Missing:** a handover test per selected row. FR7.3 covers conflicts, not this |
| E2 | Two caller events inside the feed lag (5.5, 6.1) | Caller two ahead; model none | 52% of rowed chains price the wrong state at lag 1 | P | **Missing:** a rule for chained selection |
| E3 | Penalty opened, length unknown | Caller: open. Model: even | No row. FR1.1 lets the caller go on with no length, so nothing is selected for as long as it stays open | P, D | **Missing:** default for an open penalty (the model's own rule 9 uses a minor) |
| E4 | Goal after a pull | Caller: pulled. Model: never pulled | Every later row is built from a goalie-in state: 310 of 310 lag-0 errors | P | Assumed model change. **Missing:** how a pull selection persists |
| E5 | Extra attacker on a delayed call | Caller: open on A, H goalie marked pulled | `pull_home` selected for a delayed-call pull | P | **Missing:** suppress the pull while the other team has an open penalty (the model's R3 does this feed-side) |
| E6 | Penalty-shot goal | Caller: score +1 through the menu | `goal_T` would end a running power play; rule 16.2 keeps it | P | FR3.1 says "ends no penalty"; no row does that |
| E7 | Any event in OT or the shootout | Caller: OT goal. Model: level until FINAL | No rows; the price needed is a win | P | **Missing:** behaviour outside regulation |
| E8 | Goal overturned (6.6) | Caller: 0-0. Model: 1-0 for about 2 min | No inverse row; base price wrong; comparison reads "model ahead" and may prompt "accept theirs" | P, S | FR5.2, FR7.4. **Missing:** suppress conflicts the caller has just resolved by review |
| E9 | Overturned goal restores a washed-out minor | Record is `no_penalty` | FR1.3 lets a length change after assignment; it does not let a closed record reopen | P | **Contradicts FR1.2/FR1.3 as written** |
| E10 | Expired penalty | Caller: "assigned 2" for ever. Model: even | Undecidable without a clock: 17,280 pair classes read "not on the feed yet, or expired" | S | **Tension with FR2.3 and FR7.2:** penalties can only be compared at the moment they are assigned |
| E11 | Double-minor cut by a goal on the delayed call (6.2b) | Caller: 2 or 4? | Neither length is right against both the row and the feed | P, S | FR1.2 lengths |
| E12 | Regulation or OT ends | Model: FINAL. Caller: P3 or OT | Caller has no game-over state; 8,770 pair classes | S, D | **Missing:** end of game |
| E13 | "Understood" races the next event (6.12) | Level 2 on for two causes | One clear removes a cause the trader never saw | D | OQ3. **Missing:** "understood" carries what it has seen |
| E14 | Undo after the backend acted (6.11) | Level 2 on for a withdrawn event; prompt open for it | Level 2 and prompts orphaned | D, S | NFR4.2, FR6.3, NFR2.2 |
| E15 | Rescinded or shortened penalty the model has absorbed | Model: power play | No row removes or retypes a penalty; base price wrong until the feed corrects | P | FR5.2 |
| E16 | Penalty review, challenge or penalty shot in progress | Caller: review open | No row, no model state: what leaves the node is undefined | P, D | FR6.2 covers danger, not the price |
| E17 | Coincidental unequal penalties (2 and 5) | Caller: two records | No row or chain of rows gives 4-on-4 then a power play | P | Row rules |
| E18 | Two minors to one player entered as two records | Caller: two records of 2 | Selects a 5-on-3; truth is one man short for 4:00 | P | FR2.1: records have no player |

### 7.2 Other edge cases

| # | Chain | What goes wrong | Sev | Bears on |
|---|---|---|---|---|
| E19 | Row priced at the model's clock | Rows do not move the clock; the model's `elapsed` trails play (median 11 s, p90 75 s) and `pp_seconds` with it | P (small) | Row design |
| E20 | Second penalty on a team already short, first not yet on the feed | Row gives a one-man advantage, truth is 5-on-3 | P | E2 |
| E21 | Failed challenge after a goal the model has not absorbed (6.7) | Bench-minor row built from the pre-goal state | P | E2, FR3.3 |
| E22 | Failed-challenge count wrong after an undo or a mis-entry | 2 minutes where 4 are due, or the reverse | P | FR3.3 |
| E23 | Challenge entered in the last minute of P3 or in OT | Not allowed by rule; the app cannot tell the last minute | C | FR3.3 |
| E24 | Phantom feed goal | Prompt invites the caller to accept a goal that did not happen | S | FR7.4, NFR7.2 |
| E25 | Wrong-team delayed call on the feed | "Penalty team?" prompt for 30-47 s | S | OQ5 |
| E26 | Placeholder minor against a misconduct | Conflict for as long as the retype takes (worst 52 min) | S | OQ5, FR3.2 |
| E27 | Placeholder minor against an assigned 4 or 5 | "Length?" prompt unless the window exceeds about 21 s | S | OQ5 |
| E28 | Coincidental pair arriving one message at a time | Power play appears and disappears; spurious conflict | S | OQ5 |
| E29 | Caller in OT, feed still in P3 | Rows still offered; a goal selects a regulation row | P | E7 |
| E30 | Caller forgets the period change | Model in OT, caller in regulation; rows vanish | S | FR7.2 (period) |
| E31 | Model at INT, caller puck live | No period-start event; INT until the next feed event | C | - |
| E32 | 0:00 of P3 | No rows though the caller is in P3 | P | E7 |
| E33 | SAFE during level 2 | Ubiq told safe while a goal or penalty is unacknowledged | D | OQ2 |
| E34 | Level 2 raised, no trader connected | On for ever, or cleared unseen | D | OQ1 |
| E35 | Level 2 in OT | Level 1 is not set in OT, so level 2 is the only signal and Ubiq gets nothing | D | FR6.1 |
| E36 | Open penalties on both teams, puck live | Rule-impossible; the app allows it (6 classes) | C | FR2.2 |
| E37 | Review tapped with the puck live, or on the wrong target | Attaches to the newest goal or penalty; a later tap changes what "newest" is | S | FR5.1 |
| E38 | Review of a goal with a penalty recorded after it | Default target is the penalty, not the goal | S | FR5.1 |
| E39 | Prompt answered "theirs" after the feed has corrected itself | Applies a value the feed no longer holds | S | FR4.3, NFR4.2 |
| E40 | Caller offline while prompts and "understood" arrive | Inbound messages must be ordered against queued caller events | S, D | FR4.4 |
| E41 | Enrichment link down | Rows are not selected; the feed price goes out unflagged | P | NFR7.1 |
| E42 | Empty-net goal | Feed's `emptynetgoal` does not end a power play in the box; the caller's goal row does | S | Feed rule |
| E43 | Own goal on a delayed call (6.2f) | Goal for the penalised team and a penalty still served: looks like a wrong-team entry | S | FR1.4 |
| E44 | Goalie's minor | Feed shows the goalie off the ice; under the assumed change this no longer matters | C | - |
| E45 | Stream key changes mid-game | A selection keyed to the old stream is dropped | P | Transport, OQ6 |
| E46 | Trader node drops caller-triggered messages | Same `(state_version, priced_at)` as the last price; or older than 30 s | P | NFR7.3 |

---

## 8. Corrections to earlier summaries

| Earlier statement | What the code or docs say |
|---|---|
| Wrong team on 5.9% of delayed calls | Two studies differ: 50 of 842 (5.9%, `nhl-feed-error-rates/penalties.md`) and 34 of 1,180 (2.9%, `nhl-delayed-penalty.md`). Rule 9's own comment says "about 3%" |
| Next-play rows map "almost one-to-one" onto caller buttons | Only a goal, a penalty with a known length (2, 4, 5) and a late pull have a row. Open penalties, wash-outs, overturns, rescinds, penalty shots, everything outside regulation and every chained event do not (3.3) |
| The model state carries the goalie flags | True today (`state.py:420-427`), and the pull row is offered only when the flag is off. Under the assumed change the flag is always off, so the pull row is always offered in its window and no state follows it |
| Pull priced "only in P3 with 6:00 or less, down 1 or 2" | Confirmed for the row (`next_play._pull_priced`). The pricer's docstring also says the base price already assumes a trailing team will pull late (`versions/v1_feed/live_pricer.py:19-22`); not checked further |
| Rows exist "in regulation" | Also at intermissions, and not at exactly 0:00 of P3 (`next_play.in_regulation`) |
| Requirement FR7.2 compares "goalie pulled" | Not possible under the assumed change: the model state never has it |
