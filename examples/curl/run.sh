#!/usr/bin/env bash
# Example 1: drive one agent-runtime session with nothing but curl.
#
# The script starts a deterministic OpenAI-compatible mock provider and a real
# agent-runtime process in a temporary directory, then:
#
#   1. checks health/version
#   2. creates a session (Idempotency-Key)
#   3. subscribes to /events with curl -N before submitting the turn
#   4. submits a turn that writes hello.txt through the write_file tool
#   5. waits for turn.finished, then reads /messages?after_seq=0
#   6. prints usage and verifies the audit hash chain
#
# Requires: go, curl, jq.
set -euo pipefail

source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../lib/stack.sh"
stack_require jq
trap stack_stop EXIT INT TERM
stack_start

BASE="$STACK_BASE"
TOKEN="$STACK_TOKEN"
WS="$STACK_WORKSPACE"
KEY="curl-demo-$(date +%s)-${RANDOM}"
AUTH="Authorization: Bearer ${TOKEN}"

echo
echo "=== 1. health / version ==="
curl -fsS -H "$AUTH" "$BASE/v1/healthz" | jq .
curl -fsS -H "$AUTH" "$BASE/v1/version" | jq .

echo
echo "=== 2. create session ==="
CREATE=$(curl -fsS -X POST "$BASE/v1/sessions" \
  -H "$AUTH" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${KEY}-session" \
  -d "{\"title\":\"curl example\",\"provider\":\"openai\",\"model\":\"demo-model\",\"workspace\":\"$WS\"}")
echo "$CREATE" | jq '{id,status,model,workspace}'
SID=$(echo "$CREATE" | jq -er .id)
if [ -z "$SID" ]; then
  echo "curl example: empty session id" >&2
  exit 1
fi

echo
echo "=== 3. subscribe to SSE before submitting the turn ==="
EVENTS="$STACK_WORK/events.log"
: >"$EVENTS"
# -N disables curl output buffering; --max-time is a safety net only.
curl -sS -N --max-time 60 \
  -H "$AUTH" \
  -H 'Accept: text/event-stream' \
  "$BASE/v1/sessions/$SID/events" >"$EVENTS" 2>"$STACK_WORK/events.err" &
SSE_PID=$!

echo
echo "=== 4. submit turn ==="
TURN=$(curl -fsS -X POST "$BASE/v1/sessions/$SID/turns" \
  -H "$AUTH" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${KEY}-turn" \
  -d '{"input":"请调用 write_file 在工作区写入 hello.txt，然后告诉我结果。"}')
echo "$TURN" | jq .
TID=$(echo "$TURN" | jq -er .turn_id)
if [ -z "$TID" ]; then
  echo "curl example: empty turn id" >&2
  exit 1
fi

# Wait until the server publishes the terminal event for this turn. The demo
# provider finishes in well under a second; 30s is only a safety bound.
FINISHED=0
for _ in $(seq 1 300); do
  if grep -q '^event: turn.finished' "$EVENTS" 2>/dev/null; then
    FINISHED=1
    break
  fi
  sleep 0.1
done

kill "$SSE_PID" 2>/dev/null || true
wait "$SSE_PID" 2>/dev/null || true

if [ "$FINISHED" != "1" ]; then
  echo "curl example: turn $TID did not finish" >&2
  cat "$STACK_WORK/events.err" >&2 || true
  cat "$EVENTS" >&2 || true
  exit 1
fi

echo
echo "=== 5. SSE transcript (curl -N) ==="
cat "$EVENTS"

echo
echo "=== 6. persisted messages (GET /messages?after_seq=0) ==="
curl -fsS -H "$AUTH" "$BASE/v1/sessions/$SID/messages?after_seq=0" |
  jq -r '.messages[] | [.seq, .role, (.tool_call_id // "-"), (.content | gsub("\n"; "\\n"))] | @tsv'

echo
echo "=== 7. session status and usage ==="
curl -fsS -H "$AUTH" "$BASE/v1/sessions/$SID" | jq '{status,usage}'

echo
echo "=== 8. audit chain ==="
curl -fsS -H "$AUTH" "$BASE/v1/audit/verify" | jq .

echo
echo "--- workspace artifact ---"
ls -l "$WS/hello.txt"
cat "$WS/hello.txt"
echo "--- curl example complete ---"
