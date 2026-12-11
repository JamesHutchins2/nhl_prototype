# NHL Caller — Architecture & Contract

Single source of truth for all components. Read `v1_spec.md` for product requirements.
Guiding rule: **simplest robust thing; nothing beyond the spec.** No frameworks, no build step, no database.

## Overview

```
caller phone (PWA) --WebSocket---> Go server --WebSocket--> trader browsers
                   --HTTP POST---->    |       (every caller event on both, identical bytes)
                                     |
                                     +-- append-only log: $DATA_DIR/<gameId>.jsonl  (kept forever)
```

- The **server is a dumb, durable relay**: authenticate, validate, dedupe by sequence number, append to log, fsync, broadcast, ack. It has **no game logic**.
- **Game logic lives only in `web/static/common.js` (`NBA.reduce`)**, run by the caller page. Every event the caller sends carries a snapshot `z` of the resulting state, so the trader page and the log never need to recompute anything.
- Hosting: Fly.io, single always-on machine, region `iad`, volume mounted at `/data`.

## File layout & ownership

```
main.go, go.mod, go.sum                 server            (server agent)
livesafety.go                           live safety feed to Ubiq (server agent)
Dockerfile, fly.toml, docker-compose.yml, .dockerignore, .gitignore, .env.example, README.md,
scripts/pull_logs.sh                    deploy/ops        (server agent)
web/static/   served at /static/  (PUBLIC, no auth)
  base.css                              shared reset/vars (lead)
  common.js                             NBA.* helpers + reducer (lead)
  icon-180.png icon-192.png icon-512.png                  (lead)
  caller.css, caller.js                 caller UI         (caller agent)
  tour.js                               demo-game guided tour, both game pages (lead)
  intro.min.js, introjs.min.css         Intro.js 8.7.0, vendored unmodified (AGPL-3.0 / commercial licence), loaded only by tour.js
  trader.css, trader.js                 trader UI         (trader agent)
web/caller/   served at /caller/  (caller auth)
  index.html                            schedule page     (lead)
  game.html, manifest.webmanifest, sw.js                  (caller agent)
web/trader/   served at /trader/  (trader auth)
  index.html                            schedule page     (lead)
  game.html                                               (trader agent)
```

Do not edit files you do not own; if you need a change in someone else's file, say so in your report.

## Server

Go (latest stable), stdlib `net/http` + `github.com/coder/websocket`. `web/` embedded with `go:embed`, so the binary is self-contained.
No local Go toolchain: build/tidy via Docker (`golang:1-alpine`). Runtime image `gcr.io/distroless/static-debian12` (root user, so it can write the Fly volume; has CA certs).

### Env

