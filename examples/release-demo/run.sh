#!/usr/bin/env bash
# Reproducible v0.8.0 release demo.
#
# Builds a release binary with injected metadata, starts the deterministic mock
# provider and a real `agent-runtime serve`, then exercises the release surface:
#
#   1. build metadata (`version`, `GET /v1/version`, schema_version=3)
#   2. token file permissions and unauthenticated rejection
#   3. multi-client tokens (`default` + `ci`) and session attribution
#   4. a real turn over HTTP + SSE with the write_file tool
#   5. persisted messages, usage accounting and the audit hash chain
#   6. per-client request quota (429) and slot release after SSE disconnect
#   7. token rotation overlap and retirement
#
# Requires: go, curl, jq, git. No API key and no network access.
#
# Usage:
#   bash examples/release-demo/run.sh            # run and print the summary
#   bash examples/release-demo/run.sh --check    # also diff expected output
#
# Environment:
#   RELEASE_DEMO_AGENT_PORT  runtime port (default 17519)
#   RELEASE_DEMO_MOCK_PORT   mock provider port (default 17520)
#   RELEASE_DEMO_OUT         report directory (default out/release-demo)
#   RELEASE_DEMO_KEEP=1      keep the temporary work directory
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CHECK=0
for arg in "$@"; do
  case "$arg" in
    --check) CHECK=1 ;;
    -h|--help)
      sed -n '2,30p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "release-demo: unknown argument $arg" >&2
      exit 2
      ;;
  esac
done

AGENT_PORT="${RELEASE_DEMO_AGENT_PORT:-17519}"
MOCK_PORT="${RELEASE_DEMO_MOCK_PORT:-17520}"
BASE="http://127.0.0.1:${AGENT_PORT}"
OUT="${RELEASE_DEMO_OUT:-$ROOT/out/release-demo}"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-release-demo.XXXXXX")"
BIN="$WORK/bin"
DATA="$WORK/data"
WORKSPACE="$WORK/workspace"
CONFIG="$WORK/config.json"
SUMMARY="$OUT/release-demo-summary.txt"

SERVER_PID=""
MOCK_PID=""
SSE_PID=""
SSE2_PID=""

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    echo
    echo "release-demo failed; server log:" >&2
    tail -n 80 "$WORK/server.log" 2>/dev/null >&2 || true
    echo "mock log:" >&2
    tail -n 30 "$WORK/mock.log" 2>/dev/null >&2 || true
  fi
  [ -n "$SSE_PID" ] && kill "$SSE_PID" 2>/dev/null || true
  [ -n "$SSE2_PID" ] && kill "$SSE2_PID" 2>/dev/null || true
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "$SSE_PID" ] && wait "$SSE_PID" 2>/dev/null || true
  [ -n "$SSE2_PID" ] && wait "$SSE2_PID" 2>/dev/null || true
  [ -n "$SERVER_PID" ] && wait "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && wait "$MOCK_PID" 2>/dev/null || true
  if [ "${RELEASE_DEMO_KEEP:-0}" = "1" ] || [ "$status" -ne 0 ]; then
    echo "release-demo work dir kept at $WORK" >&2
  else
    rm -rf "$WORK"
  fi
  exit "$status"
}
trap cleanup EXIT INT TERM

say() {
  printf '%s\n' "$*" | tee -a "$SUMMARY"
}
stage() {
  say ""
  say "== $* =="
}
pass() {
  say "PASS $*"
}
fail() {
  printf 'FAIL %s\n' "$*" >&2
  exit 1
}
require() {
  local tool
  for tool in "$@"; do
    command -v "$tool" >/dev/null 2>&1 || fail "$tool is required"
  done
}
auth_ci() { printf 'Authorization: Bearer %s' "$CI_TOKEN"; }
auth_default() { printf 'Authorization: Bearer %s' "$DEFAULT_TOKEN"; }

health_code() {
  curl -sS -o "$2" -w '%{http_code}' -H "Authorization: Bearer $1" "$BASE/v1/healthz"
}
wait_code() {
  local token=$1 expected=$2 body=$3 i code
  for i in $(seq 1 100); do
    code=$(health_code "$token" "$body")
    [ "$code" = "$expected" ] && return 0
    sleep 0.05
  done
  fail "token did not reach HTTP $expected (last status $code)"
}
wait_headers() {
  local file=$1 i
  for i in $(seq 1 100); do
    if grep -qE '^HTTP/[0-9.]+ 200' "$file" 2>/dev/null; then
      return 0
    fi
    sleep 0.05
  done
  fail "SSE connection did not become ready"
}

require go curl jq git
mkdir -p "$BIN" "$DATA" "$WORKSPACE" "$OUT" "$WORK/traces"
: >"$SUMMARY"
export AGENT_TRACE_DIR="$WORK/traces"

VERSION="$(cat "$ROOT/VERSION")"
COMMIT="$(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown)"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-X github.com/medivhc/agent-runtime/internal/buildinfo.Version=${VERSION} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.Commit=${COMMIT} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.BuildDate=${BUILD_DATE}"

say "agent-runtime release demo v${VERSION}"

