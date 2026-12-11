#!/usr/bin/env bash
# Download every game log from the server.
# Usage: BASE_URL=https://<app>.fly.dev TRADER_PASS=... [TRADER_USER=trader] scripts/pull_logs.sh [out_dir]
set -euo pipefail
: "${BASE_URL:?set BASE_URL}" "${TRADER_PASS:?set TRADER_PASS}"
user="${TRADER_USER:-trader}"
out="${1:-logs}"
mkdir -p "$out"
ids=$(curl -fsS -u "$user:$TRADER_PASS" "$BASE_URL/trader/logs/" | tr -d '[]"' | tr ',' '\n')
for g in $ids; do
  curl -fsS -u "$user:$TRADER_PASS" -o "$out/$g.jsonl" "$BASE_URL/trader/logs/$g.jsonl"
  echo "$out/$g.jsonl"
done