| var | default | notes |
|---|---|---|
| `PORT` | `8080` | |
| `DATA_DIR` | `./data` | `/data` in container |
| `CALLER_USER` / `CALLER_PASS` | `caller` / required | |
| `TRADER_USER` / `TRADER_PASS` | `trader` / required | |
| `UBIQ_API_USERNAME` / `UBIQ_API_PASSWORD` | none | Ubiq API (HTTP Basic), the schedule source. Unset → warning at start; `/…/schedule` returns 503 and the schedule pages offer only the demo game |
| `LIVE_SAFETY_URL` | `https://api.ubiqanalytics.com/liveSafety` | the [live safety feed](#live-safety-feed) endpoint; the feed is on only when `UBIQ_API_*` are set (same credentials, sent by NTLM) |
| `KEEPALIVE_INTERVAL` | `5s` | how often the [keep-alive](#live-safety-feed) is POSTed to `LIVE_SAFETY_URL/keepAliveEvent` while a caller is connected; a Go duration, at least `1s`; `0` / `off` = no keep-alive |

Missing a `*_PASS` → exit with a clear error.

### Auth

HTTP Basic, one credential per UI. Realm `caller` or `trader`.
On a valid Basic login, set cookie `a_caller` / `a_trader` = hex(HMAC-SHA256(key=pass, msg=role+":"+user)), `Path=/`, `Max-Age=34560000` (400 days), `HttpOnly`, `SameSite=Lax`, `Secure` when `X-Forwarded-Proto=https` or TLS.
A request is authorized for a role if it has a valid cookie **or** valid Basic creds for that role (constant-time compares). Otherwise 401 + `WWW-Authenticate: Basic realm="<role>", charset="UTF-8"`.
Reason for the cookie: iOS home-screen apps are unreliable with Basic auth; the cookie keeps them logged in. WebSocket upgrades are authorized the same way (cookie is sent on same-origin WS).

### Routes

| route | auth | purpose |
|---|---|---|
| `GET /healthz` | none | `ok` |
| `GET /` | none | 302 → `/caller/` |
| `GET /static/*` | none | embedded `web/static` |
| `GET /caller/*` | caller | embedded `web/caller` (`/caller/` → index.html) |
| `GET /caller/ws?g=&h=&a=&since=` | caller | caller WebSocket (`since` = resume, see `hist`) |
| `GET /caller/hist?g=&h=&a=&since=` | caller | the caller `hist` message over HTTP (`Cache-Control: no-store`; the service worker skips it), fetched every 3 s while no hist has arrived this page load, so the POST channel can start when the WebSocket can't connect |
| `POST /caller/ev?g=&h=&a=` | caller | redundant event channel: body = the same frame sent on the WebSocket; `204` (no body) = ack of that seq, `409` seq gap, `400` invalid |
| `GET /trader/*` | trader | embedded `web/trader` |
| `GET /caller/schedule`, `GET /trader/schedule` | caller / trader | today's NHL games from Ubiq, see [Schedule](#schedule) (`Cache-Control: no-store`; the service worker skips it). `503` Ubiq not configured, `502` Ubiq failed |
| `GET /trader/ws?g=&h=&a=` | trader | trader WebSocket |
| `GET /trader/logs/` | trader | JSON array of game ids that have logs, e.g. `["401937079","test"]` |
| `GET /trader/logs/<g>.jsonl` | trader | raw log file (for scripts: `curl -u trader:PASS …`) |

Validation (400 on failure): `g` matches `^[A-Za-z0-9_-]{1,32}$`, `h`/`a` match `^[A-Z]{2,4}$`.
Static responses: `Cache-Control: no-cache`.

### Schedule

**Source of truth: Ubiq.** The game list and the game id `g` (= the Ubiq event id, so logs are named `<ubiqEventId>.jsonl`) come from
`GET https://api.ubiqanalytics.com/event/?from=&to=&sport=hockey` (HTTP Basic, `UBIQ_API_*`), fetched **by the server**
(`handleSchedule`, 10 s timeout) because it needs credentials. `from`/`to` are UTC dates and `to` stops at its midnight, so the server asks
for Eastern yesterday … Eastern today + 2 and keeps (`scheduleGames`) events with `competition.name == "NHL"`, two participants and
team codes matching `^[A-Z]{2,4}$`, whose start is on today's **Eastern** date, or whose `state` is `STARTED` (a game still running past midnight).
Mapping: `id` → `id` (string), `participants[]` by `priority` (1 = away, 2 = home: "away at home") → `a` / `h` (`shortName`, uppercased),
`startTime` → `t` (Unix ms), `state` → `st` (`PENDING`, `STARTED`, `FINAL`), `rotationNumber` → `rot`. Ordered by `t`, then `rot`.
Response: `{"date":"2026-12-10","games":[{"id":"319527","h":"OTT","a":"VGK","t":1796947620000,"st":"PENDING","rot":27}]}`.

The browser (`NBA.renderSchedule` in `common.js`) maps the team codes to the ones the pages use (the `COLORS` keys:
`NJD`→`NJ`, `SJS`→`SJ`, `LAK`→`LA`, `TAM`/`TBL`→`TB`, `WNP`→`WPG`, `NAS`→`NSH`, `WAS`→`WSH`, `UTA`→`UTAH`; `NBA` `ALIAS`).
**ESPN only adds the status text:** the browser also fetches `https://site.api.espn.com/apis/site/v2/sports/hockey/nhl/scoreboard`
itself (CORS `*`; not proxied because ESPN returns 403 to datacenter IPs such as Fly.io's; 5 s timeout), and a Ubiq game with the same
home / away teams (same code mapping) starting within 6 h of the ESPN event shows its `status.type.shortDetail` (e.g. `2nd 10:32`).
Without a match, or if ESPN fails, the card shows the Ubiq start time in local time, `Live` (`STARTED`) or `Final`. ESPN-only games are not listed.
If Ubiq fails the page shows the error (no ESPN fallback: ESPN ids would start a second log for the same game).
The schedule pages also always offer the **demo game** `g=test&h=HOM&a=AWY` (`NBA.DEMO`; the id `test` keeps the old practice-game log).

### Live safety feed

`livesafety.go`. Every time the central danger state (`z.d`, see [Event codes](#event-codes)) is **set, even to the value it already had**, the server POSTs it to `LIVE_SAFETY_URL` (NTLM with `UBIQ_API_*`: Ubiq answers Basic auth there with 403; JSON):
`{"eventId":401937079,"safe":true,"sentBy":"quant","sentAt":"2026-12-10T21:12:38.451Z"}`
(`eventId` = the game id `g`, i.e. the Ubiq event id; `safe` = `z.d == "S"`; `sentAt` = UTC time of the attempt).
- Sent for each new (not duplicate) logged event that is `D1` / `D0`, or `GH` / `GA` / `DPH1` / `DPA1` in regulation (`z.q <= 3`), or any event that changes `z.d` (an UNDO). Never while `z.d` is empty, nor for a non-numeric game id (the demo game `test`).
- **Re-sent** (the state in force, in log order with the rest) when the game's caller count goes 0 → 1 (a caller connects, or reconnects after a drop or a server restart), and when the keep-alive works again after failing. Ubiq heard nothing from us in between, and otherwise would not learn the state until the next event that sets it. Not for a 2nd caller, traders, or an HTTP-only caller.
- The previous `z.d` is kept per loaded game (restored from the last log line on load). The server reads only `z.d` / `z.q`; the code list above mirrors `NBA.reduce`, so keep the two in step.
- Background, in log order per game (one sender goroutine per game while it has messages; ≤ 1000 queued), so it never delays the log write or the ack. 5 s timeout; up to 3 attempts on network errors, `5xx` and `429`, then the message is logged and dropped. Messages still queued at shutdown are lost.
- NTLM over **HTTP/1.1 only**: NTLM authenticates a connection, and IIS answers it over HTTP/2 with 401.
- A successful post logs nothing; a failed one logs `liveSafety <id> safe=<bool>: HTTP <code> (…)`.

**Keep-alive.** While a game has a caller connected (a caller WebSocket open and answering pings), the server POSTs to `LIVE_SAFETY_URL` + `/keepAliveEvent` (same NTLM client) at once and then every `KEEPALIVE_INTERVAL`:
`{"eventId":319534,"sentBy":"quant","sentAt":"2026-12-11T01:39:00.763Z"}`
- One sender per game: it starts when the game's caller count goes 0 → 1 and stops when it goes back to 0 (traders don't count; never for the demo game). No retries: the next tick is the retry.
- Logs: `keepAlive <id>: caller connected, sending every …`, `…: ok` (first success), `…: HTTP <code> (failing; …)` on each change from working to failing, `…: caller gone, stopped (<n> sent, <m> failed)`.
- A caller counts only over the WebSocket: a caller whose WebSocket is blocked (HTTP-only fallback) sends no keep-alive.
- Caller WebSockets are pinged every `min(15s, KEEPALIVE_INTERVAL)` (at least 1 s; timeout `max(that, 5s)`), so a caller that vanishes (phone locked, network lost) stops the keep-alive within about two intervals.

### Game hub & log

- One log file per game: `$DATA_DIR/<g>.jsonl`, one JSON object per line, **append-only, never rewritten**.
- When a log file is created, first line is meta: `{"meta":{"g":"401937079","h":"ATL","a":"BOS"},"r":<serverMs>}`.
- On load: read all lines into memory (`hist`), `last` = max `s`. If the file doesn't end in `\n` (crash mid-write), append `\n` first. Unparseable lines are kept in the file but skipped.
- Games are loaded lazily on first connection and evicted from memory (file closed) when they have no connections.
- Every WebSocket connection: read limit 1024 bytes; server pings every 15s, caller connections at the keep-alive rate if shorter (closes on failure; see [Live safety feed](#live-safety-feed)); each connection has a buffered outbound queue + writer goroutine (5s write timeout; if the queue is full, drop that connection).

### WebSocket protocol

Text frames, kept as small as possible (spec req 9). Times are Unix epoch **milliseconds**.

**Caller → server** (event): comma-separated text `s,e,t,x,z` — about 40 bytes.
```
42,GH,1765213456123,,,D,2,3,1,,0,0,,,0
43,U,1765213457000,42,,D,2,2,1,,0,0,,,0
```
- `s` sequence number (int > 0, strictly increasing per game), `e` event code, `t` phone tap time, `x` the seq being undone (empty unless `e` is `U`), `z` = everything after the 4th comma: the resulting-state snapshot as the positional string `NBA.zStr` (`p,d,q,h,a,k,sh,sa,f,dp,rv,pl,gp`), opaque to the server, ≤ 200 bytes once JSON-quoted.
- Legacy: a frame starting with `{` is the old JSON form `{"s":..,"e":..,"t":..,"x":..,"z":{..}}` (a caller page still cached by the service worker after a deploy); accepted the same way, and acked over the WebSocket with the old `{"k":"ack","s":42}`.
- **Redundancy:** the caller sends every frame twice with identical bytes: on the WebSocket (when open) and as the body of `POST /caller/ev` (keepalive fetch, `no-referrer`; `204` = ack). A `204` that moves the ack forward POSTs the next queued event at once; otherwise the oldest unacked event is re-POSTed every 2 s, so an HTTP-only backlog drains in order. Sends wait for the first `hist` of the page load (WebSocket or `GET /caller/hist`): after it, local seqs continue from the server's. (A tap made before it can reuse a seq the server already has; the hist merge then keeps the server's event.)
- Server: reject (ignore, no ack) if `e` not a valid code or fields malformed. If `s <= last` → duplicate (resend, or the other channel's copy): just ack. If `s > last+1` → **gap** (a copy overtook an earlier event on the other channel): ignore, no ack (HTTP: `409`); the caller resends in order. Seqs are therefore contiguous in the log and an ack of `s` covers every seq ≤ `s`. Else (`s == last+1`) build the log line by adding `r` (server receive ms):
  `{"s":42,"e":"GH","t":1765213456123,"r":1765213456178,"z":",D,2,3,1,,0,0,,,0"}` (+ `"x"` when present; legacy frames and older logs have an object `z`, which clients normalize with `NBA.zObj`), append + `\n`, add to `hist`, broadcast to traders, fsync, then ack. If the write fails, close the connection without acking (client will resend).

**Server → client**:
| message | to | when |
|---|---|---|
| `{"k":"hist","now":<ms>,"caller":true,"ev":[<log lines…>]}` | caller & trader | immediately on connect; `ev` = every line of the log in order (including the meta line). **Resume:** a caller connecting with `since=N` (its highest acked seq, sent only if it holds every event 1..N) gets `"from":N` and only the lines with `s > N`, provided `0 < N <= last`; otherwise the whole log as above |
| `42` (bare seq) | caller | WebSocket ack after each event (incl. duplicates); cumulative |
| `{"k":"ev","ev":<log line>}` | traders | each new event |
| `{"k":"caller","on":true,"r":<ms>}` | traders | when the number of connected callers for that game changes between 0 and >0 |

Single caller per game is assumed. Resume (`since`) relies on it: two phones tapping the same game at once could each keep a different event under the same seq.

### Event codes

The caller screen depends on the period: **regulation** (P1–P3): DANGER / SAFE, delayed penalty ×2, goal ×2, potential review, puck dead / live, pulled goalie, undo. **OT**: the same with possession ×2 in place of DANGER / SAFE. **Shootout** (SHO): shooter ×2, SHOT START, YES / NO, undo.

| code | meaning | valid when (enforced by caller UI) |
|---|---|---|
| `LA` / `LH` | sides screen **CONFIRM**: away / home on the left for the 1st period (`st.left`). Caller layout only: `NBA.leftTeam(st)` swaps the team buttons every period (even periods swapped, OT included). Games without it keep away on the left | first event of the game only; UNDO of it reopens the sides screen |
| `Q1`–`Q5` | period from the header dropdown: `Q1`–`Q3` = P1–P3, `Q4` = OT, `Q5` = shootout (`z.q`). DANGER / SAFE carries over | any time (not the current period) |
| `D1` / `D0` | **DANGER** / **SAFE** (`z.d` = `D` / `S`). One central danger state: in regulation `GH` / `GA` and `DPH1` / `DPA1` also set DANGER; **only `D0` (SAFE) takes it back** (or UNDO of the event that set it) | regulation; `D1` not already in force (`D0` any time: tapping SAFE while SAFE logs another `D0`, which re-sends SAFE to Ubiq) |
| `H` / `A` | possession → home / away (`z.p`) | OT, not already in possession |
| `DPH1`, `DPA1` | delayed penalty on home / away: **on** (one toggle button per team; stays on until tapped again; `z.dp` = `H`, `A`, `HA` or empty). Sets DANGER in regulation | regulation or OT |
| `DPH2` / `DPH4` / `DPH5`, `DPA2` / `DPA4` / `DPA5` | delayed penalty on home / away **off**, with the penalty length in minutes, picked in the popup that tapping the lit button opens (CANCEL sends nothing). DANGER stays. `DPH0` / `DPA0` = off without a length (older logs; still accepted) | that team's delayed penalty on |
| `GH` / `GA` | goal home / away: +1 (`z.h` / `z.a`). Sets DANGER in regulation | regulation or OT |
| `RV1` / `RV0` | potential review **on** / **off** (toggle button; stays on until tapped again; `z.rv` = 1 / 0) | regulation or OT |
| `PL1` / `PL0` | puck **live** / **dead** (one toggle button above UNDO; starts dead; independent of DANGER / SAFE; `z.pl` = 1 / 0) | regulation or OT, not already in force |
| `GPH1` / `GPH0`, `GPA1` / `GPA0` | goalie pulled home / away: **pulled** / **back in**. The PULLED GOALIE bar (between puck dead / live and UNDO) opens into one toggle per team + close; tapping a team sends the event and closes it. Stays pulled until tapped again (`z.gp` = `H`, `A`, `HA` or empty) | regulation or OT, not already in force |
| `SH` / `SA` | shootout: home / away shooting (`z.k`) | shootout, no attempt under way, not already the shooter |
| `SS` | shootout: shot start, puck off the red line (`z.f = 'S'`) | shootout, shooter set, no attempt under way |
| `SY` / `SN` | shootout: goal yes / no. Yes = +1 shootout goal for the shooter (`z.sh` / `z.sa`); either way the attempt ends and the other team becomes the shooter | shootout, attempt under way |
| `U` | undo the last effective (not yet undone) event; multi-step | there is something to undo |

### Reducer (in `common.js`, used by the caller)

`NBA.reduce(events)` → `{stack, st}`:
1. Walk events in seq order; `U` pops the top of `stack`, anything else pushes. (`U` is never itself undone.)
2. Fold `stack` into `st = {p: null|'H'|'A', d: ''|'D'|'S', sc: {H, A}, q: 1..5, left: null|'H'|'A', so: {H, A}, k: null|'H'|'A', shot: bool, dp: {H: bool, A: bool}, rv: bool, pl: bool, gp: {H: bool, A: bool}}`. Shootout goals (`so`) are kept apart from the score (`sc`).

`NBA.snapshot(st)` → `z = {p, d, q, h: homeScore, a: awayScore, k: shooter, sh / sa: home / away shootout goals, f: ''|'S', dp: ''|'H'|'A'|'HA', rv: 0|1, pl: 0|1, gp: ''|'H'|'A'|'HA'}` (`'S'` = shootout shot under way).

### `common.js` API (global `NBA`)

- `NBA.params()` → `{g, h, a}` from the query string.
- `NBA.reduce(events)`, `NBA.snapshot(st)` — see above. `NBA.zStr(z)` / `NBA.zObj(str)` — `z` object ↔ wire/log string `p,d,q,h,a,k,sh,sa,f,dp,rv` (`zObj` passes an object through).
- `NBA.qName(q)` → `P1`–`P3`, `OT`, `SHO`. `NBA.isOT(q)` → q is the overtime. `NBA.leftTeam(st)` → team on the left of the caller screen.
- `NBA.label(ev, teams, bySeq?)` → display string, e.g. `"DANGER"`, `"GOAL TOR"`, `"DELAYED PENALTY BOS"`, `"SO GOAL BOS"`, `"UNDO GOAL TOR"` (`teams = {H:'TOR', A:'BOS'}`; `bySeq` = map seq→event for undo targets).
- `NBA.fmtTime(ms)` → local `HH:MM:SS.mmm`.
- `NBA.wsUrl(path)` → `ws(s)://<host><path>`.

## Pages

- **Schedule** (`/caller/` and `/trader/` `index.html`): list of today's games (from Ubiq via the server, live status from ESPN fetched by the browser) + demo game; each links to `game.html?g=<id>&h=<HOME>&a=<AWAY>`.
- **Caller game page** (`/caller/game.html`): see caller agent brief / spec requirements 3–12. Layout follows the design image: away team left, home team right.
- **Trader game page** (`/trader/game.html`): current state + event log with timestamps.
- **Demo game tour** (`tour.js`): on the demo game only, both game pages start an Intro.js walkthrough every time they open (it loads `intro.min.js` / `introjs.min.css` itself). Caller: each step shows a scripted state through `window.CallerTour.show(codes)` (defined in `caller.js` for the demo game only); while it runs, taps, saves and sends are off, the real event list is kept aside, and a `hist` that arrives is held. `CallerTour.end()` on exit puts the real demo game back. Trader: highlights the live page as it is.

Visual style (from the design image): black background, rounded rectangular dark buttons with thin light borders, white bold condensed uppercase text, selected/active = filled light. Shared CSS variables in `base.css`.
