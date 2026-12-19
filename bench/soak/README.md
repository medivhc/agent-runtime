# bench/soak

Black-box endurance (soak) harness for `agent-runtime`. It starts a real
`agent-runtime serve` binary, points its OpenAI-compatible provider at a local
deterministic SSE mock, and drives concurrent sessions and turns through the
public HTTP API with a fresh SQLite data directory.

Each turn exercises the streaming provider path, a `write_file` tool call,
SQLite persistence and the audit chain (use `-tools=false` for a text-only
workload).

## Quick start

```bash
# bounded smoke via the wrapper script (60 turns, 2 workers, reports in out/soak)
make soak

# direct invocation
go build -o /tmp/agent-runtime ./cmd/agent-runtime
go run ./bench/soak -bin /tmp/agent-runtime -turns 100 -workers 4 \
  -json-out out/soak/soak-report.json -md-out out/soak/soak-report.md
```

`scripts/soak-smoke.sh` builds the binary in a temporary directory and passes
all `SOAK_*` environment variables through; it never touches `~/.agent-runtime`.

## What is sampled and checked

While the workload runs, the harness samples at `-sample-interval`:

- process RSS from `/proc/<pid>/statm` (Linux; on other platforms `rss_supported`
  is false and RSS thresholds are skipped);
- SQLite `agent.db`, `agent.db-wal` and `agent.db-shm` file sizes;
- `GET /v1/healthz` reachability (authenticated health sampling).

At the end it verifies:

- target turns completed with no worker failures;
- the public I2 standard endpoints work without a bearer token: `GET /healthz`
  fields, `GET /version`, `GET /metrics?format=json` summary fields, and
  `GET /api/trace/tail?lines=5` (`text/plain`, valid NDJSON, empty when tracing
  is off), including P51 `Cache-Control: no-store` and
  `X-Content-Type-Options: nosniff`, JSON `405 method_not_allowed` with
  `Allow: GET` on non-GET for all four paths;
- every created session was verified and completed (`POST .../complete`);
- every tool workspace contains the expected `soak.txt` content;
- `GET /v1/audit/verify` returns `ok=true`;
- `SIGTERM` exits cleanly within `-shutdown-timeout`;
- RSS peak, post-warmup RSS growth and max SQLite WAL stay within thresholds.

The JSON report also records `load_avg_start` / `load_avg_end` (`[1m, 5m, 15m]`)
when Linux `/proc/loadavg` is readable, so bounded soak runs carry the same
shared-host load context as `bench/regression` reports. The report checks table
includes `standard_endpoints` for the I2 endpoint verification above.

RSS growth compares the peak after `-warmup` against the last sample at or
after warmup; short runs that finish before warmup fall back to the first
sample as baseline. The report is written as JSON (`schema: 1`) and Markdown,
with a per-sample series under `samples`.

## Flags

| flag | default | purpose |
|---|---|---|
| `-bin` | required | path to the `agent-runtime` binary under test |
| `-duration` | `20s` | soak duration when `-turns=0` |
| `-turns` | `0` (duration mode) | stop after this many completed turns |
| `-turns-per-session` | `10` | complete and recycle a session after N turns |
| `-workers` | `2` | concurrent session workers |
| `-delay` | `20ms` | mock provider delay between stream chunks |
| `-tools` | `true` | include a `write_file` tool call per turn |
| `-sample-interval` | `2s` | RSS/DB/WAL/health sampling cadence |
| `-warmup` | `5s` | RSS baseline is taken after this warmup |
| `-turn-timeout` | `30s` | timeout for one HTTP operation |
| `-max-rss-mb` | `512` | peak RSS limit (0 disables) |
| `-max-rss-growth-mb` | `128` | post-warmup RSS growth limit (0 disables) |
| `-max-wal-mb` | `64` | SQLite WAL size limit (0 disables) |
| `-shutdown-timeout` | `10s` | graceful SIGTERM timeout |
| `-json-out` / `-md-out` | empty | report output paths |
| `-keep` | `false` | keep the temporary data/workspace directory |

## Longer soaks

The 24h observation called out in `docs/product-acceptance.md` is not run in CI;
run it on the target host with a convenient cadence and store the reports:

