#!/usr/bin/env bash
# One-click acceptance: build the real binary, start a deterministic
# OpenAI-compatible provider, run `serve`, drive API + SSE + audit, inject an
# SSE stream break, reconnect with Last-Event-ID, and write an acceptance
# report.
#
# P53 adds ACCEPTANCE_CREDENTIALS=1: a local fake nexus vault + protected HTTP
# target exercise credential lease issuance/revocation, header injection,
# scope denial, unknown-credential fail-closed and private-target denial.
#
# P54 always finishes with an offline data-retention/gc phase: after stopping
# serve gracefully, `gc-check` drives the real `agent-runtime gc` CLI in
# dry-run and real modes and verifies session purge/cascade, idempotency
# cleanup, compliance retention and audit hash-chain verification.
#
# P55 adds ACCEPTANCE_MCP=1: a local stdio MCP fixture server
# (`examples/acceptance/mock-mcp`) registered under mcp_servers exercises tool
# registration, text flattening, isError normalization and tool audit events.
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
CRED_VAULT_PORT="${ACCEPTANCE_CRED_VAULT_PORT:-17421}"
CRED_TARGET_PORT="${ACCEPTANCE_CRED_TARGET_PORT:-17422}"
CRED_SECRET="${ACCEPTANCE_CRED_SECRET:-acceptance-credential-secret-7b1e5d9c}"
DELAY="${ACCEPTANCE_DELAY:-1500ms}"
SANDBOX="${ACCEPTANCE_SANDBOX:-0}"
CREDENTIALS="${ACCEPTANCE_CREDENTIALS:-0}"
MCP="${ACCEPTANCE_MCP:-0}"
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
NEXUS_HOME="$WORK/nexus"
CONFIG="$WORK/config.json"
SERVER_PID=""
MOCK_PID=""
MOCK_CRED_PID=""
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
    if [ -f "$WORK/mock-cred.log" ]; then
      echo "mock-cred log:"
      tail -n 40 "$WORK/mock-cred.log" 2>/dev/null || true
    fi
  fi
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
  [ -n "$MOCK_CRED_PID" ] && kill "$MOCK_CRED_PID" 2>/dev/null || true
  [ -n "$SERVER_PID" ] && wait "$SERVER_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && wait "$MOCK_PID" 2>/dev/null || true
  [ -n "$MOCK_CRED_PID" ] && wait "$MOCK_CRED_PID" 2>/dev/null || true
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

if [ "$SANDBOX" = "1" ] && [ "$CREDENTIALS" = "1" ]; then
  die "ACCEPTANCE_SANDBOX=1 and ACCEPTANCE_CREDENTIALS=1 are mutually exclusive (single mock scenario)"
fi
if [ "$MCP" = "1" ] && { [ "$SANDBOX" = "1" ] || [ "$CREDENTIALS" = "1" ]; }; then
  die "ACCEPTANCE_MCP=1 is mutually exclusive with ACCEPTANCE_SANDBOX=1 and ACCEPTANCE_CREDENTIALS=1 (single mock scenario)"
fi

EXTRA_JSON=""
MOCK_CRED_FLAG=()
CRED_CLIENT_FLAG=()
MCP_CLIENT_FLAG=()
if [ "$CREDENTIALS" = "1" ]; then
  SCENARIO="credential"
  MOCK_CRED_FLAG=(
    -vault-addr "127.0.0.1:${CRED_VAULT_PORT}"
    -target-addr "127.0.0.1:${CRED_TARGET_PORT}"
    -vault-home "$NEXUS_HOME"
    -secret "$CRED_SECRET"
  )
  CRED_CLIENT_FLAG=(
    -credential
    -credential-secret "$CRED_SECRET"
    -target-url "http://127.0.0.1:${CRED_TARGET_PORT}"
  )
  EXTRA_JSON=",
  \"credentials\": {
    \"acceptance-api\": {
      \"vault_secret\": \"acceptance/api-token\",
      \"header\": \"Authorization\",
      \"prefix\": \"Bearer \",
      \"ttl\": \"30s\",
      \"allow\": [
        {
          \"tool\": \"http_request\",
          \"hosts\": [\"127.0.0.1\"],
          \"methods\": [\"GET\"],
          \"paths\": [\"/v1/allowed\"]
        }
      ],
      \"allow_ambient\": false,
      \"allow_private_ip\": true
    }
  },
  \"vault\": {
    \"type\": \"nexus\",
    \"nexus_home\": \"${NEXUS_HOME}\",
    \"timeout\": \"2s\"
  }"