stage "build release binary and mock provider"
(
  cd "$ROOT"
  go build -trimpath -ldflags "$LDFLAGS" -o "$BIN/agent-runtime" ./cmd/agent-runtime
  go build -o "$BIN/mock-openai" ./examples/demo/mock-openai
)
VERSION_LINE="$("$BIN/agent-runtime" version)"
[[ "$VERSION_LINE" == "$VERSION ("*" built "* ]] \
  || fail "unexpected version output: $VERSION_LINE"
pass "version subcommand"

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
    "max_concurrent_sessions": 4,
    "max_concurrent_sessions_per_client": 2,
    "max_concurrent_requests_per_client": 2
  },
  "sandbox": {
    "enabled": false
  }
}
JSON

stage "start stack"
"$BIN/mock-openai" -addr "127.0.0.1:${MOCK_PORT}" -verbose=false \
  >"$WORK/mock.log" 2>&1 &
MOCK_PID=$!
for _ in $(seq 1 100); do
  curl -fsS "http://127.0.0.1:${MOCK_PORT}/healthz" >/dev/null 2>&1 && break
  sleep 0.05
done
kill -0 "$MOCK_PID" 2>/dev/null || fail "mock provider failed to start"

"$BIN/agent-runtime" serve --config "$CONFIG" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!
TOKEN_FILE="$DATA/api-token"
for _ in $(seq 1 120); do
  [ -s "$TOKEN_FILE" ] && break
  sleep 0.05
done
[ -s "$TOKEN_FILE" ] || fail "server did not create the API token"
DEFAULT_TOKEN="$(head -n1 "$TOKEN_FILE")"
wait_code "$DEFAULT_TOKEN" 200 "$WORK/health.json"
pass "server healthy"

MODE="$(stat -c '%a' "$TOKEN_FILE" 2>/dev/null || stat -f '%Lp' "$TOKEN_FILE")"
[ "$MODE" = "600" ] || fail "token file mode is $MODE, want 600"
pass "default token file 0600"

UNAUTH_CODE="$(curl -sS -o "$WORK/unauth.json" -w '%{http_code}' "$BASE/v1/healthz")"
[ "$UNAUTH_CODE" = "401" ] || fail "unauthenticated request returned $UNAUTH_CODE"
pass "unauthenticated request rejected (401)"

curl -fsS -H "$(auth_default)" "$BASE/v1/version" >"$WORK/version.json"
jq -e --arg v "$VERSION" \
  '.version == $v and .schema_version == 3 and (.commit | length > 0) and (.build_date | length > 0)' \
  "$WORK/version.json" >/dev/null || fail "version endpoint mismatch"
pass "version endpoint (schema_version=3)"

stage "multi-client auth"
CI_TOKEN="$("$BIN/agent-runtime" token add --config "$CONFIG" -client ci | tail -n1)"
wait_code "$CI_TOKEN" 200 "$WORK/ci-health.json"
pass "multi-client token accepted (client_id=ci)"

curl -fsS -X POST "$BASE/v1/sessions" \
  -H "$(auth_ci)" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: release-demo-session' \
  -d "{\"title\":\"release demo\",\"provider\":\"openai\",\"model\":\"demo-model\",\"workspace\":\"$WORKSPACE\"}" \
  >"$WORK/session.json"
SID="$(jq -er .id "$WORK/session.json")"
[ "$(jq -r .client_id "$WORK/session.json")" = "ci" ] \
  || fail "session client_id is not ci"
pass "session attributed to ci"

stage "turn + SSE + persistence"
curl -sS -N --max-time 90 -D "$WORK/sse.headers" \
  -H "$(auth_ci)" -H 'Accept: text/event-stream' \
  "$BASE/v1/sessions/$SID/events" >"$WORK/events.log" 2>"$WORK/sse.err" &
SSE_PID=$!
wait_headers "$WORK/sse.headers"

curl -fsS -X POST "$BASE/v1/sessions/$SID/turns" \
  -H "$(auth_ci)" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: release-demo-turn' \
  -d '{"input":"请调用 write_file 在工作区写入 hello.txt，然后告诉我结果。"}' \
  >"$WORK/turn.json"
TID="$(jq -er .turn_id "$WORK/turn.json")"

for _ in $(seq 1 600); do
  grep -q '^event: turn.finished' "$WORK/events.log" 2>/dev/null && break
  sleep 0.05
done
grep -q '^event: turn.finished' "$WORK/events.log" || fail "SSE did not receive turn.finished"
grep -q '^event: message.delta' "$WORK/events.log" || fail "SSE did not receive message.delta"
grep -q '^event: tool.finished' "$WORK/events.log" || fail "SSE did not receive tool.finished"
pass "SSE turn.finished received"

[ -f "$WORKSPACE/hello.txt" ] || fail "write_file did not create hello.txt"
grep -q 'hello from agent-runtime demo' "$WORKSPACE/hello.txt" \
  || fail "hello.txt has unexpected content"
pass "write_file artifact hello.txt"

curl -fsS -H "$(auth_ci)" "$BASE/v1/sessions/$SID/messages?after_seq=0" \
  >"$WORK/messages.json"
