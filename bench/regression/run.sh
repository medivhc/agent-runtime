#!/usr/bin/env bash
# Reproducible first-token / concurrency regression benchmark.
#
# Builds two server binaries from the same repository:
#   baseline  BASELINE_REF (default d1559c0 = v0.4.0, first release with the
#             streaming turn loop; the literal v0.1.0 skeleton has no HTTP
#             server and cannot be measured)
#   current   CURRENT_REF  (default HEAD)
#
# then drives each through the public HTTP API with bench/regression.
#
# Usage:
#   TRIALS=5 bench/regression/run.sh
#   OUT=/tmp/opencode/p8-results TRIALS=3 bench/regression/run.sh
#   TRIALS=3 TRIALS_PER_ROUND=5 bench/regression/run.sh
#   SKIP_BUILD=1 OUT=... bench/regression/run.sh   # reuse existing binaries
#
# TRIALS is the number of interleaved rounds; TRIALS_PER_ROUND is the number of
# fresh-process trials inside each round (default 1, matching P8). A 3x5 refresh
# uses TRIALS=3 TRIALS_PER_ROUND=5.
#
# The mock provider adds first_delay_ms before the first token and delay_ms
# between the following tokens, so TTFT includes a fixed, identical model
# think time for both revisions. Differences therefore reflect runtime
# overhead, not mock timing.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${OUT:-/tmp/opencode/p8-bench-results}
TRIALS=${TRIALS:-5}
TRIALS_PER_ROUND=${TRIALS_PER_ROUND:-1}
BASELINE_REF=${BASELINE_REF:-d1559c0}
CURRENT_REF=${CURRENT_REF:-HEAD}
DELTAS=${DELTAS:-20}
DELAY_MS=${DELAY_MS:-2}
FIRST_DELAY_MS=${FIRST_DELAY_MS:-10}

if ! command -v go >/dev/null 2>&1; then
  if [ -x /usr/local/go/bin/go ]; then
    export PATH="/usr/local/go/bin:$PATH"
  else
    echo "go not found in PATH" >&2
    exit 1
  fi
fi

mkdir -p "$OUT"
HARNESS="$OUT/bench-regression"
BASE_BIN="$OUT/agent-runtime-baseline"
CUR_BIN="$OUT/agent-runtime-current"

if [ "${SKIP_BUILD:-0}" != "1" ]; then
  echo "== building harness =="
  (cd "$ROOT" && go build -o "$HARNESS" ./bench/regression)

  echo "== building current ($CURRENT_REF) =="
  (cd "$ROOT" && git rev-parse --short "$CURRENT_REF")
  (cd "$ROOT" && go build -o "$CUR_BIN" ./cmd/agent-runtime)

  echo "== building baseline ($BASELINE_REF) =="
  # Baseline revisions before p24 still use
  # `replace medivhc/tracekit => ../tracekit`, so their temporary worktree
  # needs a sibling tracekit. Current revisions resolve the pinned GitHub
  # module and ignore this directory. Keep build inputs under OUT: prefer a
  # sibling checkout or TRACEKIT_DIR, otherwise clone the pinned tag.
  BUILD="$OUT/build"
  SRC="$BUILD/agent-runtime"
  TRACEKIT_SRC=${TRACEKIT_DIR:-$(cd "$ROOT/.." && pwd)/tracekit}
  mkdir -p "$BUILD"
  if [ ! -e "$BUILD/tracekit" ]; then
    if [ -d "$TRACEKIT_SRC" ]; then
      ln -s "$TRACEKIT_SRC" "$BUILD/tracekit"
    else
      echo "no tracekit checkout at $TRACEKIT_SRC; cloning v0.2.0"
      git clone --quiet --depth 1 --branch v0.2.0 \
        https://github.com/medivhc/tracekit.git "$BUILD/tracekit"
    fi
  fi
  git -C "$ROOT" worktree remove --force "$SRC" >/dev/null 2>&1 || true
  rm -rf "$SRC"
  git -C "$ROOT" worktree add --detach "$SRC" "$BASELINE_REF" >/dev/null
  (cd "$SRC" && go build -o "$BASE_BIN" ./cmd/agent-runtime)
  git -C "$ROOT" worktree remove --force "$SRC" >/dev/null
