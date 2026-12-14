# NHL Caller: specification v2 (draft)

14 Dec 2026. **Draft for the owner's sign-off.** This is the one specification the caller application is built and
tested against. It replaces, once signed off:

| Document | What happens to it |
|---|---|
| `ARCHITECTURE.md`, `STATES.md` | Describe **v1**, which is what runs today. Kept until v2 ships, then rewritten from this file |
| `nhl_pss/testlab/docs/caller-state-spec.md` | The game model in section 3 to 6 comes from it. It stays as the reference model's own notes |
| `nhl_pss/testlab/pss_lab/contracts.py` | The reference model's types. Section 10 lists the changes it needs to match this file |
| `nhl_pss/docs/caller-exchange-plan.md` | Its broker objects are replaced by section 9. Its full-state message without `seq` is dropped |
| `v1_spec.md` | The original NBA brief. Its principles hold (section 1); its features do not |

Requirements FR1.1 to FR7.5, which the reference model cites, are not in any repository. **Owner: please add them**
(open question Q9).

Words: **must** is required, **should** is recommended, **open** marks an undecided point (listed in section 12).

## 0. Owner decisions this file is built on

| # | Decision | Date |
|---|---|---|
| O1 | The caller app moves to the revised game model (penalty records, reviews, penalty shots, prompts, two danger levels) | 14 Dec |
| O2 | A team may have several delayed penalties open at once, and the caller can go on without picking a length | 14 Dec |
| O3 | The **Go server** is the RabbitMQ client, and sends one message per caller tap. The phone never talks to the broker | 14 Dec |
| O4 | Traders see a side queue of the events awaiting confirmation; a **Confirm** button pops each one and clears its level-2 cause | 14 Dec |
| O5 | Exact UI details are secondary; the screens in section 8 are a sketch, not a design | 14 Dec |
| O6 | Danger level 1 drives the Ubiq live safety feed exactly as today; SAFE while level 2 is on still sends `safe: true` | 12 Dec |
| O7 | Any caller / model mismatch raises level 2 | 12 Dec |
| O8 | Game ids are Ubiq event ids, the same ids QLT uses | 12 Dec |
| O9 | A delayed penalty ends by its own **ARM DOWN** tap (`delayed_penalty_ended`), or by **PUCK DEAD** once it has a length (revised later on 14 Dec; first decided as "never by PUCK DEAD"). The length is a separate tap, before or after, and optional. The app tracks the delayed call only, never the time served. Picker: 2, 4, 5, no penalty | 14 Dec |

## 1. Principles (kept from v1)

- Simplest robust thing: no frameworks, no build step, no database.
- Readable JSON everywhere, with spelled-out names.
- The caller is **never blocked**: no tap waits on a popup, the network, a confirmation or a length.
- Every tap is kept on the phone until the server has it; nothing is lost on bad signal.
- One place decides each thing: game rules in `Rules` (JS) and its reference model (Python); ordering and durability
  in the Go server; prices in `nhl_pss`.

## 2. System

```
                       WebSocket + POST                         STOMP over WSS (API key)
caller phone ────────────────────────────► Go server ───────────────────────────────► ubiq.caller ──► nhl_pss
   ▲                                       │  ▲   │                                       │
   │ history, inbound (confirm, prompt)    │  │   └── NTLM POST: live safety ──► Ubiq     │ prompts
   └───────────────────────────────────────┘  │                                           ▼
trader browsers ◄── WebSocket: events, inbound┘◄──── Confirm ─────  ubiq.caller.nhl.app (queue)
```

- The **Go server** is the durable relay and the **sequencer**: it numbers nothing (the phone does), but it decides
  the one order in which caller events and inbound messages are recorded. Every component replays that order.
- The **phone** runs `Rules`, the only game logic in the app.
- **Traders** see the game and confirm events.
- **`nhl_pss`** reads everything the log holds, in log order, and sends prompts back.

## 3. The game model

### 3.1 Two streams, one order

A game is two lists:

- **Caller events**: taps, numbered by the phone `seq` = 1, 2, 3, … with no gaps.
- **Inbound messages**: a trader's `confirmed`, and `nhl_pss`'s `prompt` and `prompt_withdrawn`. They are not in the
  caller's seq and cannot be undone.