jq -e '[.messages[] | select(.role == "assistant" and (.content | length > 0))] | length >= 1' \
  "$WORK/messages.json" >/dev/null || fail "assistant reply was not persisted"
pass "assistant reply persisted"

curl -fsS -H "$(auth_ci)" "$BASE/v1/sessions/$SID" >"$WORK/session-detail.json"
jq -e '.usage.total_tokens > 0' "$WORK/session-detail.json" >/dev/null \
  || fail "usage was not recorded"
pass "usage recorded"

curl -fsS -H "$(auth_default)" "$BASE/v1/audit/verify" >"$WORK/audit.json"
jq -e '.ok == true and .checked > 0' "$WORK/audit.json" >/dev/null \
  || fail "audit chain verification failed"
pass "audit hash chain valid"

stage "per-client request quota"
# The first SSE stream still holds one request slot. Open a second stream for
# the same client to reach the limit of 2, then make a third request.
curl -sS -N --max-time 30 -D "$WORK/sse2.headers" \
  -H "$(auth_ci)" -H 'Accept: text/event-stream' \
  "$BASE/v1/sessions/$SID/events" >"$WORK/events2.log" 2>"$WORK/sse2.err" &
SSE2_PID=$!
wait_headers "$WORK/sse2.headers"

QUOTA_CODE="$(curl -sS -D "$WORK/quota.headers" -o "$WORK/quota.json" -w '%{http_code}' \
  -H "$(auth_ci)" "$BASE/v1/healthz")"
[ "$QUOTA_CODE" = "429" ] || fail "quota request returned $QUOTA_CODE, want 429"
grep -qi '^Retry-After:' "$WORK/quota.headers" || fail "quota response is missing Retry-After"
jq -e '.error.code == "client_quota_exceeded" and .error.retryable == true' \
  "$WORK/quota.json" >/dev/null || fail "unexpected quota error envelope"
pass "client quota 429 client_quota_exceeded"

OTHER_CODE="$(health_code "$DEFAULT_TOKEN" "$WORK/other-health.json")"
[ "$OTHER_CODE" = "200" ] || fail "other client was affected by the quota ($OTHER_CODE)"
pass "other client quota independent"

kill "$SSE2_PID" 2>/dev/null || true
wait "$SSE2_PID" 2>/dev/null || true
SSE2_PID=""
wait_code "$CI_TOKEN" 200 "$WORK/quota-released.json"
pass "quota released after SSE disconnect"

kill "$SSE_PID" 2>/dev/null || true
wait "$SSE_PID" 2>/dev/null || true
SSE_PID=""

stage "token rotation"
ROTATED_1="$("$BIN/agent-runtime" token rotate --config "$CONFIG" -client ci -keep 2 | tail -n1)"
wait_code "$ROTATED_1" 200 "$WORK/rotate1.json"
wait_code "$CI_TOKEN" 200 "$WORK/rotate-old.json"
pass "rotation overlap keeps old token valid"

ROTATED_2="$("$BIN/agent-runtime" token rotate --config "$CONFIG" -client ci -keep 1 | tail -n1)"
wait_code "$ROTATED_2" 200 "$WORK/rotate2.json"
wait_code "$CI_TOKEN" 401 "$WORK/rotate-old-denied.json"
wait_code "$ROTATED_1" 401 "$WORK/rotate-mid-denied.json"
pass "rotation with keep=1 retires old tokens"

stage "report"
REL_OUT="${OUT#"$ROOT"/}"
say "report: ${REL_OUT}/release-demo.json"
pass "release demo report written"
CHECKS="$(grep -c '^PASS ' "$SUMMARY")"
RESULT_LINE="RESULT: PASS (${CHECKS} checks)"
say "$RESULT_LINE"

CHECKS_JSON="$(jq -R -s 'split("\n") | map(select(startswith("PASS ")))' "$SUMMARY")"
jq -n \
  --arg version "$VERSION" \
  --arg commit "$COMMIT" \
  --arg build_date "$BUILD_DATE" \
  --arg session_id "$SID" \
  --arg turn_id "$TID" \
  --arg result "$RESULT_LINE" \
  --argjson checks "$CHECKS_JSON" \
  '{version: $version, commit: $commit, build_date: $build_date,
    schema_version: 3, session_id: $session_id, turn_id: $turn_id,
    checks: $checks, passed: ($checks | length), result: $result}' \
  >"$OUT/release-demo.json"

{
  echo "# agent-runtime v${VERSION} release demo"
  echo
  echo "- commit: \`${COMMIT}\`"
  echo "- build date: \`${BUILD_DATE}\`"
  echo "- schema version: 3"
  echo "- session: \`${SID}\`"
  echo "- turn: \`${TID}\`"
  echo
  echo '```text'
  cat "$SUMMARY"
  echo '```'
} >"$OUT/release-demo.md"

if [ "$CHECK" = "1" ]; then
  EXPECTED="$ROOT/examples/release-demo/expected-output.txt"
  if diff -u "$EXPECTED" "$SUMMARY"; then
    echo "expected output: MATCH"
  else
    echo "expected output: MISMATCH" >&2
    exit 1
  fi
fi
