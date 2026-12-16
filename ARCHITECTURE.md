# NHL Caller — Architecture & Contract

Single source of truth for all components. Read `v1_spec.md` for the original product brief and `STATES.md` for a plain list of
every game state.

Guiding rules:

- **Simplest robust thing.** No frameworks, no build step, no database.
- **Readable over small.** Every message, log line and state snapshot is plain JSON with spelled-out names
  (`"type": "goal", "team": "home"`), not short codes. A person reading a log file should understand it without this document.

## Overview

```
caller phone (PWA) --WebSocket---> Go server --WebSocket--> trader browsers
                   --HTTP POST---->    |       (every caller event goes out on both channels, identical JSON)
                                       |
                                       +-- append-only log: $DATA_DIR/<gameId>.jsonl  (kept forever)
```

- The **server is a durable relay**: authenticate, validate, drop duplicates by sequence number, append to the log, fsync,
  broadcast, acknowledge. It has **no game logic** beyond reading `state.safety` for the Ubiq live safety feed.
- **Game logic lives only in `web/static/rules.js` (`Rules`)**, run by the caller page. Every event the caller sends carries the
  full game `state` that results from it, so the trader page and the log never recompute anything.
- Hosting: Fly.io, single always-on machine, region `iad`, volume mounted at `/data`.

## File layout

```
main.go             configuration, startup, routes
auth.go             HTTP Basic + cookie login
protocol.go         the JSON messages: caller events, log lines, server -> client messages; event validation
game.go             one game: its log file, its connections, appending events
handlers.go         HTTP + WebSocket handlers
schedule.go         today's games from the Ubiq API
livesafety.go       live safety feed + keep-alive to Ubiq
replay.go           replays: the replay runner's socket, the list of recorded games, starting and controlling a run
*_test.go           tests (go test ./...)
scripts/convert_logs/   one-off tool: converts logs written by the old short-code format to this format
scripts/pull_logs.sh    downloads every log from a running server

web/static/   served at /static/  (PUBLIC, no auth)
  base.css                    shared reset + colour tokens + schedule page styles
  rules.js                    Rules: the game rules — event types, game state, applying events, what may be tapped, labels
  teams.js                    Teams: team colours, logos, team-code aliases
  pages.js                    Pages: query parameters, time formatting, WebSocket URLs, the schedule page, the demo game
  caller.css, caller.js       caller game page
  replay.js                   ReplayBar: a replay's countdown and clock, -1 s / +1 s, stop (caller game page)
  trader.css, trader.js       trader game page
  tour.js                     demo-game guided tour, both game pages
  intro.min.js, introjs.min.css   Intro.js 8.7.0, vendored unmodified (AGPL-3.0 / commercial licence), loaded only by tour.js
  icon-*.png
web/caller/   served at /caller/  (caller auth)
  index.html (schedule), game.html, manifest.webmanifest, sw.js
web/trader/   served at /trader/  (trader auth)
  index.html (schedule), game.html
```

## Vocabulary

| Word | Values |
|---|---|
| team | `"home"` or `"away"` |
| period | `"P1"`, `"P2"`, `"P3"` (regulation), `"OT"` (overtime), `"SHOOTOUT"` |
| regulation | period is `P1`, `P2` or `P3` |
| seq | the event's sequence number: 1, 2, 3, … per game, no gaps |
| times | Unix epoch **milliseconds** (numbers) |

## Server

Go (latest stable), stdlib `net/http` + `github.com/coder/websocket`. `web/` is embedded with `go:embed`, so the binary is
self-contained. No local Go toolchain: build and test through Docker (`golang:1-alpine`). Runtime image
`gcr.io/distroless/static-debian12`.

### Environment

| var | default | notes |
|---|---|---|
| `PORT` | `8080` | |
| `DATA_DIR` | `./data` | `/data` in the container |
| `CALLER_USER` / `CALLER_PASS` | `caller` / required | |
| `TRADER_USER` / `TRADER_PASS` | `trader` / required | |
| `UBIQ_API_USERNAME` / `UBIQ_API_PASSWORD` | none | Ubiq API, the schedule source. Unset → warning at start; `/…/schedule` returns 503, the schedule pages offer only the demo game, the live safety feed is off |
| `LIVE_SAFETY_URL` | `https://api.ubiqanalytics.com/liveSafety` | the live safety feed endpoint (same credentials, sent by NTLM) |
| `KEEPALIVE_INTERVAL` | `5s` | how often the keep-alive is POSTed to `LIVE_SAFETY_URL/keepAliveEvent` while a caller is connected; a Go duration of at least `1s`; `0` / `off` = no keep-alive |
| `REPLAY_USER` / `REPLAY_PASS` | `replay` / none | the replay runner's login. Unset = no replays: their routes do not exist and the pages show nothing of them |