The **server** gives every inbound message `afterSeq` = the highest caller seq in its log when it recorded the
message. Replay applies the message after that caller event and before the next one; inbound messages with the same
`afterSeq` keep log order. The phone must place inbound messages by `afterSeq`, not by when they reached it, so the
phone, traders and `nhl_pss` all compute the same state. (Replaces the reference model's phone-side `after_seq` and
its clock-based fallback, D1.)

The current state is always `replay(events, inbound)`. Nothing is stored that the two lists do not imply.

### 3.2 Records

Goals, penalties, reviews, penalty shots and shootout attempts are **records with an id**. A later event never
deletes a record: a goal is marked overturned, a penalty gets the outcome `rescinded`. Only `undo` removes a record.

Ids: an event that creates a record may name its id in `ref`; otherwise it is `g<seq>` (goal), `p<seq>` (penalty),
`r<seq>` (review), `s<seq>` (penalty shot), `a<seq>` (shootout attempt). The automatic penalty of a failed coach's
challenge is `<review id>:penalty`. Ids are unique across all kinds.

### 3.3 Undo

`undo` removes the newest standing caller event; tapping again goes further back; an undo is never undone (kept from
v1). An undone event is as if it had never been tapped: its records, its level-2 cause and prompts about its records
go with it. If a trader had already **confirmed** the cause of the undone event, a new level-2 cause of kind
`withdrawn` (`ref` = `undo:<seq of the undo>`) is raised, so the trader learns that what they acted on is gone.

`undo` carries `undoes` = the seq it removes, and replay **must check it**: an undo whose `undoes` is not the newest
standing event is skipped (v1 ignores the field).

An older record is changed with `penalty_outcome` or a review, never by undoing everything since.

## 4. State

`state` is what `Rules.replay` returns. Fields marked **snapshot** are also copied into each caller event (section
7.2); the others are derived from the inbound stream and exist only after replay.

| Field | Start | Values | Snapshot |
|---|---|---|---|
| `period` | `P1` | `P1`, `P2`, `P3`, `OT`, `SHOOTOUT` | yes |
| `safety` (level 1) | `null` | `null`, `danger`, `safe` | yes |
| `level2` | `[]` | Causes `{ref, kind, raisedSeq}`; kind `goal`, `penalty`, `review`, `penalty_shot`, `mismatch`, `withdrawn`. Level 2 is on while not empty | no |
| `score` | 0–0 | Goal records not overturned, per team | yes |
| `goals` | `[]` | `{id, team, seq, tappedAt, period, overturned, penaltyShot}` | yes |
| `penalties` | `[]` | `{id, team, calledSeq, delayed, outcome}` today; the reference model also has `calledAt`, `outcomeSeq`, `samePlayerAs`, `auto`, `washedOutBy` (section 5) | yes |
| `reviews` | `[]` | `{id, openedSeq, targetKind, targetRef, challengeBy, result}`; at most one open | yes |
| `penaltyShots` | `[]` | `{id, team, stage, goalRef, resultSeq}`; stage `awarded`, `in_progress`, `scored`, `missed`; at most one active | yes |
| `failedChallenges` | 0–0 | Per team | yes |
| `possession` | `null` | `null`, `home`, `away` (OT) | yes |
| `puckLive` | `false` | | yes |
| `goaliePulled` | both `false` | Per team | yes |
| `shootout` | | `{shooter, shotInProgress, attempts: [{id, team, seq, scored}], goals}` | yes |
| `leftTeamInFirstPeriod` | `null` | Caller layout only | yes |
| `openPrompts` | `[]` | Prompts not yet answered, withdrawn or made moot | no |
| `ended`, `endedBy` | `false`, `null` | `endedBy`: `caller`, `overtime_goal`, `shootout` | yes |

There is no game clock and no on-ice strength: a penalty record says what was called and what it turned out to be,
never whether it is still being served.

## 5. Penalties

This is where v1 and v2 differ most, and where O2 applies.

### 5.1 Calling a penalty

`penalty_called {team, ref}` (the arm goes up) creates a penalty record with `delayed: true` and **no outcome**. It:

- needs **no length**. The length sheet opens at once so the caller can pick it straight away, and is put off with one
  tap (**LATER**, or anywhere outside the box); the chip stays and every other button carries on (owner, 14 Dec);
