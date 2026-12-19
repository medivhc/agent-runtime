#!/usr/bin/env bash
# Bounded endurance (soak) smoke for agent-runtime.
#
# Builds the real binary, starts it against a deterministic local OpenAI SSE
# mock with a fresh SQLite data directory, and drives concurrent sessions/turns
# through the public HTTP API. The harness samples process RSS (Linux /proc),
# SQLite DB/WAL/SHM sizes and /v1/healthz, then checks audit hash-chain
# verification, workspace tool outputs and graceful SIGTERM shutdown.
#
# Defaults finish in a few seconds (60 turns, 2 workers). Set SOAK_TURNS=0 to
# run for SOAK_DURATION instead, e.g. a longer soak:
#   SOAK_TURNS=0 SOAK_DURATION=1h SOAK_WORKERS=4 SOAK_SAMPLE_INTERVAL=30s \
#     bash scripts/soak-smoke.sh
#
# Reports are written to $SOAK_OUT (default out/soak, ignored by git).

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-soak.XXXXXX")"
BIN="$WORK/agent-runtime"
OUT="${SOAK_OUT:-$ROOT/out/soak}"

cleanup() {
  status=$?
  if [ "$status" -ne 0 ] || [ "${SOAK_KEEP:-0}" = "1" ]; then
    echo "soak work dir kept at $WORK" >&2
  else
    rm -rf "$WORK"
  fi
  exit "$status"
}
trap cleanup EXIT

command -v go >/dev/null || { echo "FAIL: go not found" >&2; exit 1; }

mkdir -p "$WORK" "$OUT"
(cd "$ROOT" && go build -o "$BIN" ./cmd/agent-runtime)

args=(
  -bin "$BIN"
  -duration "${SOAK_DURATION:-15s}"
  -turns "${SOAK_TURNS:-60}"
  -turns-per-session "${SOAK_TURNS_PER_SESSION:-5}"
  -workers "${SOAK_WORKERS:-2}"
  -delay "${SOAK_DELAY:-5ms}"
  -sample-interval "${SOAK_SAMPLE_INTERVAL:-500ms}"
  -warmup "${SOAK_WARMUP:-1s}"
  -turn-timeout "${SOAK_TURN_TIMEOUT:-30s}"
  -max-rss-mb "${SOAK_MAX_RSS_MB:-512}"
  -max-rss-growth-mb "${SOAK_MAX_RSS_GROWTH_MB:-128}"
  -max-wal-mb "${SOAK_MAX_WAL_MB:-64}"
  -shutdown-timeout "${SOAK_SHUTDOWN_TIMEOUT:-10s}"
  -json-out "$OUT/soak-report.json"
  -md-out "$OUT/soak-report.md"
)
if [ "${SOAK_TOOLS:-1}" = "0" ]; then
  args+=(-tools=false)
fi
if [ "${SOAK_KEEP:-0}" = "1" ]; then
  args+=(-keep)
fi

(cd "$ROOT" && go run ./bench/soak "${args[@]}")
echo "soak smoke: PASS (reports: $OUT/soak-report.{json,md})"
