# NHL Caller

A tiny prototype for relaying live NHL game events from a courtside "caller" (phone, home-screen web app) to "trader" browsers in real time.
One Go binary with the web pages embedded. It authenticates, validates, appends each event to a per-game log file, fsyncs it, and broadcasts it over WebSockets.
See `v1_spec.md` for the original brief, `ARCHITECTURE.md` for the full contract (routes, messages, **event types**, log format) and `STATES.md` for every game state.

## Run locally

```sh
cp .env.example .env        # set CALLER_PASS / TRADER_PASS
docker compose up --build
```

Logs are written to `./data/<gameId>.jsonl`.

Tests (no local Go needed):

```sh
docker run --rm -v "$PWD":/src -w /src golang:1-alpine go test ./...
```

## Deploy to Fly.io

Set `app` in `fly.toml` to your app name, then:

```sh
fly apps create <app-name>
fly volumes create nhl_data --region iad --size 1
fly secrets set CALLER_PASS=... TRADER_PASS=... UBIQ_API_USERNAME=... UBIQ_API_PASSWORD=...
fly deploy
```

It runs as a single always-on machine with the volume mounted at `/data`.

## URLs

| URL | who |
|---|---|
| `/caller/` | caller: schedule, then game page (Share → Add to Home Screen) |
| `/trader/` | trader: schedule, then live game view |
| `/trader/logs/` | JSON list of game ids that have logs |
| `/trader/logs/<id>.jsonl` | raw log for one game |
| `/healthz` | health check |

Auth is HTTP Basic (users default to `caller` / `trader`; override with `CALLER_USER` / `TRADER_USER`). After the first login a cookie keeps the browser signed in.

The schedule comes from the Ubiq API (`UBIQ_API_USERNAME` / `UBIQ_API_PASSWORD`, fetched by the server); each game's id, and so its log name, is the Ubiq event id. ESPN only adds the live status text.

## Pulling logs

```sh
BASE_URL=https://<app-name>.fly.dev TRADER_PASS=... scripts/pull_logs.sh [out_dir]   # default out_dir: ./logs
```

Each line of a log is one JSON object. The first describes the game, `{"game":{"id","home","away"},"createdAt"}`; then one line per
event, for example:

```json
{"seq":42,"type":"goal","team":"home","tappedAt":1765213456123,"receivedAt":1765213456178,"state":{"period":"P2","safety":"danger","score":{"home":3,"away":1},…}}
```

Times are Unix ms: `tappedAt` is the phone tap time and `receivedAt` is when the server received it. Event types are listed in `ARCHITECTURE.md`.

### Logs from before the readable format

Logs written by the old short-code format (`{"s":42,"e":"GH",…,"z":",D,2,3,1,…"}`) can be converted once:

```sh
docker run --rm -v "$PWD":/src -w /src golang:1-alpine go run ./scripts/convert_logs <old_dir> <new_dir>
```

## Caller guide

The app sets most things automatically; tap what you see, in the order it happens.

**Demo game** (last card on both schedule pages) opens a guided tour of the caller screen (or the trader view) every time; after it, the demo game is free for practice.

| Situation | Taps |
|---|---|
| Opening a game | sides screen: **FLIP** until the teams match how you see them, then **CONFIRM**. The team buttons swap ends by themselves every period (OT included). UNDO all the way back reopens the sides screen |
| New period | pick it in the dropdown at the top (P1, P2, P3, OT, SHO). DANGER / SAFE carries over |
| Dangerous / safe play (regulation) | **DANGER** (red) / **SAFE** (green); the one in force is filled. A goal or a delayed penalty switches to DANGER by itself; only **SAFE** switches it back |
| Possession (OT) | tap the team that has the puck (replaces DANGER / SAFE) |
| Delayed penalty | tap **DELAYED PENALTY** on the team the penalty is on: it stays lit (**ON**) until you tap it again to end it, then pick the penalty length (**2**, **4** or **5** min; **CANCEL** keeps it on) |
| Goal | tap **GOAL** for the team that scored |
| Goal or call may be reviewed | **POTENTIAL REVIEW**: stays lit (**ON**) until you tap it again |
| Play starts / whistle | tap the **PUCK** toggle above UNDO: it reads **PUCK LIVE** (filled) or **PUCK DEAD**. The game starts dead. Separate from DANGER / SAFE |
| Shootout attempt | tap the shooting team → **SHOT START** when the puck leaves the red line → **YES** / **NO**. The other team becomes the shooter by itself |
| Any mistake | **UNDO** (as many times as needed) |
# nhl_prototype
