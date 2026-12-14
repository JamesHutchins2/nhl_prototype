# NHL Caller: every state the app can produce

The game state is worked out in one place, `Rules.applyEvents` (`web/static/rules.js`). Every event carries the full resulting state
in its `state` field, so the trader page and the log never recompute anything. The fields are below.

## 1. Period (`period`)

| Value | Shown as | Caller screen |
|---|---|---|
| `"P1"` | P1 | Regulation |
| `"P2"` | P2 | Regulation |
| `"P3"` | P3 | Regulation |
| `"OT"` | OT | Overtime |
| `"SHOOTOUT"` | SHO | Shootout |

Set by `period_changed`. A game starts at P1.

## 2. Safety (`safety`), the central signal

| Value | Meaning | Set by |
|---|---|---|
| `null` | Not called yet (start of game) | — |
| `"danger"` | **DANGER** | `danger`. In regulation, also `goal` and `penalty_called` |
| `"safe"` | **SAFE** | `safe` only. Undoing the event that set danger also takes it away |

- It carries over when the period changes.
- This is what gets sent to Ubiq's live safety feed as `safe: true/false` (`true` only when `safety` is `"safe"`).

## 3. Score (`score.home`, `score.away`)

- Goals for each team, from 0 up. `goal` adds 1.

## 4. Possession (`possession`), OT only

| Value | Meaning |
|---|---|
| `null` | None |
| `"home"` | Home has possession |
| `"away"` | Away has possession |

Set by `possession`.

## 5. Delayed penalties (`penalties`), regulation and OT

One record per delayed penalty called, oldest first, any number per team at once: `{id, team, calledSeq, delayed, outcome}`.

| Field | Values | Set by |
|---|---|---|
| `delayed` | `true`: the arm is up. `false`: the delayed call is over | `true` by `penalty_called`; `false` by `delayed_penalty_ended` (ARM DOWN), by `puck_dead` for every penalty that already has a length, and by `penalty_outcome` when a `puck_dead` has been tapped since the call (`whistled`); never by a goal, and never automatically for a penalty called while the puck was already dead |
| `outcome` | `null` (length not known yet), `"minor"` (2), `"double_minor"` (4), `"major"` (5), `"no_penalty"` | `penalty_outcome`, at any time, before or after ARM DOWN; it may be changed |

- The app tracks only the delayed call, never the time a penalty is served.
- Logs from before penalty records (`delayed_penalty_on` / `delayed_penalty_off` with `minutes`) replay into the same records.

## 6. Potential review (`potentialReview`)

| Value | Meaning |
|---|---|
| `false` | Off |
| `true` | **POTENTIAL REVIEW** on |

Set by `review_on` and `review_off`. Since 14 Dec the toggle is a review record like any other (below): `review_on`
opens a review about nothing with no team, `review_off` ends it as `stands`, and `potentialReview` is `true` exactly
while such a review is open. Only one review can be open at a time, a coach's challenge included.

### 6a. Reviews and coach's challenges (`reviews`, `failedChallenges`, `goals`)

`reviews` lists every review: `{ id, openedSeq, targetKind, targetRef, challengeBy, result }`.

| Field | Values |
|---|---|
| `targetKind` / `targetRef` | `goal`, `penalty` or `penalty_shot` with the record's id; `none` with `null` (nothing entered) |
| `challengeBy` | `home` / `away` for a coach's challenge (regulation only); `null` for the toggle |
| `result` | `null` while open; then `stands`, `overturned` (also `reduced`, `upgraded`, `goal_awarded` in the rules, not offered on the caller page) |

- `review_opened { ref, team?, targetKind, targetRef? }` opens one; `review_result { ref, result }` ends it.
- `overturned` on a goal marks it `overturned` in `goals` (`{ id, team, seq, period, overturned, penaltyShot }`, one per
  goal, id `g<seq>`) and takes it off `score`. A penalty that goal had made NO PENALTY (`washedOutBy`) goes back to no
  length. `overturned` on a penalty sets its outcome to `rescinded`.
- `stands` on a challenge is a lost challenge: `failedChallenges[team]` goes up and a penalty `<review id>:penalty` is
  added to that team with `auto: "failed_challenge"`, outcome `minor` the first time and `double_minor` after, arm
  not up. Like any penalty it sets DANGER in regulation.

### 6b. Penalty shots (`penaltyShots`)

`{ id, team, stage, goalRef, resultSeq }`, `stage` = `awarded` → `in_progress` → `scored` / `missed`.

- `penalty_shot_awarded { team, ref }`, `penalty_shot_started { ref }` (may be skipped), `penalty_shot_result { ref, scored }`.
- One open at a time; regulation and OT, not the shootout. A scored shot adds a goal (`penaltyShot: true`, `goalRef`
  names it) and sets DANGER in regulation.

An event that set DANGER / SAFE carries `safetySet: true`; the server sends the Ubiq message for those (and, as
before, for any change of `safety`), so a scored penalty shot or a lost challenge re-sends DANGER like a goal does.

## 7. Puck (`puckLive`)

| Value | Meaning |
|---|---|
| `false` | **PUCK DEAD** (start of game) |
| `true` | **PUCK LIVE** |

Set by `puck_live` and `puck_dead`. It does not depend on danger or safe.

## 8. Pulled goalie (`goaliePulled.home`, `goaliePulled.away`)

| Value | Meaning |
|---|---|
| `false` | Goalie in net |
| `true` | Goalie pulled |

Set by `goalie_pulled` and `goalie_back`.

## 9. Shootout (`shootout`, period SHOOTOUT)

| Field | Values | Meaning |
|---|---|---|
| `shooter` | `null`, `"home"`, `"away"` | Team shooting (`shootout_shooter`). Switches to the other team after each attempt |
| `shotInProgress` | `false`, `true` | `true` after `shootout_shot_started`, until `shootout_goal` or `shootout_miss` |
| `goals.home`, `goals.away` | 0 and up | Shootout goals. These are counted separately from the regular score |

## 10. Sides (`leftTeamInFirstPeriod`)

Only used for the caller's layout.

| Value | Meaning |
|---|---|
| `null` | Not confirmed yet. The sides screen is shown and away goes on the left |
| `"home"` / `"away"` | Team on the left in P1 (`sides_confirmed`). The sides swap in P2 and OT |

## 11. Undo (`undo`)

- Not a state of its own. It removes the most recent event that hasn't already been undone, and you can undo several steps in a row.
  An undo itself can't be undone. Its `undoes` field names the seq it took back.

---

## Other states in the app

| Area | States |
|---|---|
| Game schedule (`state` from Ubiq) | `PENDING`, `STARTED`, `FINAL` |
| ESPN status text | Free text such as `2nd 10:32` (display only) |
| Caller connection, as traders see it | `caller_status` message, `connected: true` / `false` |
| Caller page connection badge | `LIVE`, `SENDING n`, `OFFLINE`, `OFFLINE · n QUEUED` |
| Keep-alive to Ubiq | Working or failing. It only runs while a caller is connected, and never for the demo game |
| Event delivery, per event | Waiting on the phone, sent over WebSocket and HTTP, acknowledged. Duplicates are acknowledged and ignored. A gap (an event that skips a seq) is rejected with `409` and sent again |
