# Shared local stack for the runnable examples.
#
# Usage:
#   source "$(dirname "${BASH_SOURCE[0]}")/../lib/stack.sh"
#   stack_start
#   trap stack_stop EXIT INT TERM
#
# stack_start builds agent-runtime and the deterministic mock provider, then
# starts both in a temporary directory. It exports:
#
#   STACK_WORK       temporary root (logs, binaries, state files)
#   STACK_DATA       agent-runtime data dir (SQLite + api-token)
#   STACK_WORKSPACE  session workspace
#   STACK_BASE       agent-runtime base URL
#   STACK_TOKEN      bearer token
#
# Override ports with STACK_AGENT_PORT / STACK_MOCK_PORT. Keep the temp
# directory with STACK_KEEP=1. Pass extra mock flags through STACK_MOCK_ARGS,
# for example STACK_MOCK_ARGS="-delay 1s".

STACK_LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STACK_ROOT="$(cd "$STACK_LIB_DIR/../.." && pwd)"

stack_require() {
  local tool
  for tool in "$@"; do
    if ! command -v "$tool" >/dev/null 2>&1; then
      echo "example: $tool is required" >&2
      exit 2
    fi
  done
}

stack_start() {
  stack_require go curl

  STACK_AGENT_PORT="${STACK_AGENT_PORT:-7519}"
  STACK_MOCK_PORT="${STACK_MOCK_PORT:-7520}"
  STACK_WORK="${STACK_WORK:-$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-example.XXXXXX")}"
  STACK_DATA="$STACK_WORK/data"
  STACK_WORKSPACE="$STACK_WORK/workspace"
  STACK_BASE="http://127.0.0.1:${STACK_AGENT_PORT}"
  STACK_BIN="$STACK_WORK/bin"

  mkdir -p "$STACK_BIN" "$STACK_DATA" "$STACK_WORKSPACE" "$STACK_WORK/traces"

  # Keep tracekit output inside the temporary directory instead of ./out.
  export AGENT_TRACE_DIR="$STACK_WORK/traces"

  echo "building agent-runtime and mock provider..."
  (
    cd "$STACK_ROOT"
    go build -o "$STACK_BIN/agent-runtime" ./cmd/agent-runtime
    go build -o "$STACK_BIN/mock-openai" ./examples/demo/mock-openai
  )

  cat >"$STACK_WORK/config.json" <<JSON
{
  "listen": "127.0.0.1:${STACK_AGENT_PORT}",
  "data_dir": "${STACK_DATA}",
  "workspace_root": "${STACK_WORKSPACE}",
  "provider": {
    "type": "openai",
    "base_url": "http://127.0.0.1:${STACK_MOCK_PORT}/v1",
    "model": "demo-model",
    "timeout": "30s",
    "max_retries": 1,
    "retry_backoff": "100ms",
    "retry_max_backoff": "1s"
  },
  "limits": {
    "max_concurrent_sessions": 4
  }
}
JSON

  echo "starting mock provider on 127.0.0.1:${STACK_MOCK_PORT}..."
  # shellcheck disable=SC2086
  "$STACK_BIN/mock-openai" -addr "127.0.0.1:${STACK_MOCK_PORT}" \
    ${STACK_MOCK_ARGS:-} >"$STACK_WORK/mock.log" 2>&1 &
  STACK_MOCK_PID=$!

  local i
  for i in $(seq 1 100); do
    if curl -fsS "http://127.0.0.1:${STACK_MOCK_PORT}/healthz" >/dev/null 2>&1; then
      break
    fi
    if ! kill -0 "$STACK_MOCK_PID" 2>/dev/null; then
      echo "mock provider failed to start; see $STACK_WORK/mock.log" >&2
      exit 1
    fi
    sleep 0.1
  done

  echo "starting agent-runtime on ${STACK_BASE}..."
  "$STACK_BIN/agent-runtime" serve --config "$STACK_WORK/config.json" \
    >"$STACK_WORK/server.log" 2>&1 &
  STACK_SERVER_PID=$!

  local token_file="$STACK_DATA/api-token"
  for i in $(seq 1 120); do
    if [ -s "$token_file" ]; then
      STACK_TOKEN="$(cat "$token_file")"
      if curl -fsS -H "Authorization: Bearer $STACK_TOKEN" \
        "$STACK_BASE/v1/healthz" >/dev/null 2>&1; then
        export STACK_TOKEN
        echo "ready: $STACK_BASE"
        echo "work:  $STACK_WORK"
        return 0
      fi
    fi
    if ! kill -0 "$STACK_SERVER_PID" 2>/dev/null; then
      echo "agent-runtime failed to start:" >&2
      tail -n 40 "$STACK_WORK/server.log" >&2 || true
      exit 1
    fi
    sleep 0.1
  done

  echo "agent-runtime did not become ready:" >&2
  tail -n 40 "$STACK_WORK/server.log" >&2 || true
  exit 1
}

stack_stop() {
  local status=$?
  if [ "$status" -ne 0 ]; then
    echo >&2
    echo "example failed; server log:" >&2
    tail -n 60 "${STACK_WORK:-}/server.log" 2>/dev/null >&2 || true
    echo "mock log:" >&2
    tail -n 30 "${STACK_WORK:-}/mock.log" 2>/dev/null >&2 || true
  fi
  if [ -n "${STACK_SERVER_PID:-}" ]; then
    kill "$STACK_SERVER_PID" 2>/dev/null || true
  fi
  if [ -n "${STACK_MOCK_PID:-}" ]; then
    kill "$STACK_MOCK_PID" 2>/dev/null || true
  fi
  if [ -n "${STACK_SERVER_PID:-}" ]; then
    wait "$STACK_SERVER_PID" 2>/dev/null || true
  fi
  if [ -n "${STACK_MOCK_PID:-}" ]; then
    wait "$STACK_MOCK_PID" 2>/dev/null || true
  fi
  if [ -n "${STACK_WORK:-}" ] && [ "${STACK_KEEP:-0}" != "1" ]; then
    rm -rf "$STACK_WORK"
  elif [ -n "${STACK_WORK:-}" ]; then
    echo "example workspace kept at $STACK_WORK" >&2
  fi
  exit "$status"
}
