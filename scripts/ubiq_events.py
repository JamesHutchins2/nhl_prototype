#!/usr/bin/env python3
"""Show what Ubiq's event endpoint returns for hockey, and what the app keeps.

Read-only: one GET to https://api.ubiqanalytics.com/event/. Uses
UBIQ_API_USERNAME / UBIQ_API_PASSWORD from the environment or ../.env, and
never prints them.

    python3 scripts/ubiq_events.py                 # same dates the app asks for
    python3 scripts/ubiq_events.py --team winnipeg # only events mentioning this text
    python3 scripts/ubiq_events.py --raw           # print the raw JSON too
"""
import argparse
import base64
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timedelta
from pathlib import Path
from zoneinfo import ZoneInfo

URL = "https://api.ubiqanalytics.com/event/"
EASTERN = ZoneInfo("America/New_York")
TEAM = re.compile(r"^[A-Z]{2,4}$")  # reTeam in main.go


def load_env(path):
    if not path.exists():
        return
    for line in path.read_text().splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        os.environ.setdefault(k.strip(), v.strip().strip("'\""))


def why_dropped(e, day):
    """The app's filter (scheduleGames in main.go): None if kept, else the reason."""
    if (e.get("competition") or {}).get("name") != "NHL":
        return f"competition is {(e.get('competition') or {}).get('name')!r}, not 'NHL'"
    if not isinstance(e.get("id"), int) or e["id"] <= 0:
        return f"id {e.get('id')!r}"
    parts = e.get("participants") or []
    if len(parts) != 2:
        return f"{len(parts)} participants"
    try:
        # e.g. 2026-12-11T00:07:00.0000000Z: drop the fraction (7 digits) before parsing
        t = datetime.fromisoformat(re.sub(r"\.\d+", "", e["startTime"]).replace("Z", "+00:00"))
    except (KeyError, TypeError, ValueError):
        return f"startTime {e.get('startTime')!r} does not parse"
    if t.astimezone(EASTERN).date().isoformat() != day and e.get("state") != "STARTED":
        return f"not today ({t.astimezone(EASTERN):%a %d %b %H:%M} ET) and not STARTED"
    for p in parts:
        name = (p.get("shortName") or "").strip().upper()
        if not TEAM.match(name):
            return f"shortName {p.get('shortName')!r} is not 2-4 letters"
    return None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--team", help="only show events whose JSON contains this text (any case)")
    ap.add_argument("--raw", action="store_true", help="also print the raw JSON of the events shown")
    ap.add_argument("--sport", default="hockey")
    args = ap.parse_args()

    load_env(Path(__file__).resolve().parent.parent / ".env")
    user, pw = os.environ.get("UBIQ_API_USERNAME"), os.environ.get("UBIQ_API_PASSWORD")
    if not user or not pw:
        sys.exit("UBIQ_API_USERNAME / UBIQ_API_PASSWORD not set (environment or .env)")

    now = datetime.now(EASTERN)
    day = now.date().isoformat()
    q = {"from": (now - timedelta(days=1)).date().isoformat(),
         "to": (now + timedelta(days=2)).date().isoformat(), "sport": args.sport}
    url = URL + "?" + urllib.parse.urlencode(q)
    req = urllib.request.Request(url, headers={
        "Authorization": "Basic " + base64.b64encode(f"{user}:{pw}".encode()).decode(),
        "Accept": "application/json"})
    print(f"GET {url}")
    try:
        with urllib.request.urlopen(req, timeout=15) as res:
            status, body = res.status, res.read()
    except urllib.error.HTTPError as err:
        print(f"HTTP {err.code}\n{err.read()[:2000].decode(errors='replace')}")
        sys.exit(1)
    print(f"HTTP {status}, {len(body)} bytes\n")

    data = json.loads(body)
    events = data if isinstance(data, list) else next(
        (v for v in data.values() if isinstance(v, list)), []) if isinstance(data, dict) else []
    if not isinstance(data, list):
        print(f"top level is {type(data).__name__} with keys {list(data)[:10]}")

    comps = {}
    for e in events:
        c = (e.get("competition") or {}).get("name")
        comps[c] = comps.get(c, 0) + 1
    print(f"{len(events)} events; competitions: {comps}")
    print(f"Eastern day: {day}\n")

    shown = [e for e in events if not args.team or args.team.lower() in json.dumps(e).lower()]
    for e in sorted(shown, key=lambda e: e.get("startTime") or ""):
        parts = sorted(e.get("participants") or [], key=lambda p: p.get("priority", 0))
        teams = " @ ".join(repr(p.get("shortName")) for p in parts)
        why = why_dropped(e, day)
        print(f"{e.get('id')!s:>8}  {(e.get('competition') or {}).get('name')!s:<6} "
              f"{e.get('startTime')!s:<30} {e.get('state')!s:<9} {teams}")
        print(f"{'':10}{'KEPT by the app' if why is None else 'dropped: ' + why}")
        if args.raw:
            print(json.dumps(e, indent=2))
    if args.team and not shown:
        print(f"no event mentions {args.team!r}")


if __name__ == "__main__":
    main()
