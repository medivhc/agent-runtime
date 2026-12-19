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
- `GET /v1/healthz` reachability.

At the end it verifies:

- target turns completed with no worker failures;
- every created session was verified and completed (`POST .../complete`);
- every tool workspace contains the expected `soak.txt` content;
- `GET /v1/audit/verify` returns `ok=true`;
- `SIGTERM` exits cleanly within `-shutdown-timeout`;
- RSS peak, post-warmup RSS growth and max SQLite WAL stay within thresholds.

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
