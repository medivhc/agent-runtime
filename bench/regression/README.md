# bench/regression

External HTTP benchmark for first-token latency and concurrent throughput.

Unlike `bench/loadtest`, this harness does not import `internal/...`: it starts a
real `agent-runtime serve` binary, points its OpenAI-compatible provider at a
local deterministic SSE mock, and drives the public API. The same binary can
therefore benchmark an old baseline and current `main`.

## Quick start

```bash
TRIALS=5 bench/regression/run.sh

# 3 rounds, 5 fresh-process trials per round (P29 refresh)
TRIALS=3 TRIALS_PER_ROUND=5 bench/regression/run.sh
```

`run.sh` builds the current binary, checks out `BASELINE_REF` (default
`d1559c0`, the first release with the streaming turn loop) in a temporary
worktree, and runs baseline/current rounds alternately. Results land in
`$OUT` (default `/tmp/opencode/p8-bench-results`), including `summary.md`.

## Modes

```bash
# Concurrent session creation
bench-regression -bin ./agent-runtime -mode create -sessions 64 -concurrency 16

# One turn per session over SSE; TTFT is submit -> first message.delta
bench-regression -bin ./agent-runtime -mode stream -sessions 32

# Current main with per-client quotas disabled and a 32-worker global cap
bench-regression -bin ./agent-runtime -mode stream -sessions 32 \
  -cap-mode ga -max-concurrent-sessions 32 \
  -per-client-sessions 0 -per-client-requests 0
```

`-cap-mode legacy` writes only pre-P7 config fields (for v0.4.x). `-cap-mode ga`
can add `max_concurrent_sessions`, `max_concurrent_sessions_per_client` and
`max_concurrent_requests_per_client`; both revisions use
`DisallowUnknownFields`, so the profile matters.

## Files

| file | purpose |
|---|---|
| `main.go` | harness, mock provider, server lifecycle, JSON output |
| `run.sh` | build both revisions and run the interleaved case suite |
| `merge.py` | merge per-round single-trial JSON into one aggregate |
| `summarize.py` | render `summary.md` comparison table |

The methodology and measured numbers are documented in
[`docs/benchmarks.md`](../../docs/benchmarks.md).
