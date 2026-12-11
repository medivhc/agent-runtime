#!/usr/bin/env bash
# Product walkthrough: session -> tool call -> cancel -> crash/recover -> resume.
#
# It starts a deterministic OpenAI-compatible mock provider that delays each
# completion, so a turn is in-flight long enough to cancel and to crash the
# server. Then it drives the real HTTP API against the real engine + SQLite:
#
#   1. create a session and run a turn to completion (tool call writes a file)
#   2. cancel an in-flight turn and prove no tool side effect happened
#   3. kill -9 the server mid-turn, restart it, and observe recovery
#      (running turn -> interrupted, session -> idle)
#   4. submit a new turn on the recovered session and finish successfully
#
# Everything runs locally with no API key and no network. Requires: go, curl, jq.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-lifecycle.XXXXXX")"
AGENT_PORT="${LIFECYCLE_AGENT_PORT:-7419}"
MOCK_PORT="${LIFECYCLE_MOCK_PORT:-7420}"
DELAY="${LIFECYCLE_DELAY:-3s}"
WORKSPACE="$WORK/workspace"
DATA="$WORK/data"
BIN="$WORK/bin/agent-runtime"
MOCK="$WORK/bin/mock-openai"
CONFIG="$WORK/config.json"
SERVER_PID=""
MOCK_PID=""
TOKEN=""
START_TS=$(date +%s)

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    echo
    echo "lifecycle failed; server log:"
    tail -n 80 "$WORK/server.log" 2>/dev/null || true
    echo "mock log:"
    tail -n 40 "$WORK/mock.log" 2>/dev/null || true
  fi
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "$SERVER_PID" ] && wait "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && wait "$MOCK_PID" 2>/dev/null || true
  exit "$status"
}
trap cleanup EXIT

stage() {
  printf '\n\033[1m== %s ==\033[0m\n' "$*"
}
elapsed() {
  echo "   (elapsed: $(( $(date +%s) - START_TS ))s)"
}
die() {
  echo "FAIL: $*" >&2
  exit 1
}

command -v go >/dev/null || die "go not found"
command -v curl >/dev/null || die "curl not found"
command -v jq >/dev/null || die "jq not found (install jq to run this demo)"

stage "build"
mkdir -p "$WORK/bin" "$WORKSPACE" "$DATA"
(cd "$ROOT" && go build -o "$BIN" ./cmd/agent-runtime)
(cd "$ROOT" && go build -o "$MOCK" ./examples/demo/mock-openai)
echo "binary: $BIN"
echo "work:   $WORK"

cat >"$CONFIG" <<JSON
{
  "listen": "127.0.0.1:${AGENT_PORT}",
  "data_dir": "${DATA}",
  "workspace_root": "${WORKSPACE}",
  "provider": {
    "type": "openai",
    "base_url": "http://127.0.0.1:${MOCK_PORT}/v1",
    "model": "demo-model"
  }
}
JSON

BASE="http://127.0.0.1:${AGENT_PORT}"

wait_health() {
  for _ in $(seq 1 100); do
    if curl -fsS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.1
  done
  return 1
}

start_server() {
  "$BIN" serve --config "$CONFIG" >>"$WORK/server.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 1 100); do
    [ -s "$DATA/api-token" ] && break
    sleep 0.1
  done
  [ -s "$DATA/api-token" ] || die "server did not create the api token"
  TOKEN="$(cat "$DATA/api-token")"
  wait_health || die "server did not become healthy"
}

api_get() { curl -fsS -H "Authorization: Bearer $TOKEN" "$BASE$1"; }
api_post() {
  curl -fsS -X POST -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' "$BASE$1" -d "${2:-{\}}"
}
api_post_expect() { # path body want_status
  curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' "$BASE$1" -d "$2"
}

wait_turn_status() { # session id want [timeout-seconds]
  local sid="$1" tid="$2" want="$3" limit="${4:-30}" st
  for _ in $(seq 1 $((limit * 10))); do
    st=$(api_get "/v1/sessions/$sid/turns" | jq -r --arg id "$tid" '.turns[] | select(.id == $id) | .status')
    if [ "$st" = "$want" ]; then
      return 0
    fi
    sleep 0.1
  done
  echo "turn $tid did not reach $want (last: ${st:-missing})" >&2
  return 1
}

wait_session_status() { # session want [timeout-seconds]
  local sid="$1" want="$2" limit="${3:-30}" st
  for _ in $(seq 1 $((limit * 10))); do
    st=$(api_get "/v1/sessions/$sid" | jq -r '.status')
    if [ "$st" = "$want" ]; then
      return 0
    fi
    sleep 0.1
  done
  echo "session $sid did not reach $want (last: ${st:-missing})" >&2
  return 1
}

