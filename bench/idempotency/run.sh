#!/usr/bin/env bash
# P11 create-throughput and concurrent-idempotency benchmark.
#
# Builds the current tree and drives the public HTTP API with
# bench/regression. Every trial gets a fresh data dir, SQLite database and
# server process.
#
# The create comparison (no key vs a unique key per request) alternates the
# two configurations round by round so a slow minute on the shared host does
# not systematically penalise whichever one ran second.
#
# The idempotency cases fire N concurrent creates sharing one
# Idempotency-Key; sessions_in_db is the ground truth for duplicate side
# effects (the response body alone cannot prove it).
#
# Usage:
#   TRIALS=5 bench/idempotency/run.sh
#   OUT=/tmp/opencode/p11-results TRIALS=3 bench/idempotency/run.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${OUT:-/tmp/opencode/p11-bench-results}
TRIALS=${TRIALS:-5}
ROUNDS="$OUT/rounds"
BIN="$OUT/bin"

if ! command -v go >/dev/null 2>&1; then
  if [ -x /usr/local/go/bin/go ]; then
    export PATH="/usr/local/go/bin:$PATH"
  else
    echo "go not found in PATH" >&2
    exit 1
  fi
fi

mkdir -p "$BIN" "$OUT"
rm -rf "$ROUNDS"
mkdir -p "$ROUNDS"
(cd "$ROOT" && go build -o "$BIN/bench-regression" ./bench/regression)
(cd "$ROOT" && go build -o "$BIN/agent-runtime" ./cmd/agent-runtime)

# Create comparisons keep the global run cap at 8 to match the p7 profile;
# idempotency runs need enough slots for 64 concurrent sessions.
CREATE_CAPS=(-cap-mode=ga -max-concurrent-sessions=8 -per-client-sessions=0 -per-client-requests=0)
RUN_CAPS=(-cap-mode=ga -max-concurrent-sessions=64 -per-client-sessions=0 -per-client-requests=0)

run_case() {
  local name=$1
  shift
  echo "== $name =="
  "$BIN/bench-regression" \
    -bin "$BIN/agent-runtime" \
    -trials "$TRIALS" \
    -json-out "$OUT/$name.json" \
    "$@" | tee "$OUT/$name.log"
  echo
}

# create-c16-none vs create-c16-unique: interleaved, one trial per round.
for r in $(seq 1 "$TRIALS"); do
  for cfg in none unique; do
    extra=()
    [ "$cfg" = "unique" ] && extra=(-idempotency=unique)
    "$BIN/bench-regression" \
      -bin "$BIN/agent-runtime" \
      -mode=create -sessions=64 -concurrency=16 -trials 1 \
      -json-out "$ROUNDS/create-c16-$cfg-r$r.json" \
      "${CREATE_CAPS[@]}" "${extra[@]}" \
      > "$ROUNDS/create-c16-$cfg-r$r.log" 2>&1
  done
done
for cfg in none unique; do
  python3 "$ROOT/bench/regression/merge.py" "$OUT/create-c16-$cfg.json" \
    "$ROUNDS"/create-c16-"$cfg"-r*.json
done
echo "== create-c16-none vs unique (rounds=$TRIALS, interleaved) =="
python3 - "$OUT" <<'PY'
import json, sys
from pathlib import Path
out = Path(sys.argv[1])
for name in ("create-c16-none", "create-c16-unique"):
    d = json.load(open(out / f"{name}.json"))
    thr = d["throughput_per_s"]
    lat = d["metrics_median"]["create_ms"]
    print(f"  {name:20s} creates/s p50={thr['p50']:7.1f} "
          f"(min={thr['min']:.1f} max={thr['max']:.1f})  "
          f"create p50={lat['p50']:.2f} p95={lat['p95']:.2f} ms")
PY
echo

run_case create-c64-none -mode=create -sessions=64 -concurrency=64 "${RUN_CAPS[@]}"

# Concurrent idempotency: same key, same body (ideal: one session) and same
# key, different body (ideal: one 201 + N-1 409, still one session).
run_case idem-same-8 -mode=idem -sessions=8 -concurrency=8 \
  -idem-mode=same "${RUN_CAPS[@]}"
run_case idem-same-32 -mode=idem -sessions=32 -concurrency=32 \
  -idem-mode=same "${RUN_CAPS[@]}"
run_case idem-same-64 -mode=idem -sessions=64 -concurrency=64 \
  -idem-mode=same "${RUN_CAPS[@]}"
run_case idem-diff-32 -mode=idem -sessions=32 -concurrency=32 \
  -idem-mode=diff "${RUN_CAPS[@]}"

python3 "$ROOT/bench/idempotency/summarize.py" "$OUT" | tee "$OUT/summary.md"
