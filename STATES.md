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
| `"danger"` | **DANGER** | `danger`. In regulation, also `goal` and `delayed_penalty_on` |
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

## 5. Delayed penalty (`delayedPenalty.home`, `delayedPenalty.away`), regulation and OT

| Value | Meaning |
|---|---|
| `false` | No delayed penalty on that team |
| `true` | Delayed penalty on that team |

- **On:** `delayed_penalty_on`.
- **Off:** `delayed_penalty_off`, with `minutes` 2, 4 or 5 (logs converted from the old format may have no length).

## 6. Potential review (`potentialReview`)

| Value | Meaning |
|---|---|
| `false` | Off |
| `true` | **POTENTIAL REVIEW** on |

Set by `review_on` and `review_off`.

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
