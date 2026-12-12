#!/usr/bin/env bash
# Example 2: a standalone Go SSE client.
#
# Starts a deterministic mock provider + real agent-runtime, then runs
# examples/sse-client against it. The client parses the SSE stream itself
# (event/data lines, keepalive comments, multi-line data) and prints the
# persisted messages after turn.finished.
#
# Requires: go, curl.
set -euo pipefail

source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../lib/stack.sh"
trap stack_stop EXIT INT TERM
stack_start

cd "$STACK_ROOT"
go run ./examples/sse-client \
  -base "$STACK_BASE" \
  -token "$STACK_TOKEN" \
  -workspace "$STACK_WORKSPACE" \
  "$@"
