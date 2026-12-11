#!/usr/bin/env python3
"""Send ONE liveSafety message to Ubiq, exactly as the app does, and print the reply.

Same URL, method, headers and body as post() in livesafety.go. Uses
UBIQ_API_USERNAME / UBIQ_API_PASSWORD from the environment or ../.env, and
never prints them.

A message that Ubiq accepts is a real signal on the live feed.

    python3 scripts/ubiq_safety_test.py 319534 danger --dry-run   # show the request, send nothing
    python3 scripts/ubiq_safety_test.py 319534 danger             # send it
"""
import argparse
import base64
import json
import os
import sys
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

URL = os.environ.get("LIVE_SAFETY_URL", "https://api.ubiqanalytics.com/liveSafety")
SENT_BY = "quant"  # safetySentBy in livesafety.go


def load_env(path):
    if not path.exists():
        return
    for line in path.read_text().splitlines():
        line = line.strip()
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            os.environ.setdefault(k.strip(), v.strip().strip("'\""))


def show(method, url, headers=None, data=None, label=""):
    """Make one request and print the full reply (status, headers, body)."""
    req = urllib.request.Request(url, data=data, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=10) as res:
            status, h, reply = res.status, res.headers, res.read()
    except urllib.error.HTTPError as err:
        status, h, reply = err.code, err.headers, err.read()
    except urllib.error.URLError as err:
        print(f"=== {label}\n{method} {url}\n--> {err}\n")
        return
    print(f"=== {label}\n{method} {url}" + (f"\n{data.decode()}" if data else ""))
    print(f"--> HTTP {status}")
    for k, v in h.items():
        if k.lower() != "set-cookie":
            print(f"    {k}: {v}")
    print(f"    body: {reply[:2000].decode(errors='replace') or '(empty)'}\n")


def probe(auth):
    """Requests that cannot put a real game's signal on the feed."""
    json_h = {"Content-Type": "application/json"}
    show("OPTIONS", URL, {"Authorization": auth}, label="1. which methods does the route allow")
    show("GET", URL, {"Authorization": auth}, label="2. GET with our login")
    show("POST", URL, json_h, b'{}', label="3. POST with NO login (401 here = our login is what gets the 403)")
    show("POST", URL, {**json_h, "Authorization": auth}, b'{}',
         label="4. POST with our login, empty body (400 = we may write, 403 = the account may not)")
    now = datetime.now(timezone.utc)
    full = json.dumps({"eventId": 0, "safe": False, "sentBy": SENT_BY,
                       "sentAt": now.strftime("%Y-%m-%dT%H:%M:%S.") + f"{now.microsecond // 1000:03d}Z"},
                      separators=(",", ":")).encode()
    show("POST", URL, {**json_h, "Authorization": auth}, full,
         label=f"5. POST with our login, full body, sentBy {SENT_BY!r}, eventId 0 (no such game). "
               "403 = the account; anything else = it was the body/sentBy")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("event_id", type=int, nargs="?", help="Ubiq event id, e.g. 319534")
    ap.add_argument("state", nargs="?", choices=["danger", "safe"])
    ap.add_argument("--dry-run", action="store_true", help="print the request without sending it")
    ap.add_argument("--probe", action="store_true",
                    help="no game: OPTIONS, GET, and POSTs with an empty body, to see Ubiq's replies")
    args = ap.parse_args()

    load_env(Path(__file__).resolve().parent.parent / ".env")
    user, pw = os.environ.get("UBIQ_API_USERNAME"), os.environ.get("UBIQ_API_PASSWORD")
    if not user or not pw:
        sys.exit("UBIQ_API_USERNAME / UBIQ_API_PASSWORD not set (environment or .env)")
    auth = "Basic " + base64.b64encode(f"{user}:{pw}".encode()).decode()
    if args.probe:
        probe(auth)
        return
    if args.event_id is None or args.state is None:
        ap.error("give an event id and danger/safe, or --probe")

    now = datetime.now(timezone.utc)
    body = json.dumps({"eventId": args.event_id, "safe": args.state == "safe", "sentBy": SENT_BY,
                       "sentAt": now.strftime("%Y-%m-%dT%H:%M:%S.") + f"{now.microsecond // 1000:03d}Z"},
                      separators=(",", ":")).encode()

    print(f"POST {URL}")
    print("Content-Type: application/json")
    print(f"Authorization: Basic <{len(user)}-char username : {len(pw)}-char password, hidden>")
    print(f"\n{body.decode()}\n")
    if args.dry_run:
        print("(dry run: nothing sent)")
        return

    req = urllib.request.Request(URL, data=body, method="POST", headers={
        "Content-Type": "application/json",
        "Authorization": "Basic " + base64.b64encode(f"{user}:{pw}".encode()).decode()})
    try:
        with urllib.request.urlopen(req, timeout=10) as res:
            status, headers, reply = res.status, res.headers, res.read()
    except urllib.error.HTTPError as err:
        status, headers, reply = err.code, err.headers, err.read()
    print(f"--> HTTP {status}")
    for k, v in headers.items():
        if k.lower() not in ("set-cookie",):
            print(f"{k}: {v}")
    print(f"\n{reply[:4000].decode(errors='replace') or '(empty body)'}")


if __name__ == "__main__":
    main()