fi

if [ "$MCP" = "1" ]; then
  SCENARIO="mcp"
  MCP_CLIENT_FLAG=(-mcp)
  EXTRA_JSON=",
  \"mcp_servers\": {
    \"acceptance\": {
      \"command\": \"${BIN}/mock-mcp\",
      \"timeout\": \"5s\"
    }
  }"
fi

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
  if [ "$CREDENTIALS" = "1" ]; then
    go build -o "$BIN/mock-cred" ./examples/acceptance/mock-cred
  fi
  if [ "$MCP" = "1" ]; then
    go build -o "$BIN/mock-mcp" ./examples/acceptance/mock-mcp
  fi
  go build -o "$BIN/acceptance-client" ./examples/acceptance/client
  go build -o "$BIN/gc-check" ./examples/acceptance/gc-check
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
  "sandbox": ${SANDBOX_JSON}${EXTRA_JSON}
}
JSON

if [ "$CREDENTIALS" = "1" ]; then
  stage "start mock credential vault + target (vault=$CRED_VAULT_PORT target=$CRED_TARGET_PORT)"
  "$BIN/mock-cred" "${MOCK_CRED_FLAG[@]}" >"$WORK/mock-cred.log" 2>&1 &
  MOCK_CRED_PID=$!
  for _ in $(seq 1 100); do
    if [ -s "$NEXUS_HOME/daemon.json" ] &&
      curl -fsS "http://127.0.0.1:${CRED_TARGET_PORT}/healthz" >/dev/null 2>&1; then
      break
    fi
    sleep 0.1
  done
  kill -0 "$MOCK_CRED_PID" 2>/dev/null || die "mock credential vault/target failed to start"
  [ -s "$NEXUS_HOME/daemon.json" ] || die "mock credential vault did not write daemon.json"
  [ -s "$NEXUS_HOME/control-token" ] || die "mock credential vault did not write control-token"
fi

stage "sandbox capabilities (scenario=$SCENARIO)"
"$BIN/agent-runtime" doctor --config "$CONFIG"

stage "start mock provider (scenario=$SCENARIO, delay=$DELAY)"
"$BIN/mock-openai" -addr "127.0.0.1:${MOCK_PORT}" -scenario "$SCENARIO" \
  -target-url "http://127.0.0.1:${CRED_TARGET_PORT}" -delay "$DELAY" -verbose=false \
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
  "${CRED_CLIENT_FLAG[@]}" \
  "${MCP_CLIENT_FLAG[@]}" \
  -defer-summary \
  -timeout 90s

stage "stop serve before offline gc"
kill -TERM "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=""

stage "offline data retention + gc acceptance"
"$BIN/gc-check" \
  -bin "$BIN/agent-runtime" \
  -config "$CONFIG" \
  -data-dir "$DATA" \
  -report "$OUT/acceptance-report.json" \
  -timeout 30s

if [ "$CREDENTIALS" = "1" ]; then
  stage "check credential secret stayed out of logs/report"
  leak_files=(
    "$WORK/server.log"
    "$WORK/mock.log"
    "$WORK/mock-cred.log"
    "$OUT/acceptance-report.json"
    "$OUT/acceptance-report.md"
  )
  leaked="$(grep -a -F -l -- "$CRED_SECRET" "${leak_files[@]}" 2>/dev/null || true)"
  if [ -n "$leaked" ]; then
    die "credential secret leaked into: $(echo "$leaked" | tr '\n' ' ')"
  fi
  echo "credential secret absent from server/mock/vault logs and acceptance report"
fi

stage "done in $(( $(date +%s) - START_TS ))s"
echo "JSON report:     $OUT/acceptance-report.json"
echo "Markdown report: $OUT/acceptance-report.md"
echo
sed 's/^/  /' "$OUT/acceptance-report.md"