- may be tapped **any number of times for the same team**, open or not: each tap is a new record (two players
  penalised on one delayed call are two taps);
- sets level 1 danger in regulation (as v1's `delayed_penalty_on`) and raises a level-2 cause of kind `penalty`;
- may name `samePlayerAs` (another penalty of the same team) when one player takes stacked penalties (2+2, 5+10).
  Strength counts one man per player.

### 5.2 Setting or changing the length

`penalty_outcome {ref, outcome}` sets the outcome of the penalty `ref`, **at any time later** in regulation or OT
(nothing but shootout events and reviews of attempts exists in the shootout), and may be sent again to change it. Any record may be changed, including `no_penalty` and `rescinded` ones.

| Outcome | Meaning | Affects strength |
|---|---|---|
| (none) | Open: called, not yet known | unknown |
| `minor` | 2 min | yes |
| `double_minor` | 4 min (recorded as announced, even when a goal cuts it to 2) | yes |
| `major` | 5 min | yes |
| `match` | 5 min, ejection | yes |
| `misconduct` | 10 min | no |
| `game_misconduct` | Ejection | no |
| `no_penalty` | Washed out by a goal on the delayed call. Never set automatically by a goal | no |
| `rescinded` | Taken back | no |

Setting or changing an outcome **raises the penalty's level-2 cause again** at that seq: the length is what moves
the price, and a trader who confirmed "penalty on TOR" has not yet seen "major". So a penalty usually needs two
confirmations, one for the call and one for the length (open Q3).

When a review overturns a goal, `no_penalty` records that the goal washed out (`washedOutBy` = that goal) go back to
open, with their cause raised again.

### 5.3 Arm down (decided, O9)

A penalty's delayed call ends (`delayed: false`) in one of two ways:

- `delayed_penalty_ended {ref}`, the ARM DOWN tap, ends that one penalty's delayed call, with or without a length.
- `puck_dead` ends the delayed call of **every delayed penalty that already has an outcome** (any outcome, `no_penalty`
  included). A delayed penalty with no outcome yet stays delayed. Undoing the `puck_dead` puts those arms back up.
- Each penalty carries `whistled`: a `puck_dead` has been tapped since its call, while it was still delayed.
  `penalty_outcome` ends the delayed call of a penalty that is `whistled`: the whistle has gone, so the length was all
  it was waiting for (owner, 14 Dec). If it is not, the next `puck_dead` does.
- A penalty **called while the puck already shows dead** has had no whistle tapped since its call. That caller is
  taken not to be using the puck button, so setting its length does not end it; ARM DOWN does (owner, 14 Dec). If the
  caller then does tap PUCK LIVE and PUCK DEAD, it follows the rules above.

Not a goal, and not setting the length by itself. Neither way changes a danger level or an outcome. It is about the
delayed call only: nothing in the app tracks the time a penalty is served. **Built 14 Dec.**

### 5.4 What the caller sees

**Built 14 Dec.** Each team has a **PENALTY** button, always enabled in regulation and OT, lit while any of the team's
arms is up ("2 ARM UP"). Each penalty shows as a chip under it while it still needs the caller: `UP · ?` / `UP · 2`
(filled) while its arm is up, `? MIN` (outlined) while only the length is missing. Once the arm is down and the
length set, the chip drops off (UNDO brings it back). Tapping a chip opens its sheet: **ARM DOWN** (while up) and
**2 / 4 / 5 / NO** penalty; CLOSE changes nothing. Not built yet: "same player as …" and changing the length of a
penalty whose chip has gone (a menu).

## 6. Danger and confirmation

### 6.1 Level 1: DANGER / SAFE (unchanged)

Set by `danger`; in regulation also by a goal of any kind (tapped, penalty-shot goal, goal awarded on review) and by
a penalty of any kind (tapped, or a failed challenge's automatic penalty). Only `safe` clears it. Hidden in OT and
the shootout, as v1 (open Q6: it carries into OT). It drives Ubiq's live safety feed as today (section 7.5).

### 6.2 Level 2: events awaiting a trader's confirmation

Every price-moving event raises a **cause** that stays until a trader confirms it:

| Raised by | Kind | Raised again by |
|---|---|---|
| `goal`, scored penalty shot, goal awarded | `goal` | its review ending other than `stands` |
| `penalty_called`, failed-challenge penalty | `penalty` | `penalty_outcome` on it; reopening (5.2) |
| `review_opened` | `review` | its result, unless `stands` |
| `penalty_shot_awarded` | `penalty_shot` | |
| a `prompt` reaching the game; accepting the model's value | `mismatch` | |
| undoing an event whose cause was already confirmed | `withdrawn` | |

"Raised again": if the cause is still waiting, its `raisedSeq` moves to the new event; if it had been confirmed, it
comes back. SAFE does not touch level 2. With no trader watching, level 2 stays on: no timeout.

### 6.3 Confirming

A trader's `confirmed {causeRef, seenSeq}` removes that one cause if `seenSeq` ≥ the cause's `raisedSeq`. `seenSeq`
is the highest caller seq the trader's page had shown when Confirm was pressed, so a confirmation never clears news
the trader had not seen. Otherwise it does nothing (a second click is harmless).

### 6.4 Prompts from `nhl_pss`

A `prompt` says the model disagrees with the caller about one field (`score`, `period`, `goal_team`, `penalty_team`,
`penalty_outcome`, `missing_goal`, `missing_penalty`, `extra_goal`, `extra_penalty`), with `mine`, `theirs` and the
record it is `about`. The caller answers with one event:

- `prompt_answer {ref, answer: keep_mine}`: closes the prompt.
- `prompt_answer {ref, answer: accept_theirs}`, or `correction {ref, field, value}` with the values spelled out:
  applies the model's value and closes the prompt. Raises no level-1 danger; raises the prompt's `mismatch` cause
  again.

A `prompt_withdrawn` closes the prompt. A prompt about a record the caller has since undone, overturned or rescinded
closes by itself. Answering never blocks the caller.

### 6.5 Prompts as built (14 Dec), and where they differ from 6.4 and 7.3

Built in the caller app as the first slice of v2: `inbound.go`, `rules.js` ("Prompts"), `prompts.js`, both pages.
The trader page sends prompts for now (`POST /trader/prompt`, trader login, `Content-Type: application/json`);
`nhl_pss` will later send the same body over RabbitMQ (9.5). **Any trader login can make text appear on the
caller's phone.**

A sender posts `{"type": "prompt", "id"?, "sentAt"?, "prompt": {…}}` or `{"type": "prompt_withdrawn", "promptRef"}`.
The server sets `id` (`t<n>` when none is given; a repeated id is dropped), `from` (by route: `"trader"`), `afterSeq`
and `receivedAt`, logs `{"inbound": {…}}` and sends `{"type": "inbound", "inbound": {…}}` to the caller and traders.
The prompt:

```json
{"id": "t1",
 "about":   {"kind": "penalty", "seq": 6, "ref": "p6"},
 "field":   "penalty_team", "theirs": "home", "mine": "away", "text": "optional free text, at most 280 characters",
 "context": {"atSeq": 7, "period": "P2", "score": {"home": 1, "away": 1},
             "penalties": [{"team": "home", "delayed": true, "ref": "p5"}, {"team": "away", "delayed": true, "ref": "p6"}],
             "subject": {"kind": "penalty", "team": "away", "ordinal": 2, "of": 2}, "note": "optional short line"}}
```

- `about.kind`: `goal | penalty | period | score | none`. `seq` = the caller event that entered it, `ref` = its record
  (penalties). Both absent for something the caller never entered.
- `field`: the nine of 6.4. Values: a team for `goal_team`, `penalty_team`, `missing_goal`; an outcome for
  `penalty_outcome`; `{"team", "outcome"?}` for `missing_penalty`; `{"home", "away"}` for `score`; a period for `period`;
  none for `extra_goal`, `extra_penalty`. Any other well-formed field name is accepted: the caller sees the text and one
  GOT IT button.
- `context` is **the sender's view of the game when it made the prompt**, not the caller's state, and may differ from it.
  Every part is optional. `penalties` lists the penalties still open in that view (`[]` = none); `subject` says which of
  several similar records is meant, counted over the sender's list, oldest first. The trader page fills it from the
  caller state it is showing; `nhl_pss` will fill it from the model. The card shows it as one line
  ("OTT 1-1 BUF · P2 · delayed penalty on BUF, delayed penalty on OTT"), then "since then: …" when the caller's score,
  period or open penalties now differ, then the question ("Trader asks: confirm the 2nd penalty is on BUF, not OTT.").
- Limits: body 8192 bytes, `mine` / `theirs` 512 bytes each, `context` 2048 bytes and 24 penalties, `note` 140
  characters. Unknown keys inside `context` are dropped.

Differences from 6.4 / 7.3 / 7.6, all deliberate:

1. `about {kind, seq, ref}` replaces `aboutRef`: v1 goals are not records, so a goal is named by its event's seq.
2. **accept_theirs raises level-1 danger** in regulation when it adds or moves a goal or penalty (`missing_goal`,
   `goal_team`, a `score` that goes up, `missing_penalty`, `penalty_team`), like the tap it stands for. 6.4 said no
   danger. Removing one, a length and the period raise none. The server sends Ubiq a message only if the snapshot's
   safety changed (it does not re-send danger while already in danger).
3. A prompt whose subject was undone, or whose claim already holds, **stays open** and says so on the card; 6.4 closed
   it silently. Open prompts are not in the `state` snapshot: they are replayed beside it (`applyEvents(...).prompts`).
4. A `missing_penalty` is added with the arm down (`delayed: false`), id `pc<seq>`.
5. Extra log line `{"seen": {"id", "at"}}` and message `inbound_seen`: the phone has shown the prompt (the trader's
   "delivered"). The phone reports it with `{"type": "inbound_seen", "ids": […]}` on its WebSocket or `POST /caller/seen`.
6. No `"format": 2` on the game line and no refusal of v1 logs: inbound lines are appended to any log, and logs without
   them load as before.
7. Not built: `correction {ref, field, value}`, the `mismatch` level-2 cause, `confirmed`, RabbitMQ. The Node parity
   test with the reference model does not cover prompts; differences 1 to 4 mean the two would not agree as they stand.

## 7. Server

### 7.1 Responsibilities

Unchanged from v1: authenticate, validate the shape, drop duplicate seqs, refuse gaps, append to the log, fsync,
acknowledge, broadcast, feed Ubiq. New in v2:

1. Record **inbound messages** (trader confirmations, prompts from RabbitMQ) in the log, stamping `afterSeq`, `id`
   and `receivedAt`, and pass them to the phone and the traders.
2. Publish **every log line**, in log order, to RabbitMQ (section 9).
3. Still **no game logic**: the server never replays. What it needs for Ubiq comes in the event (`safetySet`).

### 7.2 Caller events (wire and log)

```json
{"seq": 42, "type": "penalty_called", "team": "away", "ref": "p42", "tappedAt": 1765213456123,
 "safetySet": true, "state": { …the snapshot fields of section 4… }}
```

| Field | On | Meaning |
|---|---|---|
| `seq`, `type`, `tappedAt` | all | As v1 |
| `team` | team events; `review_opened` (challenging team), `review_result` (awarded goal's team) | `home` / `away` |
| `period` | `period_changed` | |
| `leftTeam` | `sides_confirmed` | |
| `undoes` | `undo` | The seq it removes (must be the newest standing event) |
| `ref` | record events, prompt answers | The record or prompt id |
| `outcome` | `penalty_outcome`; `review_result` reduced / upgraded | Section 5.2 |
| `samePlayerAs` | `penalty_called` | |
| `targetKind`, `targetRef` | `review_opened` | `goal`, `penalty`, `none`, `shootout_attempt`, `penalty_shot` |
| `result` | `review_result` | `stands`, `overturned`, `reduced`, `upgraded`, `goal_awarded` |
| `scored` | `penalty_shot_result` | |
| `answer` | `prompt_answer` | `keep_mine`, `accept_theirs` |
| `field`, `value` | `correction` | |
| `safetySet` | all | `true` when this event **set** level 1 (even to the value it had). Computed by `Rules`. Replaces the server's copy of the rule (`setsSafety`) |
| `state` | all | The snapshot after this event. At most **8 KB** compacted (v1: 1 KB); frames at most 16 KB |

Event types: v1's `sides_confirmed`, `period_changed`, `danger`, `safe`, `possession`, `goal`, `puck_live`,
`puck_dead`, `goalie_pulled`, `goalie_back`, `shootout_shooter`, `shootout_shot_started`, `shootout_goal`,
`shootout_miss`, `undo`; and new `penalty_called`, `delayed_penalty_ended`, `penalty_outcome` (these three built),
`review_opened`, `review_result`,
`penalty_shot_awarded`, `penalty_shot_started`, `penalty_shot_result`, `prompt_answer`, `correction`, `game_ended`.
v1's `delayed_penalty_on` / `off` are gone (old logs still replay); `review_on` / `off` go next. When each is allowed is `Rules.isAllowed`, which
must match the reference model's `allowed.py`.

### 7.3 Inbound messages (log)

One log line each, as `{"inbound": { … }}`:

```json
{"inbound": {"id": "c7", "type": "confirmed", "afterSeq": 42, "from": "trader", "sentAt": 1765213459000,
             "receivedAt": 1765213459012, "causeRef": "p42", "seenSeq": 42}}
{"inbound": {"id": "pss-293041-17", "type": "prompt", "afterSeq": 44, "from": "pss", "sentAt": …, "receivedAt": …,
             "prompt": {"id": "pss-293041-17", "field": "score", "mine": {"home": 2, "away": 1},
                        "theirs": {"home": 1, "away": 1}, "aboutRef": null}}}
{"inbound": {"id": "pss-293041-18", "type": "prompt_withdrawn", "afterSeq": 45, "from": "pss", …, "promptRef": "pss-293041-17"}}
```

The server checks the shape, sets `afterSeq` and `receivedAt` (and `id` for confirmations: `c<n>`), drops a
message whose `id` is already in the log, and refuses a `seenSeq` above its last seq. It does not check whether the
cause or prompt exists: replay ignores what does not apply.

### 7.4 Messages between server and browsers

| Message | Direction | When |
|---|---|---|
| `history` | → caller, trader | On connect and `GET /caller/history`, as v1, plus `"inbound": [ … ]` (all of them; small) |
| `ack` | → caller | As v1 |
| `event` | → traders | As v1 |
| `inbound` `{"type": "inbound", "inbound": { … }}` | → caller, traders | Each inbound message, once logged |
| `caller_status` | → traders | As v1 |
| `confirm` `{"type": "confirm", "causeRef": "p42", "seenSeq": 42}` | trader → server | Confirm pressed. Also `POST /trader/confirm` with the same body |

A phone that misses an `inbound` message gets it in its next `history`.

### 7.5 Ubiq live safety feed

The message and its delivery are unchanged. It is sent for a new event when `safetySet` is true or the snapshot's
`safety` differs from the previous one (an undo), and re-sent on caller connect and keep-alive recovery as v1.
Inbound messages never change level 1.

### 7.6 Log file

As v1, plus inbound lines. The game line gains `"format": 2`. The server must not append v2 lines to a v1 log
(refuse, as it refuses short-code logs today).

## 8. Screens (sketch, O5)

**Caller.** v1's board, with:
- PENALTY per team (always enabled) and the penalty chips of 5.4, replacing DELAYED PENALTY and its popup.
- REVIEW opens a review on the most recent goal or penalty (in the shootout, the most recent attempt); the result
  picker appears on the review chip.
- A **confirmation strip**: each waiting cause, greyed while waiting, ticked and faded when a trader confirms it
  (with a short flash "GOAL TOR ✓"). A count `L2 · 2 WAITING` in the header while level 2 is on.
- A **prompt card** for each open prompt ("Model has 1–1, you have 2–1": KEEP MINE / ACCEPT THEIRS). Never modal.
- The menu: game over, penalty shot, coach's challenge, older penalties.

**Trader.** v1's page, with a **side queue**: one row per waiting level-2 cause (what it is, team, when raised),
newest first, each with a **Confirm** button that pops it. A cause raised again comes back to the top. Open prompts
and their answers are shown in the event log.

## 9. RabbitMQ

### 9.1 Connection

The Go server connects as a STOMP 1.2 client over `wss://quant.ubiqanalytics.com/rmq/ws`, with settings from
`GET /api/rmq/connection` and an API key with `rmq:publish` and `rmq:consume` (QLT `RMQ_APPLICATION_GUIDE.md`).
Settings: `RMQ_API_KEY`, `RMQ_CONNECTION_URL`, `RMQ_EXCHANGE` (default `ubiq.caller`), `RMQ_IN_QUEUE` (default
`ubiq.caller.nhl.app`). Unset key → RabbitMQ is off, with a warning, as Ubiq is today. Heartbeats on; reconnect with
backoff.

### 9.2 Objects

| Object | Settings |
|---|---|
| `ubiq.caller` | Exchange, topic, durable |
| `ubiq.caller.nhl.pss` | Queue read by `nhl_pss`. Bound on `ubiq.caller.nhl.*.log` and `ubiq.caller.nhl.*.heartbeat` |
| `ubiq.caller.nhl.app` | Queue read by the Go server. Bound on `ubiq.caller.nhl.*.to_app` |
| `ubiq.caller.cap` | Policy on `^ubiq\.caller\.`: 1,000 messages, 4 MiB, drop-head, TTL 60 s |

Routing keys: `ubiq.caller.nhl.<gameId>.log`, `.heartbeat`, `.to_app`. The broker refuses names outside `ubiq.`;
these objects are created by an administrator, never by the app (`rmq:configure` is not needed).

### 9.3 Out: one message per log line

After a line is in the log **and fsynced**, it is published, persistent, to `ubiq.caller.nhl.<gameId>.log`. The body
is the log line itself (a caller event, or `{"inbound": …}`), plus `"gameId"`. Header `message-id`:
`<gameId>:e<seq>` or `<gameId>:i<id>`.

- **Order:** per game, lines are published in log order; the next waits for the broker's receipt of the one before.
- **Never lost by the app:** the server keeps, per game, the number of the last line the broker has receipted in
  `$DATA_DIR/<gameId>.rmq`. On reconnect or restart it resumes after that line. So delivery is at least once.
- **Readers drop duplicates** by `message-id` (or by `seq` for events).
- **Never blocks the caller:** publishing is in the background, after the acknowledgement, like the Ubiq feed.

### 9.4 Out: heartbeat

Every 5 s while a game has a caller connected, `{"type": "heartbeat", "gameId", "lastSeq", "lastInboundId",
"callerConnected": true, "sentAt"}` to `ubiq.caller.nhl.<gameId>.heartbeat` (not persistent, not logged). One more
with `callerConnected: false` when the last caller leaves. `nhl_pss` uses it to tell "nothing happened" from "the
caller is gone", and to notice a line it missed (`lastSeq` ahead of what it has).

### 9.5 In: prompts from `nhl_pss`

`nhl_pss` publishes `{"gameId", "id", "type": "prompt" | "prompt_withdrawn", "sentAt", "prompt" | "promptRef"}` to
`ubiq.caller.nhl.<gameId>.to_app`. The server reads `ubiq.caller.nhl.app` with client acknowledgement, records the
message (7.3) and acknowledges it to the broker **after** the fsync. A message for a game with no log is
acknowledged and dropped. The recorded line then goes out on `.log` like any other, so `nhl_pss` sees its own prompt
in the game's order, with `afterSeq`.

### 9.6 What `nhl_pss` gets

Every caller event (with the full snapshot, so the newest one alone rebuilds the caller's records), every
confirmation and prompt in the same order the phone uses, and heartbeats. It replays level 2 and open prompts with
the reference model. If it misses lines (a stop longer than the queue's 60 s TTL), the next event's snapshot restores
the records; confirmations missed meanwhile are lost to it (accepted for the prototype).

## 10. Changes this asks of the reference model (`nhl_pss/testlab`)

| Change | Why |
|---|---|
| `understood` → `confirmed` (types, causes, docs) | One name (O4) |
| `after_seq` set by the server; drop the clock fallback in `merge_streams` | 3.1 |
| Wire names camelCase (`msgspec` `rename="camel"` or an adapter); add `safetySet`, `delayed` | 7.2, 5.3 |
| `undo` checks `undoes` | 3.3 |
| Fix the 3 failing tests (`game_ended` never generated by the random driver; corrections now raise `mismatch`) | The model must be green to be the oracle |
| Update `caller-state-spec.md` to what the code does (`game_ended`, shootout attempts, `withdrawn`) | It lags its own code |

## 11. Status against this specification

| Area | Reference model (Python) | Caller app today (v1) |
|---|---|---|
| Penalty records, several per team, no length needed | ✅ | ✅ built 14 Dec (`penalty_called`, `penalty_outcome`) |
| Arm down per penalty (5.3) | ✅ `delayed_penalty_ended` | ✅ built 14 Dec |
| Reviews, challenges, penalty shots, game over | ✅ | ⚠️ built 14 Dec: the ☰ menu with coach's challenge (`review_opened` with a team and an explicit target, `review_result` stands / overturned, automatic 2 then 4 minute penalty, goal off the score) and penalty shot (`penalty_shot_awarded` / `started` / `result`); goal records in the state; `safetySet` (7.2) on events and used by the server. Not built: REVIEW is still the toggle (`review_on` / `off`, now a review record about nothing), no result picker for `reduced` / `upgraded` / `goal_awarded` on the page (the rules accept them), no shootout-attempt review, no game over, no older-penalties item |
| Level 2 and confirmations | ✅ (as `understood`) | ❌ |
| Prompts | ✅ | ✅ built 14 Dec, sent from the trader page as a stand-in for `nhl_pss` (6.5). No `correction` event, no level 2 |
| Server-stamped order of inbound messages | ⚠️ phone-stamped | ✅ for `prompt` and `prompt_withdrawn` (`afterSeq`, 3.1) |
| `undoes` checked | ❌ | ❌ |
| Trader side queue and Confirm | n/a | ❌ no Confirm. The trader page can send prompts (`POST /trader/prompt`) |
| RabbitMQ out / in / heartbeat | n/a | ❌ no broker code |
| Ubiq live safety | n/a (level 1 kept) | ✅ |
| Durable two-channel delivery, resume, offline queue | n/a | ✅ |

## 12. Open questions

| # | Question | Recommendation |
|---|---|---|
| Q1 | Does `nhl_pss` switch to a next-play price **on the tap**, or only once a trader has **confirmed** it? This decides what confirmation is for | On the tap; confirmation tells the trader, it does not gate the price |
| ~~Q2~~ | Decided 14 Dec (O9): PUCK DEAD ends every delayed penalty that has a length; setting the length after a PUCK DEAD tapped since the call ends that penalty's (a penalty called with the puck already dead is not ended automatically); ARM DOWN ends one, with or without a length | Closed |
| Q3 | Two confirmations per penalty (call, then length)? (5.2) | Yes |
| Q4 | One tap for common combinations (2+10, 5+game), or two records with `samePlayerAs`? | Two records for now |
| Q5 | A second caller phone on the same game: refuse it? | Refuse while one is connected; traders see who is caller |
| Q6 | Level 1 carries into OT, where DANGER / SAFE are hidden: should entering OT reset it, or show SAFE in OT? | Show DANGER / SAFE in OT |
| Q7 | Any API key with `rmq:publish` can publish a prompt to `.to_app`. Acceptable for the prototype? | Yes; decide again before callers drive real prices |
| Q8 | Dev and production on one broker: separate names (`ubiq.caller.dev`)? | Yes, through `RMQ_EXCHANGE` and `RMQ_IN_QUEUE` |
| Q9 | Where are requirements FR1.1 to FR7.5? | Add them to `docs/` |

## 13. Delivery plan

Each step ends with its tests green; nothing ships to the phone before step 3.

1. **Model.** Make the reference model match this file (section 10). It is the oracle for everything after.
2. **`Rules` v2 in JS.** Port to `rules.js`; extend the Node parity test (`testlab/tests/caller/test_legacy_parity.py`)
   from v1's shared subset to the whole v2 model, inbound messages included: random games, every state field and
   every `isAllowed` answer compared.
3. **Server and screens.** v2 validation and log format; inbound path; trader side queue and Confirm; caller
   penalty chips, confirmation strip, prompt card. Go tests for the new paths; a browser test for the offline queue
   and the confirmation flow.
4. **RabbitMQ.** Out, heartbeat, in. Tested against a local broker (`rabbitmq:4` in Docker): order, restart resume,
   duplicate drop, broker outage, prompt round trip, with a stand-in `nhl_pss` that replays with the reference model
   and must agree with the phone's state after every line.
5. **`nhl_pss`** consumes `.log`, replays, selects, and sends prompts (its own plan).