```bash
SOAK_TURNS=0 SOAK_DURATION=24h SOAK_WORKERS=4 SOAK_SAMPLE_INTERVAL=1m \
SOAK_TURNS_PER_SESSION=20 SOAK_DELAY=20ms SOAK_OUT=out/soak-24h \
  bash scripts/soak-smoke.sh
```

The harness is single-process, single-host and uses the deterministic mock
provider, so it measures runtime resource behavior (memory, SQLite/WAL, audit
chain, graceful shutdown) rather than real model latency or multi-instance
deployments.

## Alternative entry point: `bench/soak/run.sh` (`bench/regression -mode soak`)

This directory also contains `run.sh`, a wrapper around
[`bench/regression`](../regression)'s `-mode soak`. It drives continuous
create + SSE turns in one server process and periodically samples Linux
`/proc/<pid>/status` RSS, `/proc/<pid>/fd` counts and `agent.db`, `agent.db-wal`
and `agent.db-shm`
sizes, verifies `/v1/audit/verify` at the end, and optionally fails on RSS or
total disk growth thresholds. Compared with the Go harness above, it keeps a
per-sample resource series in JSON and does not check completed workspaces or
SIGTERM shutdown, so the two are complementary:

| entry point | recommended role | reports |
|---|---|---|
| `make soak` / `scripts/soak-smoke.sh` → `bench/soak` | default bounded GA smoke and long-run soak (turns, sessions, workspaces, health, audit, RSS/WAL, graceful shutdown) | `out/soak*/soak-report.{json,md}` (`schema: 1`) |
| `bench/soak/run.sh` → `bench/regression -mode soak` | regression-integrated supplement for per-sample RSS/fd/DB/WAL/SHM curves and optional growth thresholds | `$OUT/soak.json` + `$OUT/soak-report.md` |

```bash
# 30s bounded smoke; default OUT is out/soak-regression (ignored by git)
bench/soak/run.sh

# 24h run with disk growth threshold and a 10s sampling cadence
OUT=out/soak-regression-24h DURATION=24h WORKERS=2 DELAY_MS=50 \
  CREATE_EVERY=50 SAMPLE_INTERVAL=10s \
  MAX_RSS_GROWTH_MB=128 MAX_DB_GROWTH_MB=4096 bench/soak/run.sh

# literal soak: reuse one session per worker instead of creating every N turns
OUT=/tmp/soak-regression DURATION=8s WORKERS=4 CREATE_EVERY=0 bench/soak/run.sh
```

Environment variables:

| variable | default | purpose |
|---|---|---|
| `OUT` | `<repo>/out/soak-regression` | output root (`bin/`, `soak.log`, `soak.json`, `soak-report.md`) |
| `DURATION` | `30s` | continuous workload duration (Go duration syntax) |
| `WORKERS` | `4` | concurrent worker loops (each opens SSE + submits a turn) |
| `CREATE_EVERY` | `50` | create a fresh session every N turns; `0` reuses the first session |
| `SAMPLE_INTERVAL` | `1s` | RSS/fd/SQLite sampling cadence |
| `TIMEOUT` | `60s` | per-HTTP-operation timeout |
| `DELTAS` / `DELAY_MS` / `FIRST_DELAY_MS` | `20` / `2` / `10` | mock provider stream size/timing; controls write rate and disk usage |
| `SOAK_IDEMPOTENCY` | `none` | set `unique` to send a unique `Idempotency-Key` per session create |
| `MAX_RSS_GROWTH_MB` / `MAX_DB_GROWTH_MB` | `0` (disabled) | fail when end-minus-start RSS or `agent.db`+WAL+SHM growth exceeds this MiB limit |
| `MAX_CONCURRENT_SESSIONS` | `WORKERS` | GA profile `max_concurrent_sessions` cap |
| `KEEP` | `0` | set `1` to keep the temporary agent data directory |
| `SKIP_BUILD` | `0` | set `1` to reuse binaries already present under `$OUT/bin` |

The wrapper exits nonzero on request errors, audit-chain verification failure,
or an enabled growth threshold breach, after writing both reports. Its
`soak.json` metadata records host/go/build and shared-host `load_avg_start` /
`load_avg_end` (`[1m, 5m, 15m]`) when `/proc/loadavg` is readable. The 24h
command above is only an example sizing: mock turns write SQLite rows at a rate
that depends on `WORKERS`, `DELTAS` and `DELAY_MS`, so estimate disk capacity
before a full-day run.
