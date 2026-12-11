#!/usr/bin/env python3
"""POST to Ubiq /liveSafety exactly like the Swagger request that worked, with the
data service's style of login: requests + HTTPBasicAuth('quant', UBIQ_API_PASSWORD)
(see NHL_data_service/export/tasks.py submit_event_price).

    python3 scripts/ubiq_livesafety_exact.py
"""
import os
from pathlib import Path

import requests
from requests.auth import HTTPBasicAuth

for line in (Path(__file__).resolve().parent.parent / ".env").read_text().splitlines():
    if "=" in line and not line.lstrip().startswith("#"):
        k, v = line.split("=", 1)
        os.environ.setdefault(k.strip(), v.strip().strip("'\""))
_PASSWORD = os.environ["UBIQ_API_PASSWORD"]

URL = "https://api.ubiqanalytics.com/liveSafety"
HEADERS = {"accept": "*/*", "Content-Type": "application/json-patch+json"}
# The body of the Swagger request, with tonight's Winnipeg game (CHI @ WNP).
BODY = """{
  "eventId": 319534,
  "safe": true,
  "sentBy": "string",
  "sentAt": "2026-12-11T00:45:04.345Z"
}"""

response = requests.post(URL, data=BODY, headers=HEADERS, auth=HTTPBasicAuth("quant", _PASSWORD), timeout=30)
print("POST", URL)
print("request headers:", {k: ("<hidden>" if k.lower() == "authorization" else v)
                           for k, v in response.request.headers.items()})
print("request body:", response.request.body)
print("\n--> HTTP", response.status_code, response.reason)
for k, v in response.headers.items():
    print(f"    {k}: {v}")
print("    body:", response.text[:2000] or "(empty)")