fi

# current uses the p7+ config profile. Per-client caps are disabled so the
# comparison measures the runtime itself; the shipped defaults are reported
# separately in docs/benchmarks.md.
GA8=(-cap-mode=ga -max-concurrent-sessions=8 -per-client-sessions=0 -per-client-requests=0)
GA32=(-cap-mode=ga -max-concurrent-sessions=32 -per-client-sessions=0 -per-client-requests=0)
SHIPPED=(-cap-mode=ga -max-concurrent-sessions=8 -per-client-sessions=4 -per-client-requests=16)

# run_round <revision> <name> <round> <extra args...>
run_round() {
  local rev=$1 name=$2 round=$3
  shift 3
  local bin
  case "$rev" in
    baseline) bin="$BASE_BIN" ;;
    current) bin="$CUR_BIN" ;;
    *) echo "unknown revision $rev" >&2; exit 1 ;;
  esac
  mkdir -p "$OUT/$rev"
  "$HARNESS" -bin "$bin" -trials "$TRIALS_PER_ROUND" \
    -deltas "$DELTAS" -delay-ms "$DELAY_MS" -first-delay-ms "$FIRST_DELAY_MS" \
    -json-out "$OUT/$rev/$name-r$round.json" "$@" \
    > "$OUT/$rev/$name-r$round.log" 2>&1
}

merge_case() {
  local name=$1
  python3 "$ROOT/bench/regression/merge.py" "$OUT/baseline/$name.json" \
    "$OUT"/baseline/"$name"-r*.json
  python3 "$ROOT/bench/regression/merge.py" "$OUT/current/$name.json" \
    "$OUT"/current/"$name"-r*.json
}

# Interleave baseline and current round by round so a slow minute on the shared
# host does not systematically penalise whichever revision ran second.
echo "== create-64 (rounds=$TRIALS) =="
for r in $(seq 1 "$TRIALS"); do
  run_round baseline create-64 "$r" -mode=create -sessions=64 -concurrency=16
  run_round current  create-64 "$r" -mode=create -sessions=64 -concurrency=16 "${GA8[@]}"
done
merge_case create-64

echo "== stream-1 (rounds=$TRIALS) =="
for r in $(seq 1 "$TRIALS"); do
  run_round baseline stream-1 "$r" -mode=stream -sessions=1
  run_round current  stream-1 "$r" -mode=stream -sessions=1 "${GA8[@]}"
done
merge_case stream-1

echo "== stream-8 (rounds=$TRIALS) =="
for r in $(seq 1 "$TRIALS"); do
  run_round baseline stream-8 "$r" -mode=stream -sessions=8
  run_round current  stream-8 "$r" -mode=stream -sessions=8 "${GA8[@]}"
done
merge_case stream-8

# 32 sessions: baseline is uncapped; current global worker cap is raised to 32
# so both run all turns at once.
echo "== stream-32 (rounds=$TRIALS) =="
for r in $(seq 1 "$TRIALS"); do
  run_round baseline stream-32 "$r" -mode=stream -sessions=32
  run_round current  stream-32 "$r" -mode=stream -sessions=32 "${GA32[@]}"
done
merge_case stream-32

# Shipped p7 policy: global cap 8 plus per-client caps 4 sessions / 16 requests.
# Eight sessions fit the request cap, but the per-client session cap lets only
# four turns run at once. This is the default single-client experience, not a
# like-for-like runtime comparison, so it lives outside the main table.
echo "== stream-8-shipped-default (rounds=$TRIALS) =="
for r in $(seq 1 "$TRIALS"); do
  run_round current stream-8-shipped-default "$r" -mode=stream -sessions=8 "${SHIPPED[@]}"
done
python3 "$ROOT/bench/regression/merge.py" "$OUT/current/stream-8-shipped-default.json" \
  "$OUT"/current/stream-8-shipped-default-r*.json

echo
echo "wrote JSON/logs to $OUT"
if [ -f "$ROOT/bench/regression/summarize.py" ]; then
  python3 "$ROOT/bench/regression/summarize.py" "$OUT" | tee "$OUT/summary.md"
fi
