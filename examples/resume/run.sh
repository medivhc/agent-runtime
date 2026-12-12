#!/usr/bin/env bash
# Example 3: resumable turn consumption.
#
# Phase 1 (`-mode start`) creates a session and submits a turn, reads one SSE
# event, then drops the connection and exits. The server keeps running the
# turn. Phase 2 (`-mode resume`) starts a fresh process, restores the session
# from a JSON checkpoint, reconnects to /events, and catches up missed output
# with GET /messages?after_seq=.
#
# Requires: go, curl.
set -euo pipefail

source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../lib/stack.sh"

# Delay each mock completion so the resumed process can reconnect while the
# turn is still running. The example also works without the delay: resume then
# falls back to the durable messages path.
STACK_MOCK_ARGS="-delay 2s"
trap stack_stop EXIT INT TERM
stack_start

cd "$STACK_ROOT"
go build -o "$STACK_BIN/resume" ./examples/resume

STATE="$STACK_WORK/resume-state.json"

echo
echo "=== phase 1: start, stream one event, then drop the connection ==="
"$STACK_BIN/resume" \
  -mode start \
  -state "$STATE" \
  -base "$STACK_BASE" \
  -token "$STACK_TOKEN" \
  -workspace "$STACK_WORKSPACE" \
  -drop-after 1

echo
echo "=== phase 2: resume in a new process ==="
"$STACK_BIN/resume" \
  -mode resume \
  -state "$STATE" \
  -base "$STACK_BASE" \
  -token "$STACK_TOKEN"

echo
echo "=== phase 3: resume again; checkpoint should be stable (0 new messages) ==="
"$STACK_BIN/resume" \
  -mode resume \
  -state "$STATE" \
  -base "$STACK_BASE" \
  -token "$STACK_TOKEN"

echo
echo "--- checkpoint file ---"
cat "$STATE"
echo "--- resume example complete ---"
