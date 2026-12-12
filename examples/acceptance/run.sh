#!/usr/bin/env bash
# One-click P6 acceptance: build the real binary, start a deterministic
# OpenAI-compatible provider, run `serve`, drive API + SSE + audit, inject an
# SSE stream break, reconnect with Last-Event-ID, and write an acceptance
# report.
#
# Requires: go, curl, git. No API key and no network access.
#
# Outputs (default):
#   out/acceptance/acceptance-report.json
#   out/acceptance/acceptance-report.md
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-acceptance.XXXXXX")"
OUT="${ACCEPTANCE_OUT:-$ROOT/out/acceptance}"
AGENT_PORT="${ACCEPTANCE_AGENT_PORT:-17419}"
MOCK_PORT="${ACCEPTANCE_MOCK_PORT:-17420}"
DELAY="${ACCEPTANCE_DELAY:-1500ms}"
SANDBOX="${ACCEPTANCE_SANDBOX:-0}"
SCENARIO="write"
SANDBOX_JSON='{"enabled": false}'
SANDBOX_FLAG=()
if [ "$SANDBOX" = "1" ]; then
  SCENARIO="sandbox"
  SANDBOX_JSON='{
    "enabled": true,
    "max_timeout": "10s",
    "max_output_bytes": 65536,
    "max_open_files": 128,
    "landlock": "auto",
    "command_allowlist": ["ls"],
    "env_allowlist": ["PATH"]
  }'
  SANDBOX_FLAG=(-sandbox)
fi
BIN="$WORK/bin"
DATA="$WORK/data"
WORKSPACE="$WORK/workspace"
CONFIG="$WORK/config.json"
SERVER_PID=""
MOCK_PID=""
TOKEN=""
START_TS=$(date +%s)

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    echo
    echo "acceptance failed; server log:"
    tail -n 100 "$WORK/server.log" 2>/dev/null || true
    echo "mock log:"
    tail -n 40 "$WORK/mock.log" 2>/dev/null || true
  fi
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "$SERVER_PID" ] && wait "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && wait "$MOCK_PID" 2>/dev/null || true
  if [ "${ACCEPTANCE_KEEP:-0}" = "1" ] || [ "$status" -ne 0 ]; then
    echo "acceptance work dir kept at $WORK"
  else
    rm -rf "$WORK"
  fi
  exit "$status"
}
trap cleanup EXIT

stage() {
  printf '\n\033[1m== %s ==\033[0m\n' "$*"
}
die() {
  echo "FAIL: $*" >&2
  exit 1
}

for tool in go curl git; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

mkdir -p "$BIN" "$DATA" "$WORKSPACE" "$OUT"

VERSION="$(cat "$ROOT/VERSION")"
COMMIT="$(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown)"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-X github.com/medivhc/agent-runtime/internal/buildinfo.Version=${VERSION} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.Commit=${COMMIT} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.BuildDate=${BUILD_DATE}"

stage "build release binary + mock provider + acceptance client"
(
  cd "$ROOT"
  go build -trimpath -ldflags "$LDFLAGS" -o "$BIN/agent-runtime" ./cmd/agent-runtime
  go build -o "$BIN/mock-openai" ./examples/demo/mock-openai
  go build -o "$BIN/acceptance-client" ./examples/acceptance/client
)
echo "binary: $BIN/agent-runtime"
echo "report: $OUT/acceptance-report.json"

cat >"$CONFIG" <<JSON
{
  "listen": "127.0.0.1:${AGENT_PORT}",
  "data_dir": "${DATA}",
  "workspace_root": "${WORKSPACE}",
  "provider": {
    "type": "openai",
    "base_url": "http://127.0.0.1:${MOCK_PORT}/v1",
    "model": "demo-model",
    "timeout": "20s",
    "max_retries": 1,
    "retry_backoff": "50ms",
    "retry_max_backoff": "200ms"
  },
  "limits": {
    "max_concurrent_sessions": 4
  },
  "sandbox": ${SANDBOX_JSON}
}
JSON

stage "sandbox capabilities (scenario=$SCENARIO)"
"$BIN/agent-runtime" doctor --config "$CONFIG"

stage "start mock provider (scenario=$SCENARIO, delay=$DELAY)"
"$BIN/mock-openai" -addr "127.0.0.1:${MOCK_PORT}" -scenario "$SCENARIO" -delay "$DELAY" -verbose=false \
  >"$WORK/mock.log" 2>&1 &
MOCK_PID=$!
for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${MOCK_PORT}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
kill -0 "$MOCK_PID" 2>/dev/null || die "mock provider failed to start"

stage "start agent-runtime serve"
"$BIN/agent-runtime" serve --config "$CONFIG" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 100); do
  [ -s "$DATA/api-token" ] && break
  sleep 0.1
done
[ -s "$DATA/api-token" ] || die "server did not create the api token"
TOKEN="$(cat "$DATA/api-token")"
for _ in $(seq 1 100); do
  if curl -fsS -H "Authorization: Bearer $TOKEN" \
    "http://127.0.0.1:${AGENT_PORT}/v1/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
curl -fsS -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:${AGENT_PORT}/v1/healthz" >/dev/null 2>&1 \
  || die "server did not become healthy"

stage "drive API + SSE reconnect + audit"
"$BIN/acceptance-client" \
  -base "http://127.0.0.1:${AGENT_PORT}" \
  -token "$TOKEN" \
  -workspace "$WORKSPACE" \
  -report "$OUT/acceptance-report.json" \
  "${SANDBOX_FLAG[@]}" \
  -timeout 90s

stage "done in $(( $(date +%s) - START_TS ))s"
echo "JSON report:     $OUT/acceptance-report.json"
echo "Markdown report: $OUT/acceptance-report.md"
echo
sed 's/^/  /' "$OUT/acceptance-report.md"
