#!/usr/bin/env bash
# End-to-end demo for agent-runtime. It builds the binary and a deterministic
# mock OpenAI-compatible provider, then drives one session that writes a file
# through the write_file tool and streams events over SSE.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-demo.XXXXXX")"
AGENT_PORT="${DEMO_AGENT_PORT:-7419}"
MOCK_PORT="${DEMO_MOCK_PORT:-7420}"
SCENARIO="${DEMO_SCENARIO:-write}"
if [ "${DEMO_SANDBOX:-0}" = "1" ]; then
  SCENARIO="sandbox"
fi
WORKSPACE="$WORK/workspace"
DATA="$WORK/data"
BIN="$WORK/bin"
SERVER_PID=""
MOCK_PID=""

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    echo
    echo "demo failed; server log:"
    tail -n 80 "$WORK/server.log" 2>/dev/null || true
    echo "mock log:"
    tail -n 40 "$WORK/mock.log" 2>/dev/null || true
  fi
  if [ -n "$SERVER_PID" ]; then kill "$SERVER_PID" 2>/dev/null || true; fi
  if [ -n "$MOCK_PID" ]; then kill "$MOCK_PID" 2>/dev/null || true; fi
  if [ -n "$SERVER_PID" ]; then wait "$SERVER_PID" 2>/dev/null || true; fi
  if [ -n "$MOCK_PID" ]; then wait "$MOCK_PID" 2>/dev/null || true; fi
  if [ "${DEMO_KEEP:-0}" = "1" ]; then
    echo "demo workspace kept at $WORK"
  else
    rm -rf "$WORK"
  fi
  exit "$status"
}
trap cleanup EXIT INT TERM

for tool in go curl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "demo: $tool is required" >&2
    exit 2
  fi
done

mkdir -p "$BIN" "$DATA" "$WORKSPACE" "$WORK/workspaces"
# Keep trace output inside the demo workspace instead of ./out in the repo.
export AGENT_TRACE_DIR="$WORK/traces"
echo "building binaries..."
(
  cd "$ROOT"
  go build -o "$BIN/agent-runtime" ./cmd/agent-runtime
  go build -o "$BIN/mock-openai" ./examples/demo/mock-openai
  go build -o "$BIN/demo-client" ./examples/demo/client
)

COMMAND_ALLOWLIST='[]'
if [ "$SCENARIO" = "sandbox" ]; then
  COMMAND_ALLOWLIST='["ls"]'
fi

cat >"$WORK/config.json" <<JSON
{
  "listen": "127.0.0.1:${AGENT_PORT}",
  "data_dir": "${DATA}",
  "workspace_root": "${WORK}/workspaces",
  "provider": {
    "type": "openai",
    "base_url": "http://127.0.0.1:${MOCK_PORT}/v1",
    "model": "demo-model",
    "timeout": "20s",
    "max_retries": 2,
    "retry_backoff": "100ms",
    "retry_max_backoff": "1s"
  },
  "limits": {
    "max_concurrent_sessions": 4
  },
  "sandbox": {
    "enabled": true,
    "max_timeout": "10s",
    "max_output_bytes": 65536,
    "max_open_files": 128,
    "landlock": "auto",
    "command_allowlist": ${COMMAND_ALLOWLIST},
    "env_allowlist": ["PATH"]
  }
}
JSON

echo "starting mock provider on 127.0.0.1:${MOCK_PORT}..."
"$BIN/mock-openai" -addr "127.0.0.1:${MOCK_PORT}" \
  -fail-first "${DEMO_FAIL_FIRST:-0}" -scenario "$SCENARIO" >"$WORK/mock.log" 2>&1 &
MOCK_PID=$!
for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${MOCK_PORT}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
if ! kill -0 "$MOCK_PID" 2>/dev/null; then
  echo "mock provider failed to start" >&2
  exit 1
fi

echo "starting agent-runtime on 127.0.0.1:${AGENT_PORT}..."
"$BIN/agent-runtime" serve --config "$WORK/config.json" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!

TOKEN_FILE="$DATA/api-token"
READY=0
for _ in $(seq 1 100); do
  if [ -f "$TOKEN_FILE" ]; then
    TOKEN="$(cat "$TOKEN_FILE")"
    if curl -fsS -H "Authorization: Bearer $TOKEN" \
      "http://127.0.0.1:${AGENT_PORT}/v1/healthz" >/dev/null 2>&1; then
      READY=1
      break
    fi
  fi
  sleep 0.1
done
if [ "$READY" != "1" ]; then
  echo "agent-runtime did not become ready" >&2
  exit 1
fi
TOKEN="$(cat "$TOKEN_FILE")"

echo
echo "=== agent-runtime demo ($SCENARIO) ==="
DEFAULT_INPUT="请调用 write_file 在工作区写入 hello.txt，然后告诉我结果。"
if [ "$SCENARIO" = "sandbox" ]; then
  DEFAULT_INPUT="先写入 hello.txt，然后运行 ls 查看目录，再尝试删除文件并总结。"
fi
"$BIN/demo-client" \
  -base "http://127.0.0.1:${AGENT_PORT}" \
  -token "$TOKEN" \
  -workspace "$WORKSPACE" \
  -input "${DEMO_INPUT:-$DEFAULT_INPUT}"

echo
echo "--- workspace artifact ---"
ls -l "$WORKSPACE/hello.txt"
cat "$WORKSPACE/hello.txt"
echo "--- demo complete ---"
