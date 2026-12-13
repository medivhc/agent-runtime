#!/usr/bin/env bash
# Refresh the three latency baselines used by docs/benchmarks.md §16:
#
#   cold start   spawn -> /v1/healthz 200 on a fresh data dir (startup_ms)
#   dispatch     POST /turns -> turn.started(status=running) (dispatch_ms)
#   context      session.Manager.Context assembly (BenchmarkManagerContext)
#
# Every metric is sampled SAMPLES times (default 20, in BLOCKS interleaved
# blocks) and reported as the median. HTTP modes start a fresh server process
# and fresh SQLite database per sample; the context mode builds a fresh
# 200-message session per sample.
#
# Usage:
#   bench/regression/refresh.sh
#   SAMPLES=20 OUT=/tmp/opencode/p37-bench bench/regression/refresh.sh
#   HTTP_BASELINE_BIN=/path/to/old-agent-runtime bench/regression/refresh.sh
#
# HTTP_BASELINE_BIN is optional. When set, the startup and dispatch modes run
# against the old binary in the same interleaved blocks, so the comparison sees
# the same host noise as the current binary. Context assembly is measured by a
# Go benchmark; to A/B it, copy internal/session/context_bench_test.go into a
# baseline checkout and run the printed command there (see §14.4/§16.4).
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${OUT:-/tmp/opencode/p37-bench}
SAMPLES=${SAMPLES:-20}
BLOCKS=${BLOCKS:-4}
if [ $((SAMPLES % BLOCKS)) -ne 0 ] || [ "$SAMPLES" -lt "$BLOCKS" ]; then
  BLOCKS=1
fi
PER_BLOCK=$((SAMPLES / BLOCKS))
HTTP_BASELINE_BIN=${HTTP_BASELINE_BIN:-}

if ! command -v go >/dev/null 2>&1; then
  if [ -x /usr/local/go/bin/go ]; then
    export PATH="/usr/local/go/bin:$PATH"
  else
    echo "go not found in PATH" >&2
    exit 1
  fi
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 not found in PATH" >&2
  exit 1
fi

mkdir -p "$OUT"
HARNESS="$OUT/bench-regression"
CUR_BIN="$OUT/agent-runtime-current"

echo "== building harness and current binary =="
(cd "$ROOT" && go build -o "$HARNESS" ./bench/regression)
(cd "$ROOT" && go build -o "$CUR_BIN" ./cmd/agent-runtime)

GA=(-cap-mode=ga -max-concurrent-sessions 8 -per-client-sessions 0 -per-client-requests 0)

# run_block <bin> <mode> <tag> <block> <trials>
run_block() {
  local bin=$1 mode=$2 tag=$3 block=$4 trials=$5
  mkdir -p "$OUT/$tag"
  "$HARNESS" -bin "$bin" -mode "$mode" -trials "$trials" "${GA[@]}" \
    -json-out "$OUT/$tag/$mode-r$block.json" \
    > "$OUT/$tag/$mode-r$block.log" 2>&1
}

# merge_blocks <tag> <mode> <blocks>
merge_blocks() {
  local tag=$1 mode=$2 count=$3
  local inputs=()
  for r in $(seq 1 "$count"); do
    inputs+=("$OUT/$tag/$mode-r$r.json")
  done
  python3 "$ROOT/bench/regression/merge.py" "$OUT/$tag/$mode.json" "${inputs[@]}"
}

# median <dir> <mode> <metric> -> prints p50/min/max/count
median() {
  python3 - "$OUT/$1/$2.json" "$3" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
vals = sorted(tr["metrics"][sys.argv[2]]["min"] for tr in doc["trials"]
              if sys.argv[2] in tr.get("metrics", {}))
if not vals:
    print("0 0 0 0"); raise SystemExit
pos = (50 / 100.0) * (len(vals) - 1)
lo = int(pos); hi = min(lo + 1, len(vals) - 1)
p50 = vals[lo] * (1 - (pos - lo)) + vals[hi] * (pos - lo)
print(f'{p50:.3f} {vals[0]:.3f} {vals[-1]:.3f} {len(vals)}')
PY
}