stage "start mock provider (delay=$DELAY) and server"
"$MOCK" -addr "127.0.0.1:${MOCK_PORT}" -delay "$DELAY" -verbose=false >"$WORK/mock.log" 2>&1 &
MOCK_PID=$!
sleep 0.3
start_server
echo "server:  $BASE"
echo "token:   $DATA/api-token"

stage "1/4 session -> tool call -> completed"
SID=$(api_post /v1/sessions "{
  \"title\": \"lifecycle demo\",
  \"provider\": \"openai\",
  \"model\": \"demo-model\",
  \"workspace\": \"$WORKSPACE\"
}" | jq -r .id)
echo "session: $SID"
T_OK=$(api_post "/v1/sessions/$SID/turns" '{"input":"write hello.txt"}' | jq -r .turn_id)
wait_turn_status "$SID" "$T_OK" completed 30 || die "first turn did not complete"
[ -f "$WORKSPACE/hello.txt" ] || die "tool did not write hello.txt"
echo "turn:    $T_OK completed; hello.txt written:"
sed 's/^/   /' "$WORKSPACE/hello.txt"
rm -f "$WORKSPACE/hello.txt"
elapsed

stage "2/4 cancel an in-flight turn"
T_CANCEL=$(api_post "/v1/sessions/$SID/turns" '{"input":"write hello.txt (cancelled)"}' | jq -r .turn_id)
wait_turn_status "$SID" "$T_CANCEL" running 10 || die "turn never started running"
echo "cancelling $T_CANCEL while running..."
api_post "/v1/sessions/$SID/cancel" '{"reason":"lifecycle demo"}' >/dev/null
wait_turn_status "$SID" "$T_CANCEL" cancelled 10 || die "turn was not cancelled"
[ ! -f "$WORKSPACE/hello.txt" ] || die "cancelled turn still wrote hello.txt"
echo "turn:    $T_CANCEL cancelled; no tool side effect"
elapsed

stage "3/4 crash mid-turn, restart, observe recovery"
T_CRASH=$(api_post "/v1/sessions/$SID/turns" '{"input":"write hello.txt (crash)"}' | jq -r .turn_id)
wait_turn_status "$SID" "$T_CRASH" running 10 || die "crash turn never started running"
echo "kill -9 server while $T_CRASH is running..."
kill -9 "$SERVER_PID"
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=""
echo "restarting server on the same data dir..."
start_server
wait_turn_status "$SID" "$T_CRASH" interrupted 15 || die "recovery did not mark turn interrupted"
wait_session_status "$SID" idle 15 || die "recovery did not restore session to idle"
api_get "/v1/sessions/$SID/turns" | jq -r --arg id "$T_CRASH" \
  '.turns[] | select(.id == $id) | "turn:    \(.id) \(.status) (error_code=\(.error_code // "-"))"'
api_get "/v1/sessions/$SID" | jq -r '"session: \(.id) \(.status)"'
[ ! -f "$WORKSPACE/hello.txt" ] || die "interrupted turn still wrote hello.txt"
elapsed

stage "4/4 resume on the recovered session"
SESSIONS_BEFORE=$(api_get /v1/sessions | jq '.sessions | length')
T_RESUME=$(api_post "/v1/sessions/$SID/turns" '{"input":"write hello.txt (resume)"}' | jq -r .turn_id)
wait_turn_status "$SID" "$T_RESUME" completed 30 || die "resumed turn did not complete"
[ -f "$WORKSPACE/hello.txt" ] || die "resumed turn did not write hello.txt"
SESSIONS_AFTER=$(api_get /v1/sessions | jq '.sessions | length')
[ "$SESSIONS_BEFORE" = "$SESSIONS_AFTER" ] || die "recovery created a new session instead of reusing the old one"
echo "turn:    $T_RESUME completed; same session reused ($SESSIONS_AFTER session)"
echo "hello.txt:"
sed 's/^/   /' "$WORKSPACE/hello.txt"

stage "audit trail (last 10)"
api_get "/v1/sessions/$SID/audit" | jq -r '.events[-10:][] | "\(.action)\t\(.outcome)\t\(.target // "")"'

stage "done in $(( $(date +%s) - START_TS ))s"
echo "replay this transcript with:"
echo "  AGENT_RUNTIME_DATA_DIR=$DATA $BIN replay -session $SID"
