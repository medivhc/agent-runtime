#!/usr/bin/env bash
# Verify the README quickstart against the real install path:
#   go build -o agent-runtime ./cmd/agent-runtime
#   agent-runtime version
#   agent-runtime doctor
#
# The check uses a temporary data directory, so it never touches ~/.agent-runtime.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agent-runtime-quickstart.XXXXXX")"
BIN="$WORK/agent-runtime"
DATA="$WORK/data"
WORKSPACES="$WORK/workspaces"

cleanup() {
  status=$?
  if [ "${QUICKSTART_KEEP:-0}" = "1" ]; then
    echo "quickstart work dir kept at $WORK"
  else
    rm -rf "$WORK"
  fi
  exit "$status"
}
trap cleanup EXIT

stage() {
  printf '\n\033[1m== %s ==\033[0m\n' "$*"
}

stage "1/4 build (README path)"
(
  cd "$ROOT"
  go build -o "$BIN" ./cmd/agent-runtime
)
echo "binary: $BIN"

stage "2/4 version"
"$BIN" version

stage "3/4 doctor"
AGENT_RUNTIME_DATA_DIR="$DATA" \
AGENT_RUNTIME_WORKSPACE_ROOT="$WORKSPACES" \
AGENT_RUNTIME_SANDBOX_ENABLED=false \
  "$BIN" doctor

stage "4/4 verify state created by doctor"
[ -f "$DATA/agent.db" ] || { echo "FAIL: doctor did not create agent.db" >&2; exit 1; }
[ -s "$DATA/api-token" ] || { echo "FAIL: doctor did not create api-token" >&2; exit 1; }
mode=$(stat -c '%a' "$DATA/api-token")
[ "$mode" = "600" ] || { echo "FAIL: api-token mode = $mode, want 600" >&2; exit 1; }
echo "database:  $DATA/agent.db"
echo "api token: $DATA/api-token (mode $mode)"
echo
echo "quickstart: PASS"