echo "== HTTP modes: $BLOCKS blocks x $PER_BLOCK samples =="
for mode in startup dispatch; do
  for r in $(seq 1 "$BLOCKS"); do
    if [ -n "$HTTP_BASELINE_BIN" ] && [ $((r % 2)) -eq 0 ]; then
      run_block "$HTTP_BASELINE_BIN" "$mode" baseline "$r" "$PER_BLOCK"
      run_block "$CUR_BIN" "$mode" current "$r" "$PER_BLOCK"
    else
      run_block "$CUR_BIN" "$mode" current "$r" "$PER_BLOCK"
      if [ -n "$HTTP_BASELINE_BIN" ]; then
        run_block "$HTTP_BASELINE_BIN" "$mode" baseline "$r" "$PER_BLOCK"
      fi
    fi
  done
  merge_blocks current "$mode" "$BLOCKS"
  if [ -n "$HTTP_BASELINE_BIN" ]; then
    merge_blocks baseline "$mode" "$BLOCKS"
  fi
done

echo "== context assembly: $SAMPLES single-shot samples =="
CONTEXT_LOG="$OUT/context.log"
: > "$CONTEXT_LOG"
for r in $(seq 1 "$BLOCKS"); do
  (cd "$ROOT" && go test -run '^$' -bench '^BenchmarkManagerContext$' \
    -benchtime=1x -count="$PER_BLOCK" ./internal/session) >> "$CONTEXT_LOG"
done

python3 - "$OUT/context.json" "$CONTEXT_LOG" <<'PY'
import json, re, sys
vals = [float(m.group(1)) for m in
        (re.search(r'([0-9.]+)\s+ns/op', line) for line in open(sys.argv[2]))
        if m]
vals.sort()
def pct(p):
    if not vals:
        return 0.0
    pos = (p / 100.0) * (len(vals) - 1)
    lo = int(pos); hi = min(lo + 1, len(vals) - 1)
    return vals[lo] * (1 - (pos - lo)) + vals[hi] * (pos - lo)
out = {"count": len(vals), "p50": pct(50), "min": vals[0] if vals else 0,
       "max": vals[-1] if vals else 0}
json.dump(out, open(sys.argv[1], "w"), indent=2)
print(f'context_ms p50={out["p50"]/1e6:.3f} min={out["min"]/1e6:.3f} max={out["max"]/1e6:.3f} n={out["count"]}')
PY

echo
printf '| metric | current p50 | min | max | n |\n|---|---:|---:|---:|---:|\n'
for spec in "cold_start:startup:startup_ms" "dispatch:dispatch:dispatch_ms"; do
  IFS=: read -r label mode metric <<<"$spec"
  read -r p50 min max n <<<"$(median current "$mode" "$metric")"
  printf '| %s | %s ms | %s | %s | %s |\n' "$label" "$p50" "$min" "$max" "$n"
done
python3 - "$OUT/context.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print(f'| context_assembly | {s["p50"]/1e6:.3f} ms | {s["min"]/1e6:.3f} | {s["max"]/1e6:.3f} | {s["count"]} |')
PY

if [ -n "$HTTP_BASELINE_BIN" ]; then
  echo
  echo "baseline binary: $HTTP_BASELINE_BIN"
  for spec in "cold_start:startup:startup_ms" "dispatch:dispatch:dispatch_ms"; do
    IFS=: read -r label mode metric <<<"$spec"
    read -r p50 min max n <<<"$(median baseline "$mode" "$metric")"
    echo "baseline $label: p50=$p50 ms min=$min max=$max n=$n"
  done
fi

echo
echo "wrote JSON/logs to $OUT"
echo "context A/B: copy internal/session/context_bench_test.go into the baseline checkout, then run"
echo "  (cd <baseline> && go test -run '^$' -bench '^BenchmarkManagerContext\$' -benchtime=1x -count=$SAMPLES ./internal/session)"