A missing `CALLER_PASS` or `TRADER_PASS` stops the server with a clear error.

### Auth

HTTP Basic, one credential per UI. Realm `caller` or `trader`.
On a valid Basic login the server sets cookie `a_caller` / `a_trader` = hex(HMAC-SHA256(key=pass, msg=role+":"+user)), `Path=/`,
`Max-Age=34560000` (400 days), `HttpOnly`, `SameSite=Lax`, `Secure` when `X-Forwarded-Proto=https` or TLS.
A request is authorized for a role if it has a valid cookie **or** valid Basic credentials for that role (constant-time compares).
Otherwise 401 + `WWW-Authenticate: Basic realm="<role>", charset="UTF-8"`.
The cookie exists because iOS home-screen apps are unreliable with Basic auth. WebSocket upgrades are authorized the same way.

### Routes

Every game route takes `?game=<id>&home=<TEAM>&away=<TEAM>`.
Validation (400 on failure): `game` matches `^[A-Za-z0-9_-]{1,32}$`, `home` / `away` match `^[A-Z]{2,4}$`.

| route | auth | purpose |
|---|---|---|
| `GET /healthz` | none | `ok` |
| `GET /` | none | 302 → `/caller/` |
| `GET /static/*` | none | `web/static` |
| `GET /caller/*` | caller | `web/caller` (`/caller/` → index.html) |
| `GET /caller/ws?…&afterSeq=N` | caller | caller WebSocket (`afterSeq`: see [Resuming](#resuming)) |
| `GET /caller/history?…&afterSeq=N` | caller | the `history` message over HTTP, for when the WebSocket can't connect (`Cache-Control: no-store`) |
| `POST /caller/event?…` | caller | the second event channel: body = the same event JSON sent on the WebSocket. `204` = acknowledged, `409` = an earlier seq is missing, `400` = invalid |
| `GET /caller/schedule`, `GET /trader/schedule` | caller / trader | today's NHL games, see [Schedule](#schedule). `503` Ubiq not configured, `502` Ubiq failed |
| `GET /trader/*` | trader | `web/trader` |
| `GET /trader/ws?…` | trader | trader WebSocket |
| `GET /trader/logs/` | trader | JSON array of game ids that have logs, e.g. `["401937079","test"]` |
| `GET /trader/logs/<game>.jsonl` | trader | the raw log file |
| `GET /pss/ws?game=<id>&afterSeq=N` | pss | the price selection service follows one game (only with `PSS_PASS`): a trader's messages, with the history resuming after `afterSeq` as a caller's does. Takes only `game` (the history's `game` names the teams); `404` while the game has no log: it never creates one |
| `POST /pss/prompt?…` | pss | a prompt or withdrawal from the price selection service, recorded as from `pss` (see [Prompts](#prompts-inbound-messages)) |
| `GET /replay/ws` | replay | the replay runner's socket, see [Replays](#replays) (this route and the three below only with `REPLAY_PASS`) |
| `GET /caller/replays`, `GET /trader/replays` | caller / trader | `{linked, playing, games}`: whether the runner is connected, the run playing now, the recorded games |
| `POST /caller/replays` | caller | `{game, stopPlaying}` → `{id, home, away}`, a new run's id. `404` unknown game, `409` another run is playing (send `stopPlaying` to end it), `503` no runner |
| `POST /caller/replay-control` | caller | `{run, action: "nudge" \| "stop", ms}` → `204`. `409` that run is not playing |
| `GET /pss/logs/`, `GET /pss/logs/<game>.jsonl` | pss | as the trader's: kept until no `nhl_pss` still reads the logs by byte range |

Static responses: `Cache-Control: no-cache`.

### Schedule

The game list and the game id (= the Ubiq event id, so logs are named `<ubiqEventId>.jsonl`) come from
`GET https://api.ubiqanalytics.com/event/?from=&to=&sport=hockey` (HTTP Basic, `UBIQ_API_*`), fetched **by the server** (10 s timeout)
because it needs credentials. `from` / `to` are UTC dates and `to` stops at its midnight, so the server asks for Eastern yesterday …
Eastern today + 2 and keeps events with `competition.name == "NHL"`, two participants and team codes matching `^[A-Z]{2,4}$`, whose
start is on today's **Eastern** date or whose `state` is `STARTED` (a game still running past midnight).
Participants are ordered by `priority` (1 = away, 2 = home). Ordered by start time, then rotation number.

Response:

```json
{"date": "2026-12-10",
 "games": [{"id": "319527", "home": "OTT", "away": "VGK", "startTime": 1796947620000, "state": "PENDING", "rotation": 27}]}
```

`state` is Ubiq's: `PENDING`, `STARTED`, `FINAL`.

The browser (`Pages.renderSchedule`) maps team codes to the ones the pages use (`Teams.normalize`: `NJD`→`NJ`, `SJS`→`SJ`, `LAK`→`LA`,
`TAM`/`TBL`→`TB`, `WNP`→`WPG`, `NAS`→`NSH`, `WAS`→`WSH`, `UTA`→`UTAH`). ESPN only adds the status text: the browser fetches
`https://site.api.espn.com/apis/site/v2/sports/hockey/nhl/scoreboard` itself (ESPN refuses datacenter IPs; 5 s timeout), and a game
with the same teams starting within 6 h shows ESPN's `status.type.shortDetail` (e.g. `2nd 10:32`). Otherwise the card shows the start
time, `Live` or `Final`. If Ubiq fails the page shows the error.
The schedule pages always offer the **demo game** `game=test&home=HOM&away=AWY` (`Pages.DEMO_GAME`).

### Live safety feed

`livesafety.go`. Whenever the game's safety state (`state.safety`) is **set, even to the value it already had**, the server POSTs it
to `LIVE_SAFETY_URL` (NTLM with `UBIQ_API_*`; JSON). **This message is Ubiq's format and does not change:**

```json
{"eventId": 401937079, "safe": true, "sentBy": "quant", "sentAt": "2026-12-10T21:12:38.451Z"}
```

(`eventId` = the game id; `safe` = `state.safety == "safe"`; `sentAt` = UTC time of the attempt.)

- Sent for each new (not duplicate) logged event that is `danger` or `safe`, or `goal` / `penalty_called` in regulation, or any
  event that changes `state.safety` (an `undo`). Never while `state.safety` is `null`, nor for a non-numeric game id (the demo game).
- **Re-sent** (the state in force) when the game's caller count goes 0 → 1 (a caller connects or reconnects), and when the keep-alive
  works again after failing.
- The previous safety state is kept per loaded game (restored from the last log line on load). The list of events that set safety
  mirrors `Rules.applyEvents`; keep the two in step.
- Background, in log order per game (≤ 1000 queued), so it never delays the log write or the acknowledgement. 5 s timeout; up to 3
  attempts on network errors, `5xx` and `429`, then logged and dropped.
- NTLM over **HTTP/1.1 only** (IIS refuses NTLM over HTTP/2).

**Keep-alive.** While a game has a caller connected over the WebSocket, the server POSTs to `LIVE_SAFETY_URL/keepAliveEvent` at once
and then every `KEEPALIVE_INTERVAL`: `{"eventId": 319534, "sentBy": "quant", "sentAt": "2026-12-11T01:39:00.763Z"}`. One sender per
game, never for the demo game, no retries (the next tick is the retry). Caller WebSockets are pinged every `min(15s, KEEPALIVE_INTERVAL)`
(at least 1 s; timeout `max(that, 5s)`) so a vanished phone stops the keep-alive within about two intervals.

### Game log

- One file per game: `$DATA_DIR/<game>.jsonl`, one JSON object per line, **append-only, never rewritten**.
- The first line describes the game: `{"game": {"id": "401937079", "home": "ATL", "away": "BOS"}, "createdAt": 1765213456000}`.
- Every other line is one [event](#events) as the caller sent it, plus `receivedAt` (server time).
- On load: all lines are read into memory. If the file doesn't end in `\n` (crash mid-write), `\n` is appended first.
  Lines that don't parse are left in the file but skipped. A log in the old short-code format (`{"meta":…}`, `{"s":…,"e":…}`)
  is refused (the game can't be opened) until `scripts/convert_logs` has converted it: appending to it would mix two formats.
- Games are loaded on their first connection and closed when they have none.
- WebSocket connections: read limit 16384 bytes; pinged every 15 s (callers more often, see above); each has an outbound queue
  (256 messages, 5 s write timeout; a full queue drops the connection).

### Events

What the caller sends (on the WebSocket and as the POST body), and what each log line holds:

```json
{"seq": 42, "type": "goal", "team": "home", "tappedAt": 1765213456123,
 "state": {"period": "P2", "safety": "danger", "score": {"home": 3, "away": 1}, "possession": null,
           "penalties": [{"id": "p12", "team": "away", "calledSeq": 12, "delayed": false, "outcome": "minor"}],
           "potentialReview": false, "puckLive": true,
           "goaliePulled": {"home": false, "away": false},
           "shootout": {"shooter": null, "shotInProgress": false, "goals": {"home": 0, "away": 0}},
           "leftTeamInFirstPeriod": "away"}}
```

In the log the server adds `"receivedAt": 1765213456178` after `tappedAt`.

Fields:

| field | when | meaning |
|---|---|---|
| `seq` | always | integer > 0, one more than the previous event of the game |
| `type` | always | one of the event types below |
| `team` | types marked *team* | `"home"` / `"away"` |
| `period` | `period_changed` | the new period |
| `ref` | `penalty_called`, `delayed_penalty_ended`, `penalty_outcome` | the penalty's id. `penalty_called` makes it: `p<seq>` |
| `outcome` | `penalty_outcome` | what the penalty turned out to be: `minor` (2), `double_minor` (4), `major` (5) or `no_penalty` (the caller's choices); also accepted: `match`, `misconduct`, `game_misconduct`, `rescinded` |
| `leftTeam` | `sides_confirmed` | team on the caller's left in the 1st period |
| `undoes` | `undo` | the seq of the event it takes back |
| `tappedAt` | always | phone time of the tap |
| `state` | always | the full [game state](#game-state) after this event (≤ 8192 bytes) |

Event types (what may be tapped when is enforced by the caller page, `Rules.isAllowed`):

| type | team? | meaning | allowed when |
|---|---|---|---|
| `sides_confirmed` | (`leftTeam`) | sides screen CONFIRM | first event of the game only; undoing it reopens the sides screen |
| `period_changed` | (`period`) | period picked in the header dropdown; safety carries over | any time, to a different period |
| `danger` | | **DANGER** | regulation, not already danger |
| `safe` | | **SAFE** | regulation (again while safe is allowed: it re-sends SAFE to Ubiq) |
| `possession` | team | possession in overtime | OT, not already that team |
| `penalty_called` | team (`ref`) | a delayed penalty's arm goes up: a new penalty record, arm up, no length. Sets danger in regulation. Blocks nothing | regulation or OT, any number per team, also with others open |
| `delayed_penalty_ended` | (`ref`) | that penalty's arm comes down: the delayed call is over (not the time served, which the app never tracks). Nothing else ends it, not `puck_dead`, a goal or a length. Safety stays as it is | regulation or OT, that penalty's arm is up |
| `penalty_outcome` | (`ref`, `outcome`) | that penalty's length, before or after its arm comes down; may be changed. Safety stays as it is | regulation or OT, a different outcome from the one it has |
| `goal` | team | +1 to the score. Sets danger in regulation | regulation or OT |
| `review_on` / `review_off` | | potential review | regulation or OT, toggling |
| `puck_live` / `puck_dead` | | puck in play / whistle (the game starts dead) | regulation or OT, toggling |
| `goalie_pulled` / `goalie_back` | team | goalie pulled for an extra skater / back in net | regulation or OT, toggling per team |
| `shootout_shooter` | team | team shooting next | shootout, no shot in progress, not already the shooter |
| `shootout_shot_started` | | puck leaves the red line | shootout, shooter set, no shot in progress |
| `shootout_goal` / `shootout_miss` | | result of the attempt; the other team becomes the shooter | shootout, shot in progress |
| `undo` | (`undoes`) | takes back the most recent event not yet undone; tap again to go further back | something to undo |

Logs written before penalty records may hold `delayed_penalty_on` / `delayed_penalty_off` (with `minutes`). The server no longer
accepts them; `Rules.applyEvents` still replays them as a penalty `p<seq>` and its arm coming down with that length.

The server checks the shape (type known, required fields present and valid, `state` a JSON object of at most 8192 bytes), not
whether the event makes sense in the game.

### Game state

`Rules.applyEvents(events)` replays the events in seq order: `undo` removes the newest event still standing, every other event is
added. The remaining events are then applied one by one to the starting state:

| field | start | values |
|---|---|---|
| `period` | `"P1"` | `"P1"`, `"P2"`, `"P3"`, `"OT"`, `"SHOOTOUT"` |
| `safety` | `null` | `null` (not called yet), `"danger"`, `"safe"`. Danger comes from `danger`, and in regulation from `goal` and `penalty_called`; only `safe` takes it back |
| `score` | `{home: 0, away: 0}` | goals (shootout goals are separate) |
| `possession` | `null` | `null`, `"home"`, `"away"` (OT) |
| `penalties` | `[]` | one record per `penalty_called`, oldest first: `{id, team, calledSeq, delayed, outcome}`. `delayed` = the arm is up (until `delayed_penalty_ended`); `outcome` = `null` until a length is picked |
| `potentialReview` | `false` | |
| `puckLive` | `false` | |
| `goaliePulled` | both `false` | per team |
| `shootout.shooter` | `null` | `null`, `"home"`, `"away"` |
| `shootout.shotInProgress` | `false` | `true` between `shootout_shot_started` and the result |
| `shootout.goals` | `{home: 0, away: 0}` | |
| `leftTeamInFirstPeriod` | `null` | caller layout only. Teams change ends every period: the 1st-period sides hold in P1, P3 and the shootout and swap in P2 and OT. `null` = away on the left |

### Server → client messages

| message | to | when |
|---|---|---|
| `{"type": "history", "game": {"id", "home", "away"}, "serverTime": 1765213456000, "callerConnected": true, "events": [ … ], "inbound": [ … ]}` | caller, trader & pss | on connect, and as the `/caller/history` response. `game` = the game line's id and teams. `events` = every event line of the log, in order (not the game line). When resuming: `"resumedAfterSeq": N` and only the events after N |
| `{"type": "ack", "seq": 42}` | caller | after each event received on the WebSocket, duplicates included. Covers every seq ≤ 42 |
| `{"type": "event", "event": { … }}` | traders & pss | each new event (the log line) |
| `{"type": "caller_status", "connected": true, "at": 1765213456000}` | traders | when the game goes from no caller to a caller connected, or back |
| `{"type": "replay", "state": "playing", "linked": true, "puckDropInMs": 14200}` | caller | replays only: on connect and whenever the run changes |

Only one caller per game is expected. Two phones on the same game could each send a different event with the same seq.

### Prompts (inbound messages)

A prompt is a question sent **to** the caller about one thing in the game ("confirm the 2nd penalty is on BUF, not
OTT"). The trader page sends them for now, standing in for the selection service. Full shape and rules:
`docs/caller-spec.md` 6.5. **Any trader login can make text appear on the caller's phone.**

- `POST /trader/prompt?game=&home=&away=` (trader login, JSON): `{"type": "prompt", "prompt": {about, field, theirs,
  mine, text, context}}` or `{"type": "prompt_withdrawn", "promptRef"}`. The server (`inbound.go`) checks shape and
  size, sets `id`, `from`, `receivedAt` and `afterSeq` (the highest caller seq in the log), appends
  `{"inbound": {...}}` to the log, fsyncs, and sends `{"type": "inbound", "inbound": {...}}` to the caller and traders.
- Inbound messages are **not** caller events: no seq, never undone, and they never touch the safety state or Ubiq.
- `history` carries `inbound` (all of them, also on a resume with `afterSeq`) and `seen` (prompt id → when the phone
  showed it), so a caller that was offline, reloads, or connects after a server restart gets every prompt. Without a
  WebSocket the phone polls `GET /caller/history` every 5 s for them.
- `prompt.context` is the **sender's** view of the game when the prompt was made (period, score, open penalties, which
  record is meant). It may differ from the caller's state; the card shows it and says what changed since.
- The phone replays `Rules.applyEvents(events, inbound)`: each inbound message is applied after the event its
  `afterSeq` names. The result has `prompts` beside `state` (the snapshot in every event is unchanged).
- The caller answers with a normal event, `prompt_answer {ref, answer: "keep_mine" | "accept_theirs"}`.
  `accept_theirs` applies the correction where the rules can (move or remove a goal, a penalty's team or length, add a
  missing goal or penalty, remove an extra one, score, period). UNDO of the answer reopens the prompt.
- The phone reports a shown prompt with `{"type": "inbound_seen", "ids": [...]}` (WebSocket, or `POST /caller/seen`);
  the server logs `{"seen": {"id", "at"}}` and tells traders (`inbound_seen`), which is the trader page's "delivered".
- The card sits in the last-action row above the buttons and never covers them; with several open it shows the oldest
  and a count. `web/static/prompts.js` holds the wording for both pages.

### Delivery: two channels, ordered, no duplicates

- The caller sends every event twice with identical JSON: on the WebSocket (when open) and as the body of `POST /caller/event`
  (keepalive fetch, `no-referrer`; `204` = acknowledged). A `204` that moves the acknowledgement forward POSTs the next queued event at
  once; otherwise the oldest unacknowledged event is re-POSTed every 2 s, so an HTTP-only backlog drains in order.
- Server: an invalid event is ignored (no ack; HTTP `400`). `seq ≤ last` → a duplicate (a resend, or the other channel's copy):
  just acknowledge it. `seq > last + 1` → a **gap** (a copy overtook an earlier event on the other channel): ignore it, no ack
  (HTTP `409`); the caller resends in order. Otherwise append the log line, add it to the history, broadcast it to traders, fsync,
  acknowledge. If the write fails, close the connection without acknowledging (the caller resends).
- The caller waits for the first `history` of the page load (WebSocket, or `GET /caller/history` after 3 s without one) before sending:
  after it, its seqs continue from the server's. A tap made before it may reuse a seq the server already has; merging the history then
  keeps the server's event.
- Stuck-socket watchdog: if the oldest unacknowledged event was sent on the socket more than 3 s ago, the caller reconnects.

### Resuming

A caller connecting with `afterSeq=N` (its highest acknowledged seq, sent only if it holds every event 1..N) gets
`"resumedAfterSeq": N` and only the events with `seq > N`, provided `0 < N ≤ last`; otherwise the whole history.

### Replays

A replay plays a recorded game again as if live: SportsRadar's messages go into the pricing pipeline with the delays they
had on the night, while the caller watches the video and taps. The recordings and the player are QLT's `ops/replay` (the
*runner*), which connects to `/replay/ws`; `replay.go` only lists, starts and controls.

- A **run** is one replay of one game. Its game id is `<game>-r<n>`, so it has its own log and an earlier run's taps never
  mix in, here or in the phone's storage. Everything else treats it as any game. The id is not a number, so nothing of it
  is ever sent to Ubiq.
- `POST /caller/replays` gives the next unused id. The run **starts when the caller's WebSocket for it opens**, once: the
  runner remembers every run, so a reload, a lost signal or a restart here does not start it again, and it carries on
  while the phone is away. A trader's connection starts nothing.
- The puck drops 15 s after the start. The bar over the game page counts down to it, then shows the time since; the caller
  starts the video to match and corrects with −1 s / +1 s. Times on the wire are relative (`puckDropInMs`), so the
  machines' clocks need not agree.
- One run plays at a time.

## Pages

- **Schedule** (`/caller/` and `/trader/`): today's games + the demo game; each links to `game.html?game=<id>&home=<HOME>&away=<AWAY>`.
- **Caller game page** (`/caller/game.html`): the tapping screen. Events and the highest acknowledged seq are kept in `localStorage`
  (`events:<game>`, `ackedSeq:<game>`), so taps survive a reload and are sent when the signal comes back. The layout depends on the
  period: regulation (DANGER / SAFE, penalty ×2 with a chip per delayed penalty, goal ×2, review, puck, pulled goalie, undo), OT (possession ×2 instead of
  DANGER / SAFE), shootout (shooter ×2, SHOT START, YES / NO, undo). A service worker serves the page from cache first, so it opens
  instantly on bad arena signal.
- **Trader game page** (`/trader/game.html`): current state + event log with phone, server and trader times and the delay.
- **Demo game tour** (`tour.js`): on the demo game, both game pages start an Intro.js walkthrough every time they open. On the caller
  page each step shows a scripted state through `window.CallerTour.show(events)`; while it runs nothing is saved, sent or tappable.
  `CallerTour.end()` puts the real demo game back.
