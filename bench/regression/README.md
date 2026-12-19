# bench/regression

External HTTP benchmark for first-token latency, concurrent throughput,
startup, cancellation and turn-dispatch latency.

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

# Cold start: spawn -> /v1/healthz 200 on a fresh data dir
bench-regression -bin ./agent-runtime -mode startup -trials 20

# Turn dispatch: POST /turns -> turn.started(status=running)
bench-regression -bin ./agent-runtime -mode dispatch -trials 20

# Regression-integrated soak: continuous create + SSE turns, periodic RSS/fd/
# SQLite sampling. The canonical bounded GA smoke is `make soak`; see
# bench/soak/README.md for both entry points and their trade-offs.
bench-regression -bin ./agent-runtime -mode soak -duration 30s -workers 4 \
  -cap-mode ga -max-concurrent-sessions 4 -per-client-sessions 0 -per-client-requests 0 \
  -json-out /tmp/soak.json -markdown-out /tmp/soak-report.md
```

`refresh.sh` runs the three P37 latency baselines (cold start, dispatch and
context assembly) with 20 single-shot samples each and prints the medians:

```bash
bench/regression/refresh.sh
HTTP_BASELINE_BIN=/tmp/old-agent-runtime bench/regression/refresh.sh
```

`-cap-mode legacy` writes only pre-P7 config fields (for v0.4.x). `-cap-mode ga`
can add `max_concurrent_sessions`, `max_concurrent_sessions_per_client` and
`max_concurrent_requests_per_client`; both revisions use
`DisallowUnknownFields`, so the profile matters.

## Files

| file | purpose |
|---|---|
| `main.go` | harness, mock provider, server lifecycle, JSON output |
| `soak.go` | `-mode soak` workload, `/proc` + SQLite sampling, verdict and Markdown report |
| `run.sh` | build both revisions and run the interleaved case suite |
| `refresh.sh` | 20-sample cold-start / dispatch / context refresh (§16) |
| `merge.py` | merge per-round single-trial JSON into one aggregate |
| `summarize.py` | render `summary.md` comparison table |

The methodology and measured numbers are documented in
[`docs/benchmarks.md`](../../docs/benchmarks.md).
