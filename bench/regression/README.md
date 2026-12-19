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

## Flags

| flag | default | purpose |
|---|---|---|
| `-bin` | required | path to the `agent-runtime` binary under test |
| `-mode` | `stream` | `create` / `idem` / `stream` / `cancel` / `startup` / `dispatch` / `soak` |
| `-sessions` | `8` | create: sessions to create; stream: concurrent sessions |
| `-concurrency` | `0` (= `-sessions`) | create: parallel creators |
| `-deltas` | `20` | mock provider text deltas per turn |
| `-delay-ms` | `2` | mock provider delay between deltas |
| `-first-delay-ms` | `10` | mock provider delay before the first delta |
| `-trials` | `5` | independent trials (soak always runs one) |
| `-cap-mode` | `legacy` | config profile: `legacy` (pre-P7) or `ga` (P7+ cap fields) |
| `-max-concurrent-sessions` | `0` | GA profile: `limits.max_concurrent_sessions` (>0 to set) |
| `-per-client-sessions` | `-1` | GA profile: per-client session cap (`-1` omit, `0` disable) |
| `-per-client-requests` | `-1` | GA profile: per-client request cap (`-1` omit, `0` disable) |
| `-idem-mode` | `same` | idem: `same` or `diff` request body per concurrent caller |
| `-idempotency` | `none` | create: `none` or `unique` (`Idempotency-Key` per request) |
| `-timeout` | `60s` | per-operation timeout |
| `-startup` | `30s` | server startup timeout |
| `-json-out` | empty | write aggregate JSON here |
| `-keep` | `false` | keep temporary data directories |
| `-quiet` | `false` | only print the final summary |
| `-reuse-dir` | empty | reuse one data directory across trials (warm database) |
| `-duration` | `30s` | soak: continuous workload duration |
| `-workers` | `4` | soak: concurrent worker loops |
| `-soak-create-every` | `50` | soak: create a new session every N turns (`0` reuse first) |
| `-sample-interval` | `1s` | soak: RSS/fd/SQLite sampling cadence |
| `-markdown-out` | empty | soak: write Markdown report here |
| `-max-rss-growth-mb` | `0` | soak: fail if RSS growth exceeds this MiB (`0` disables) |
| `-max-db-growth-mb` | `0` | soak: fail if `agent.db`+WAL+SHM growth exceeds this MiB (`0` disables) |

## Wrapper environment

`bench/regression/run.sh`:

| variable | default | purpose |
|---|---|---|
| `OUT` | `/tmp/opencode/p8-bench-results` | output root for binaries, logs, per-round and merged JSON, `summary.md` |
| `TRIALS` | `5` | interleaved baseline/current rounds |
| `TRIALS_PER_ROUND` | `1` | fresh-process trials in each round |
| `BASELINE_REF` | `d1559c0` | baseline revision (v0.4.0 streaming loop) |
| `CURRENT_REF` | `HEAD` | current revision to build |
| `DELTAS` / `DELAY_MS` / `FIRST_DELAY_MS` | `20` / `2` / `10` | deterministic mock provider stream size/timing |
| `SKIP_BUILD` | `0` | set `1` to reuse binaries already under `$OUT` |
| `TRACEKIT_DIR` | `<repo>/../tracekit` or `v0.2.0` clone | source for pre-P24 baselines that still use the sibling `replace` |

`bench/regression/refresh.sh`:

| variable | default | purpose |
|---|---|---|
| `OUT` | `/tmp/opencode/p37-bench` | output root for JSON/logs |
| `SAMPLES` | `20` | total cold-start / dispatch / context samples |
| `BLOCKS` | `4` | interleaved sample blocks for HTTP modes |
| `HTTP_BASELINE_BIN` | empty | optional old binary for same-window A/B startup/dispatch runs |

Each aggregate JSON records `metadata.tool`, `host`, `go`, `go_maxprocs`,
`num_cpu`, `binary`, `started_at`, `finished_at`, and on Linux hosts where
`/proc/loadavg` is readable `load_avg_start` / `load_avg_end` as
`[1m, 5m, 15m]` load averages so shared-host runs carry their own noise context.

## Files

| file | purpose |
|---|---|
| `main.go` | harness, mock provider, server lifecycle, JSON output |
| `soak.go` | `-mode soak` workload, `/proc` + SQLite sampling, verdict and Markdown report |
| `run.sh` | build both revisions and run the interleaved case suite |
| `refresh.sh` | 20-sample cold-start / dispatch / context refresh (§16) |
| `loadavg_test.go` | `/proc/loadavg` metadata parser tests |
| `merge.py` | merge per-round single-trial JSON into one aggregate |
| `summarize.py` | render `summary.md` comparison table |

The methodology and measured numbers are documented in
[`docs/benchmarks.md`](../../docs/benchmarks.md).
