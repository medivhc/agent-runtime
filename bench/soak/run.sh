#!/usr/bin/env bash
# P48 long-run soak: drive a real agent-runtime server with continuous
# create + SSE turn traffic while sampling process RSS and SQLite file sizes.
#
# Unlike bench/regression's latency trials, soak runs one process for the whole
# duration. Each worker reuses its session and creates a fresh one every
# CREATE_EVERY turns, so both turn writes and session/audit writes accumulate
# in the same database.
#
# Usage:
#   bench/soak/run.sh                          # 30s smoke
#   DURATION=24h WORKERS=2 DELAY_MS=50 bench/soak/run.sh   # release soak
#   OUT=/tmp/opencode/p48-soak DURATION=1h MAX_RSS_GROWTH_MB=128 bench/soak/run.sh
#
# The harness exits nonzero on request errors, audit-chain failure, or an
# enabled growth threshold breach. Kill it early and inspect the log/report.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${OUT:-/tmp/opencode/p48-soak-results}
DURATION=${DURATION:-30s}
WORKERS=${WORKERS:-4}
CREATE_EVERY=${CREATE_EVERY:-50}
SAMPLE_INTERVAL=${SAMPLE_INTERVAL:-1s}
TIMEOUT=${TIMEOUT:-60s}
IDEMPOTENCY=${SOAK_IDEMPOTENCY:-none}
DELTAS=${DELTAS:-20}
DELAY_MS=${DELAY_MS:-2}
FIRST_DELAY_MS=${FIRST_DELAY_MS:-10}
MAX_RSS_GROWTH_MB=${MAX_RSS_GROWTH_MB:-0}
MAX_DB_GROWTH_MB=${MAX_DB_GROWTH_MB:-0}
MAX_CONCURRENT=${MAX_CONCURRENT_SESSIONS:-$WORKERS}
KEEP=${KEEP:-0}
EXTRA_FLAGS=()
[ "$KEEP" = "1" ] && EXTRA_FLAGS+=(-keep)

if ! command -v go >/dev/null 2>&1; then
  if [ -x /usr/local/go/bin/go ]; then
    export PATH="/usr/local/go/bin:$PATH"
  else
    echo "go not found in PATH" >&2
    exit 1
  fi
fi

mkdir -p "$OUT/bin"
HARNESS="$OUT/bin/bench-regression"
BIN="$OUT/bin/agent-runtime"

if [ "${SKIP_BUILD:-0}" != "1" ]; then
  echo "== building soak harness and server =="
  (cd "$ROOT" && go build -o "$HARNESS" ./bench/regression)
  (cd "$ROOT" && go build -o "$BIN" ./cmd/agent-runtime)
fi

if [ ! -x "$HARNESS" ] || [ ! -x "$BIN" ]; then
  echo "missing binaries under $OUT/bin; run without SKIP_BUILD=1 first" >&2
  exit 1
fi

echo "== soak duration=$DURATION workers=$WORKERS create_every=$CREATE_EVERY =="
echo "== output: $OUT/soak.json $OUT/soak-report.md =="

"$HARNESS" \
  -bin "$BIN" \
  -mode=soak \
  -duration "$DURATION" \
  -workers "$WORKERS" \
  -soak-create-every "$CREATE_EVERY" \
  -sample-interval "$SAMPLE_INTERVAL" \
  -timeout "$TIMEOUT" \
  -idempotency "$IDEMPOTENCY" \
  -deltas "$DELTAS" \
  -delay-ms "$DELAY_MS" \
  -first-delay-ms "$FIRST_DELAY_MS" \
  -cap-mode=ga \
  -max-concurrent-sessions "$MAX_CONCURRENT" \
  -per-client-sessions=0 \
  -per-client-requests=0 \
  -max-rss-growth-mb "$MAX_RSS_GROWTH_MB" \
  -max-db-growth-mb "$MAX_DB_GROWTH_MB" \
  -json-out "$OUT/soak.json" \
  -markdown-out "$OUT/soak-report.md" \
  "${EXTRA_FLAGS[@]}" \
  | tee "$OUT/soak.log"

echo
echo "soak report: $OUT/soak-report.md"
echo "soak JSON:   $OUT/soak.json"
