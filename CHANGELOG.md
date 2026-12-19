# Changelog

All notable changes to agent-runtime are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[semantic versioning](https://semver.org/). Release metadata (version, commit,
build date) is injected at link time; see [`docs/release.md`](docs/release.md).

## [Unreleased]

### Added

- P59 MCP-roots acceptance/docs alignment: `examples/acceptance/mock-mcp` now
  records client `roots` capability advertisement during `initialize` and sends
  a server-initiated `roots/list` request after `notifications/initialized`,
  exposing the response through the new `roots` tool (`mcp_acceptance_roots`).
  The `mcp` mock-provider scenario calls `mcp_acceptance_roots` after the
  list_changed catalog swap; the acceptance client adds `mcp.roots_list`
  (checks `listChanged=false`, single `workspace` file root equal to
  `workspace_root`, surviving catalog refresh) and extends `mcp.audit` to
  9 MCP tools. MCP mode grows from 33 to 34 checks; current counts are default 24/24,
  sandbox 27/27, credential mode 30/30, MCP mode 34/34. Added
  `TestMCPRootsDocsAndAcceptance`, synced README/product/GA/benchmark docs, and
  refreshed soak (12/12) plus 20-sample benchmark evidence on `ce8d46b`
  (docs/benchmarks.md §31, docs/product-acceptance.md §19). No runtime changes.
- P58 MCP client roots capability: `mcp.ServerConfig` gained validated `Roots`
  and `Connect` now advertises `roots` (`listChanged=false`) when roots are
  configured, answering server-initiated `roots/list` requests while returning
  method-not-found without roots. Added `mcp.FileRoot` to build escaped absolute
  `file://` URIs plus URI/control-character/duplicate validation and defensive
  copies via `Client.Roots`/`SupportsRoots`. `serve`/`run` pass `workspace_root`
  as the single `workspace` root to every MCP server. Added helper-process tests
  for capability advertisement, roots/list responses and gating, FileRoot,
  config normalization/validation, and command wiring; updated README, config,
  and design docs.
- P58 MCP-list_changed acceptance/docs alignment: `examples/acceptance/mock-mcp`
  now starts with tools `ping`/`fail`/`mutate`; calling `mcp_acceptance_mutate`
  emits `notifications/tools/list_changed` and swaps `tools/list` to `ping` plus
  the new `fresh` tool (removing `fail`/`mutate`) once the refreshed list is
  served. The `mcp` mock-provider scenario then calls `mcp_acceptance_fresh`
  (`fresh ok`), retries the removed `mcp_acceptance_mutate` (rejected with
  `unknown_tool` / `not registered`) and checks `mcp_acceptance_list_resources`
  still preserves helpers. Added `mcp.list_changed` and `mcp.catalog_replace`
  checks and extended `mcp.audit` to all 8 MCP tools (mutate finishes `ok` then
  `error`). MCP mode grows from 31 to 33 checks; current counts are default
  24/24, sandbox 27/27, credential mode 30/30, MCP mode 33/33. Added
  `TestMCPListChangedDocsAndAcceptance`, synced acceptance/GA/product/benchmark
  docs and refreshed soak (12/12) plus 20-sample benchmark evidence on `f36f3f8`
  (docs/benchmarks.md §29, docs/product-acceptance.md §18). No runtime changes.
- P57 MCP-prompts acceptance/docs alignment: `examples/acceptance/mock-mcp` now
  advertises `tools` + `resources` + `prompts`, implementing `prompts/list`
  (`review` prompt with required `path`/optional `tone` arguments and a `media`
  prompt) and `prompts/get` (parameter substitution for `review`; text plus
  `image/png` `iVBORw0KGgo=` and embedded `acceptance://greeting/blob` base64
  `AAECAw==` content for `media`). The `mcp` mock-provider scenario calls the
  registered helper tools `mcp_acceptance_list_prompts` and
  `mcp_acceptance_get_prompt` (review and media), appending `mcp.prompts_list`
  and `mcp.prompt_get` checks and extending `mcp.audit` to all 6 MCP tools
  (ping/helpers `ok`, fail `error`). MCP mode grows from 29 to 31 checks; current
  counts are default 24/24, sandbox 27/27, credential mode 30/30, MCP mode 31/31.
  Added `TestMCPPromptsDocsAndAcceptance`, synced acceptance/GA/product/benchmark
  docs and refreshed soak (12/12) plus 20-sample benchmark evidence on `37119e1`
  (docs/benchmarks.md §28, docs/product-acceptance.md §17). No runtime changes.
- P56 MCP-resources acceptance/docs alignment: `examples/acceptance/mock-mcp` now
  advertises `tools` + `resources`, implementing `resources/list`,
  `resources/templates/list` and `resources/read` (text `hello resource` plus
  base64 blob `AAECAw==`). The `mcp` mock-provider scenario calls the registered
  helper tools `mcp_acceptance_list_resources` and
  `mcp_acceptance_read_resource` (URI `acceptance://greeting`), appending
  `mcp.resources_list` and
  `mcp.resource_read` checks and extending `mcp.audit` to all 4 MCP tools
  (ping/helpers `ok`, fail `error`). MCP mode grows from 27 to 29 checks; current
  counts are default 24/24, sandbox 27/27, credential mode 30/30, MCP mode 29/29.
  Added `TestMCPResourcesDocsAndAcceptance`, synced acceptance/GA/product/benchmark
  docs and refreshed soak (12/12) plus 20-sample benchmark evidence on `915065c`
  (docs/benchmarks.md §27, docs/product-acceptance.md §16). No runtime changes.
- P55 MCP-adapter acceptance/docs alignment: `examples/acceptance` gained an
  `ACCEPTANCE_MCP=1` mode backed by a local stdio MCP fixture
  (`examples/acceptance/mock-mcp` implementing `initialize`, `tools/list` and
  `tools/call` for `ping` and a remote `fail`) and a `mcp` mock-provider scenario.
  The mode registers the fixture via `mcp_servers.acceptance` and appends 3 checks
  (`mcp.tool_call`, `mcp.error`, `mcp.audit`) covering tool registration,
  argument validation/text flattening (`pong:hello-mcp`), `isError` normalization
  (`remote boom`, audit outcome `error`) and `tool.start`/`tool.finish` audit
  events. Reports gain an `mcp` flag / `MCP adapter` Markdown row preserved by
  `gc-check`. Current acceptance counts: default 24/24, sandbox 27/27, credential
  mode 30/30, MCP mode 27/27. Added `TestMCPDocsAndAcceptance`, synced
  acceptance/GA/product/benchmark docs and refreshed soak (12/12) plus 20-sample
  benchmark evidence on `c8a8f46` (docs/benchmarks.md §26,
  docs/product-acceptance.md §15). No runtime changes.
- P54 data-retention/gc acceptance/docs alignment: `examples/acceptance` now always
  runs an offline `gc` phase after gracefully stopping `serve`. A new
  `examples/acceptance/gc-check` helper drives the real `agent-runtime gc --config`
  CLI in `--dry-run --json` and real modes against the acceptance SQLite database,
  seeding an aged session, a recent protected session, expired complete/pending
  idempotency keys, a fresh key and a credential lease. It appends 5 checks
  (`gc.dry_run`, `gc.session_purge`, `gc.idempotency`, `gc.compliance_retention`,
  `gc.audit_chain`) covering read-only dry-run, cascade purge of the 5 child tables,
  protected-session retention, idempotency cleanup, permanent retention of
  `audit_events`/`credential_leases` with `session.delete`/`gc.run` details, and
  post-gc audit hash-chain verification. Current acceptance counts are default
  24/24, sandbox 27/27, credential mode 30/30. Added
  `TestDataRetentionGCDocsAndAcceptance`, synced acceptance/recovery/GA/product docs
  and refreshed soak (12/12) plus 20-sample benchmark evidence on `051c2fc`
  (docs/benchmarks.md §25, docs/product-acceptance.md §14). No runtime changes.
- P53 credential-proxy acceptance/docs alignment: `examples/acceptance` gained an
  `ACCEPTANCE_CREDENTIALS=1` mode backed by `examples/acceptance/mock-cred` (local
  fake nexus vault implementing `GetSecret`/loopback-token/Connect-version checks
  and a protected HTTP target) plus a `credential` mock-provider scenario. The
  acceptance client now asserts header injection, lease-scope denial, unknown
  credential fail-closed, private-target denial, lease issue/use/revoke audit
  details (`cred.lease.*`, `cred.use`), and secret absence from SSE/messages/tool
  results/audit; `run.sh` also greps logs and reports for the secret. Default
  acceptance remains 19/19, sandbox 22/22, credential mode 25/25. Added
  `TestCredentialProxyDocsAndAcceptance`, updated acceptance/GA/product docs, and
  refreshed soak (12/12) and 20-sample benchmark evidence with `/proc/loadavg`
  context on `81b27bd` (docs/benchmarks.md §24, docs/product-acceptance.md §13).
  No runtime changes.
- P52 credential broker and scoped egress (W-14): implemented `BrokerImpl.Acquire` /
  `Revoke` / `Grants` with short-lived leases, config/TTL/scope validation, audit
  events (`cred.lease.*`, `cred.use`, `cred.env`), lease metadata persistence in
  `credential_leases` (no secret column), and opt-in ambient `Env` output. Added
  `Grants.Do` egress enforcement (host/method/path scope, loopback/private-IP deny by
  default, no redirects, no ambient proxy, header injection, use accounting and
  secret-free audit) plus the nexus Connect vault client (`GetSecret` /
  `ListSecrets`, loopback/token validation, bounded retries and error mapping).
  Registered the `http_request` tool (bounded response, `Set-Cookie` stripping,
  runtime-managed headers, fail-closed credential handling), wired lease
  acquisition/cleanup into the engine tool loop, and wired the broker/vault into
  `serve`, `run`, `doctor`, and `provider.api_key.source=vault`. Updated config
  validation and docs (`DESIGN.md`, `config.md`, `PLATFORMS.md`, `README.md`).
- P52 benchmark/soak second round: on P51 merge `6f2202d`, ran the three
  workloads serially with no self-created concurrent load: 20-sample
  `refresh.sh` (cold_start 73.449 ms, dispatch 1.391 ms, context_assembly
  0.915 ms, load ~8.2); default `make soak` PASS 12/12 including I2
  `standard_endpoints` PASS (60 turns / 12 sessions, RSS 39.3→47.6 MiB, WAL
  max 16.1 MiB, audit ok, SIGTERM 38.0 ms); and 30s `bench/soak/run.sh` PASS
  (1168 ops, 0 errors, audit checked=5768). Recorded commands, measured data
  and `/proc/loadavg` windows in `docs/benchmarks.md` §22 and
  `docs/product-acceptance.md` §11. No runtime changes.
- P51 I2 acceptance/soak/docs alignment: `examples/acceptance` now checks the
  public I2 standard endpoints without a bearer token (`GET /healthz`,
  `GET /version`, `GET /metrics?format=json`, `GET /api/trace/tail?lines=5`),
  bringing default acceptance to 16/16 checks (sandbox 19/19). `bench/soak`
  verifies the same endpoints (`standard_endpoints`, 12/12 checks) and records
  Linux `/proc/loadavg` `load_avg_start`/`load_avg_end` in JSON/Markdown
  reports (`bench/soak/loadavg_test.go`). Added
  `TestStandardInterfacesDocsAndAcceptance`, extended benchmark doc checks for
  `bench/soak/README.md`, and synced GA/acceptance/benchmark/soak docs. Re-ran
  `make quickstart`, `make acceptance` (16/16; sandbox 19/19),
  `make release-demo` (18/18 MATCH), `make soak` (12/12), 8s
  `bench/soak/run.sh`, and 20-sample `refresh.sh` on `875eb16`; recorded the
  load context in `docs/benchmarks.md` §21 and `docs/product-acceptance.md` §10.
  No runtime changes.
- P50 benchmark context/docs consistency: `bench/regression` aggregate JSON now
  records `finished_at` and Linux `/proc/loadavg` `load_avg_start` /
  `load_avg_end` in `metadata` (inherited by `bench/regression -mode soak` /
  `bench/soak/run.sh` reports), with parser tests in
  `bench/regression/loadavg_test.go`. Completed the flag table and wrapper
  environment variable documentation in `bench/regression/README.md`, env docs
  for `bench/idempotency/run.sh`, full `scripts/README.md` variable names, and
  added `TestBenchmarkDocsMatchFlagsAndEnv`. Re-ran `make quickstart`,
  `make acceptance` (12/12), `make release-demo` (18/18) and a 20-sample
  `refresh.sh` on `ae111dd`; recorded the high-load context in
  [`docs/benchmarks.md`](docs/benchmarks.md) §20 and
  [`docs/product-acceptance.md`](docs/product-acceptance.md) §9. No runtime
  changes.
- P49 soak docs/acceptance alignment: documented both black-box soak entry
  points introduced by the two P48 parallel merges (`make soak` /
  `scripts/soak-smoke.sh` → standalone `bench/soak`, and `bench/soak/run.sh`
  → `bench/regression -mode soak`), fixed the GA checklist's ambiguous/stale
  long-run references, listed the missing `SOAK_TURN_TIMEOUT`, moved
  `bench/soak/run.sh`'s default output to ignored `out/soak-regression`, and
  added `TestSoakDocsMatchEntrypoints` to keep documented soak flags,
  wrapper environment variables and script env vars in lock-step with code.
  Re-ran both bounded soaks on `main` `94fb47b` and recorded results in
  [`docs/benchmarks.md`](docs/benchmarks.md) §19. No runtime changes.
- P48 soak acceptance: added `bench/soak` (black-box endurance harness for a
  real `agent-runtime serve` binary + deterministic SSE mock) and
  `scripts/soak-smoke.sh` / `make soak`. It runs concurrent sessions/turns
  through the public HTTP API, samples process RSS (`/proc/<pid>/statm`), SQLite
  DB/WAL/SHM sizes and `/v1/healthz`, verifies tool workspace output, the audit
  hash chain and graceful SIGTERM shutdown, and writes JSON + Markdown reports.
  Thresholds bound peak RSS, post-warmup RSS growth and WAL size, with unit
  tests for threshold evaluation, warmup baseline, sampling math and mock
  scenarios. Documented bounded and longer (24h) usage in
  [`bench/soak/README.md`](bench/soak/README.md); addressed the long-stability
  gap in [`docs/product-acceptance.md`](docs/product-acceptance.md) and
  [`docs/ga-checklist.md`](docs/ga-checklist.md).
- P47-par release/doc acceptance hardening: `scripts/release-gate.sh` now
  derives the pinned tracekit version from `go.mod` (requiring `require` and
  `replace` to match) instead of hard-coding `v0.2.0`, so the `modules` stage
  verifies `v0.5.0` and future bumps need no script edit. Added
  `TestTracekitVersionConsistent` to keep `go.mod`, `scripts/release-gate.sh`
  and user-facing docs in sync, and refreshed stale `v0.2.0` references in
  quickstart, examples, benchmarks, release-gate and the P44 assessment docs.
- P46 release hardening: added release runbook section for the tracekit
  `v0.5.0` dependency and rollback steps, plus an end-to-end smoke script
  `scripts/process-stop-smoke.sh` that asserts `process.start`/`process.stop`
  (with `command`/`version`/`commit`/`dur`) on both CLI success/error paths
  and the `serve` SIGTERM path. Synced `docs/PLATFORMS.md` to v0.5.0.
- P44 process lifecycle: `run()` now emits `process.stop` from its deferred
  teardown, immediately before `tracing.Close()`. It covers normal completion,
  command errors and `serve`'s SIGTERM/SIGINT (and Windows SCM) shutdown path,
  with `command`, `version`, `commit` and `dur` fields matching the tracekit
  process schema. Added `cmd/agent-runtime/process_trace_test.go` (success and
  error paths, event order and fields) and synced `docs/tracing.md`, the
  README event table and the new [`docs/TRACEKIT.md`](docs/TRACEKIT.md)
  integration guide.
- P44 tracekit v0.5.0 assessment: documented the upgrade surface in
  [`docs/p44-tracekit-v05-upgrade.md`](docs/p44-tracekit-v05-upgrade.md).
  The upgrade is a dependency-only change (`require`/`replace`/`go.sum`); a
  worktree build and full test run against v0.5.0 passed without source
  changes. The branch stays pinned to v0.2.0 so the upgrade can land
  separately.
- P43 contract: added boundary snapshots adjacent to the P42 error/exit
  contract. HTTP
  [`internal/api/testdata/error-boundaries.golden.json`](internal/api/testdata/error-boundaries.golden.json)
  pins `limit` int64 overflow (400), an explicit `+` sign and the max int64
  `after_seq` cursor (200), an over-limit unterminated JSON body (413 before
  decode), cancel-then-submit on an idle session (202), and `HEAD` on a
  GET-only route (200). CLI
  [`cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json`](cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json)
  pins subcommand `-h`/`--help` (exit 0, usage on stderr, no error line), a flag
  missing its value, the `--` terminator with no task, case-sensitive
  `replay --format`, `version` with trailing arguments, and
  `token rotate --keep<=0`. Drift reports go to
  `out/contract-surface/{error-boundaries,cli-exit-boundaries}/`; update with
  `make contract-errors-boundaries-update` /
  `make contract-cli-boundaries-update`, or run all five with
  `make contract-snapshots`.
- P42 contract: added two golden snapshots that pin the failure surfaces the
  P38 success snapshot does not cover. HTTP
  [`internal/api/testdata/error-contract.golden.json`](internal/api/testdata/error-contract.golden.json)
  records every client-observable error code (status, code, `retryable`,
  content type, envelope field set, `Allow`/`WWW-Authenticate`/`Retry-After`/
  `X-Client-Limit`) plus the numeric edges: 1 MiB body at vs one byte over the
  limit, pagination `limit` omitted/0/negative/200/201 and `after_seq` int64
  overflow, queue depth at cap vs over, and 429 quota with a held SSE slot.
  CLI [`cmd/agent-runtime/testdata/cli-exit-contract.golden.json`](cmd/agent-runtime/testdata/cli-exit-contract.golden.json)
  records `$?` and normalized stdout/stderr for success, usage/flag/argument
  errors, and config load/validation failures. Both fail on drift with a report
  under `out/contract-surface/`; update with `make contract-errors-update` /
  `make contract-cli-update`, or run all three with `make contract-snapshots`.
- P41 docs iteration: added [`scripts/README.md`](scripts/README.md) with a
  copy-pasteable run example, expected output, environment variables and exit
  behavior for every script in `scripts/` (`quickstart.sh`,
  `release-gate.sh`, `release.sh`, `install-windows-service.ps1`).

### Changed

- P43 contract: `exitCode` now treats `flag.ErrHelp` as success. An explicit
  subcommand help request (`agent-runtime serve -h`, `run --help`,
  `token -h`, ...) prints the subcommand usage and exits 0 without the
  `agent-runtime: flag: help requested` error line, matching the documented
  exit-code table. All other errors still print once and exit 1.
- AR-next docs: reviewed tracekit instrumentation coverage and aligned docs with
  the implementation. `TestTracekitIntegrationKeyEvents` now also enforces the
  coverage contract: the end-to-end path must emit every key event of at least
  three of its four categories (API, session, engine, tool), and it logs the
  covered count. README gained a tracekit scenario (config, `X-Trace-Id`,
  NDJSON join, category table, troubleshooting row); `docs/API.md` now scopes
  `X-Trace-Id` to `/v1/*` (errors included, `/metrics` excluded) and describes
  the audit `detail.trace_id` join; `docs/tracing.md` documents the integration
  coverage matrix. No runtime behavior changed.
- P41 perf bench refresh: re-ran the three P37 latency baselines (cold start,
  turn dispatch and context assembly) on `828cac2` with 40 interleaved samples
  plus a 20-sample confirmation run, using the P37 branch binary as the
  same-window control and a fixed `GOMAXPROCS`. No reproducible >10% regression
  (median deltas +2.4% / +4.7% / +1.3%); the runtime is unchanged. Host load
  and full-disk conditions made cross-window absolute values much higher than
  §16, so only the paired A/B is used for the verdict. Numbers, per-block
  spread and reproduction commands are in
  [`docs/benchmarks.md`](docs/benchmarks.md) §17.
- P40-par refactor: cleaned up duplication in `internal/store` and
  `internal/tools` without changing exported APIs or behavior. Store now shares
  `sessionColumns`/`turnColumns`, `scanSessionRow`/`scanTurnRow`,
  `optionalString` and one queued-session query between `ListQueuedSessionIDs`
  and startup recovery; the unreachable `sql.ErrNoRows` branch in
  `QueuePosition` is gone. Tools now share `resolveInvokeLimits` between
  `Invoke` and `toolLimit`, `decodeArguments` across the four built-in tools,
  and a `dirLister` type extracted from `ListDir.Call`. Added direct unit tests
  for the read-side store APIs and workspace/path guard rails; package
  coverage moves from 86.2%/58.4% to 91.2%/83.1% (tools/store). Report:
  [`docs/coverage-p40-par-refactor.md`](docs/coverage-p40-par-refactor.md).
- P34 refactor: split `internal/engine/engine.go` (1183 lines, the largest
  non-test file under `internal/`) into eight concern-scoped files —
  `engine.go` (core/lifecycle), `submit.go`, `worker.go`, `turn.go`,
  `cancel.go`, `provider_call.go`, `trace.go`, `helpers.go`. Pure file move:
  exported API, constants and function bodies are unchanged (non-header line
  multiset identical; 0 missing / 0 extra), and the existing engine tests run
  unmodified. Before/after structure and the function-to-file map are recorded
  in [`docs/refactor-notes.md`](docs/refactor-notes.md).

### Fixed

- P49 trace process root: `internal/tracing.Init` now creates an `agent-runtime`
  process root span, top-level `Start`/`Event` calls without a context span
  attach to it, and `Close` emits its `span.end`. This closes issue #7's trace
  correlation gap: `process.start` / `process.stop`, API requests, session and
  engine events share one trace id per process while preserving caller context
  values/cancellation and nested span parent links. Added unit tests for root
  fallback, top-level/nested parent links, re-init and a real `serve` HTTP +
  engine recovery integration test that joins `process.*`, `api.request`,
  `session.create`, `engine.recover` and `X-Trace-Id` on the root trace; synced
  `docs/tracing.md`, `docs/TRACEKIT.md` and README.
- P42 contract: `limit` / `after_seq` query parameters are now parsed with
  `strconv.Atoi` / `strconv.ParseInt` instead of `fmt.Sscanf`, so trailing
  garbage (`limit=1x`) and int64 overflow return `400 invalid_request` as
  documented instead of being silently truncated to a valid value. Behavior for
  omitted, `0`, negative, at-max and over-max `limit` is unchanged.
- P36 docs/examples audit: ran every README/example command against the current
  tree (build, quickstart, curl, sse-client, resume, demo, lifecycle,
  acceptance, release-demo, cross-compile) and corrected the docs that had
  drifted. The SSE resume docs now state that `Last-Event-ID` replays a bounded
  in-memory window (256 events per session) and that durable resume still uses
  `messages?after_seq=`; affected pages are `docs/examples.md`,
  `docs/quickstart.md`, `examples/curl`, `examples/sse-client` and
  `examples/resume`. Also clarified per-example port/keep variables in
  `examples/README.md`, added the `service` subcommand to `docs/config.md`, and
  refreshed the `repository.go` line count in `docs/refactor-notes.md`.

### Added

- P39 observability endpoint: `GET /metrics` now exposes process-local
  Prometheus text metrics for every API request — request counts by
  `method`/`route`/`status`, a latency histogram (5 ms … 10 s buckets), error
  counts classified by the unified `error.code`, and
  `agent_runtime_build_info`. The route label uses the ServeMux pattern (for
  example `/v1/sessions/{id}`) so IDs never inflate cardinality; the scrape
  endpoint is outside `/v1`, unauthenticated for local Prometheus, and excludes
  its own scrapes. Implementation lives in `internal/metrics` plus the API
  middleware, with unit and HTTP contract tests. Documentation, scrape config,
  PromQL queries and alert examples are in
  [`docs/observability.md`](docs/observability.md).
- P38 API surface snapshot: `internal/api/contract_p38_test.go` captures the
  public HTTP surface into the committed golden
  `internal/api/testdata/api-surface.golden.json` — success status/content type,
  exact `Allow` headers, response JSON shapes (including nullable fields and
  RFC3339 timestamps), SSE handshake/event schemas and representative error
  envelopes. On drift the test writes leaf-level
  `out/contract-surface/api-surface-report.{json,md}` and fails; intentional
  changes are accepted with `make contract-surface-update`. Adds the
  `contract-surface` / `contract-surface-update` make targets and documents the
  workflow in `docs/api-contract.md` §1.4.
- P37 benchmark refresh: refreshed the three latency baselines with 20
  single-shot samples each — cold start (`-mode startup`), turn dispatch
  (`-mode dispatch`, `POST /turns` → `turn.started(status=running)`) and context
  assembly (`BenchmarkManagerContext`, 200 messages / 64 KiB budget) — against
  the previous benchmark baseline `4eed4c4` in 4 interleaved blocks × 5 samples.
  Medians: cold start 42.82 vs 44.88 ms (-4.6%; the old baseline's first block
  was still warming up), dispatch 1.91 vs 2.27 ms (both sides are bimodal at
  ~1.6 ms and ~5.3 ms with the direction flipping per block) and context
  assembly 0.757 vs 0.755 ms (+0.3%). No reproducible >10% slowdown and no
  runtime change. Adds `bench/regression/refresh.sh`,
  `bench-regression -mode dispatch` and
  `internal/session/context_bench_test.go`; numbers and verdict are in
  `docs/benchmarks.md` §16.
- P35 contract + observability iteration: `internal/store/provider_calls_contract_test.go`
  pins the provider-call persistence boundary (default `running`/`succeeded`
  status, usage/cost/estimated/latency round-trip, failed error fields,
  `ErrNotFound` on unknown IDs, and per-session `SessionUsage` aggregation) and
  `internal/store/observability_test.go` exercises the new metrics on a real
  SQLite store. Key paths now emit `store.provider_call.start`,
  `store.provider_call.finish` (tokens, cost, latency, estimated, status),
  `store.usage` and `store.recover`; tools add `arg_bytes`/`result_bytes` to
  `tool.result` and a warn-level `tool.limit` event for argument/result limits.
  `docs/tracing.md` documents the new events and fields. No behavior change
  beyond instrumentation.
- P34 contract + observability iteration: `internal/api/contract_p34_test.go`
  adds an explicit unsupported-method matrix for all 11 paths (13 method pairs;
  exact sorted `Allow` header and unified JSON error body), session-before-body/stream error
  paths for `POST /turns` and `GET /events` (unknown session, malformed /
  unknown / empty input, 404 without SSE headers), and the SSE handshake
  contract (`text/event-stream`, `no-cache`, `keep-alive`,
  `X-Accel-Buffering: no`, no truncation header on a fresh stream).
  `internal/docs/tracing_fields_test.go` adds a field-level guard over
  `docs/tracing.md`; names were already guarded by P33. The audit found the
  `session.recover` row omitted `repaired_tools` / `queued_sessions`, now fixed.
  No runtime behaviour change.
- P33 contract + observability hardening: `internal/api/contract_p33_test.go`
  pins provider-timeout semantics (SSE and persisted turn both report
  `failed`/`error`/`timeout`, the session returns to `idle` and the next turn
  succeeds), SSE reconnect replay (per-session isolation, strictly monotonic
  ids, byte-stable replay for a repeated cursor), `?after_event_id=` parity
  with `Last-Event-ID`, `400 bad_request` for invalid cursors, and
  `X-SSE-Replay-Truncated: true` after a process restart loses the window. SSE
  now emits `api.sse.subscribe` / `api.sse.disconnect` / `api.sse.drop` trace
  events (after, replayed, truncated, delivered, duration) and
  `TestTracingEventsDocumented` fails if `docs/tracing.md` misses any emitted
  event. No runtime behaviour change beyond the new trace events.
- P32 benchmark refresh: 3 rounds × 5 trials of create-64, stream-1/8/32 and
  the shipped per-client quota scenario against the P30 merge point `4eed4c4`.
  Both sides used identical GA cap profiles (the old `run.sh` legacy baseline
  profile would apply default 8/4/16 caps). Since P30→P32 changed no runtime
  source, the run doubles as a same-source noise calibration: two >10% rows
  shrank to ±5% in a same-binary control and reversed sign when the binaries
  were swapped, confirming ordering/host drift rather than a regression. No
  runtime change. See [`docs/benchmarks.md`](docs/benchmarks.md) §15.
- P30 CLI contract tests: `cmd/agent-runtime/cli_contract_test.go` pins the
  non-HTTP surface that scripts depend on — `version`/`-version`/`--version`
  output and exit status, `help`/`-h`/`--help` and bare invocation usage,
  unknown-subcommand errors, unknown-flag errors for `serve`/`run`/`replay`/
  `doctor`/`token`, and argument errors for `run`/`replay`/`token`. Tests fail
  at the flag layer, so they never load a provider or touch the data directory.
- P29b microbenchmarks: `internal/store/core_bench_test.go` covers session
  insert/get and message append/list; `internal/tools/bench_test.go` covers
  registry lookup/specs, schema validation and the full `Invoke` path for
  `read_file` / `write_file`. A 3×5 A/B against the previous main showed no
  reproducible >10% regression, so no runtime code changed. Results and the
  noise analysis are in [`docs/benchmarks.md`](docs/benchmarks.md) §14.
- P29 benchmark refresh: a 3-round × 5-trial run on `cd5745f` confirms no
  >10% regression versus `74b4226` in create-64, stream-1/8/32. The
  shipped-default block drifted in the co-run, but a controlled A/B of the
  `74b4226` and `cd5745f` binaries is identical (TTFT +0.0%, turn -0.4%,
  throughput -0.3%), so no runtime change was made. `bench/regression/run.sh`
  now accepts `TRIALS_PER_ROUND` for reproducible 3×5 runs. See
  [`docs/benchmarks.md`](docs/benchmarks.md) §13.
- P28 contract matrix: `TestP28ContractEndpointMatrix` asserts success status,
  JSON content type and top-level field sets for 12 routes in one table.
  `TestP28ContractErrorMatrix` covers 401/400/404/405/409/413, including every
  session-scoped route, the `Allow` header and JSON error bodies.
  `TestP28ContractPaginationBoundaries` adds terminal empty pages, short-page
  cursor omission, `limit=0`/oversized limits and invalid-parameter errors for
  turns/messages/audit/sessions. See
  [`docs/api-contract.md`](docs/api-contract.md).
- P27 contract iteration: extend the executable API contract beyond resource
  JSON to the stateful edges. `TestP27ContractSSETextEventFields` /
  `TestP27ContractSSEToolEventFields` pin every SSE event name and its exact
  `data` field set (including `turn_id` correlation, paired `tool.started` /
  `tool.finished`, and monotonic event ids). `TestP27ContractIdempotentReplayIdentity`
  asserts byte-identical replay, the `idempotency_conflict` envelope and a single
  side effect. `TestP27ContractPaginationBoundaries` checks `next_after_seq`
  cursor semantics for turns/messages/audit and the id cursor for sessions,
  including cross-page non-repetition. See
  [`docs/api-contract.md`](docs/api-contract.md).
- P25 release gate: `scripts/release-gate.sh` / `make release-gate` runs
  gofmt/build/vet/test, strict API contracts, module verification, quickstart,
  acceptance, release demo and archive checks (SHA256SUMS, release.json,
  unpacked `version`/`doctor`) in one command, writing a Markdown + JSON report
  under `out/release-gate/`. `make release-gate-fast` skips the heavy stages.
  Module verification handles tracekit's path-redirected module explicitly.
  See [`docs/release-gate.md`](docs/release-gate.md).
- P24 standalone build: tracekit is pinned to `v0.2.0` and resolved from the
  tagged GitHub module
  (`replace medivhc/tracekit => github.com/medivhc/tracekit v0.2.0`) instead of
  a sibling `../tracekit` checkout. A fresh clone now passes
  `go build ./...`, `go vet ./...` and `go test ./...` without extra setup; CI
  no longer pre-clones tracekit.
- Async trace correlation: the engine carries a submitted turn's request span
  into the session worker, so `engine.turn.start`, `turn.finish`, `tool.*` and
  `provider.*` events share the `X-Trace-Id` returned by `POST /turns`. The
  hand-off is process-local; recovered turns start a fresh trace.
- Deterministic trace coverage for session create/status/enqueue/claim/finish
  failure paths, tool error/cancellation, and provider HTTP errors. The event
  catalog now documents `engine.client_backpressure`,
  `engine.turn.finish_failed`, `span.start`/`span.end` and the
  `process.start.commit` field.
- P19 load regressions for GA hardening: 32 concurrent mixed-body idempotent
  creates and 16 mixed-body turn submits (one side effect, stable 409s),
  concurrent cancellation across 10 sessions with running and queued turns,
  an SSE reconnect during a 120-event streaming burst, and engine-level tests
  for submit/cancel scheduling. The SSE hub subscriber buffer now matches the
  256-event replay window so a reconnect burst inside the window is not
  dropped while replay is being written.
- P20 contract iteration: the SSE event sequence, cancellation output boundary
  and idempotency conflict response are now pinned by contract tests.
  `TestContractSSETextEventSequence` / `TestContractSSEToolEventSequence`
  assert queued→running→delta*→finished ordering, consecutive ids and paired
  tool events. `TestContractCancelStopsLateProviderOutput` /
  `TestContractCancelQueuedTurnProducesNoOutput` assert no output after cancel.
  `TestContractIdempotencyReplayAndConflict`,
  `TestContractIdempotentTurnConflictDoesNotEnqueue` and
  `TestContractIdempotencyConcurrentConflictResponse` assert byte-for-byte
  replay, the `idempotency_conflict` envelope, no winner-id leakage and no
  duplicate enqueue.
- P21 GA hardening iteration: contract and recovery coverage for error and
  timeout edges. New provider/store/session tests pin error diagnostics across
  `errors.As`, terminal-session turn rejection, turn-state sentinels and the
  exactly-one-running-turn claim rule. New tools tests cover
  `InvokeOptions.Timeout`, recovered panics and unknown tools. Engine tests
  prove a timed-out tool or provider call fails with `error_code=timeout`
  without wedging the session: the session returns to idle and the next turn
  completes. See [`docs/contracts/provider-tools-session.md`](docs/contracts/provider-tools-session.md).

### Changed

- P26 docs/API sync: README now has a full `/v1` endpoint table (all 13 routes)
  and states that every endpoint, including `healthz`/`version`, needs the
  bearer token. `docs/API.md` was checked route-by-route against v0.8.0:
  session/turn/message fields are complete (`title`, `system_prompt`,
  `session_id`, `tool_calls[].arguments`), `GET /sessions?after=` documents its
  `404`, `status` filtering is documented as post-pagination, and the SSE
  headers/data now list `X-Accel-Buffering`, `at`, `status`, `name`,
  `error_code` and `persisted`. `docs/api-contract.md` no longer implies that
  `healthz` is unauthenticated and adds the SSE coverage pointer.

### Fixed

- Cancellation is now an engine-enforced output boundary: the streaming yield
  callback checks the turn context before publishing `message.delta`, so a
  provider that ignores cancellation can no longer emit text after
  `POST /cancel` has returned.
- An idempotency singleflight follower no longer receives an empty `200` when
  the leader's request is cancelled (client timeout/disconnect). Live followers
  retry and either run the handler or replay the completed response.
- `turn.started(status=queued)` is now published by `engine.Submit` before the
  dispatcher wakes, so the worker's `status=running` event cannot overtake it
  under load.
- `engine.Cancel` keeps observing the session worker until it exits instead of
  stopping at the first empty running/queued snapshot. A turn claimed between
  `ClaimNextTurn` and `runningTurn` registration is cancelled and counted
  instead of blocking the worker until the 5s finish deadline.
- `docs/tracing.md` implied every downstream event always shared one trace id;
  it now states how the request → turn hand-off works and where it stops
  (restart/recovery).

## [0.8.0] - 2026-12-12

### Added

- Request-scoped tracekit spans: every HTTP request emits `api.request`, panics
  emit `api.panic`, and API responses carry `X-Trace-Id`. API audit records
  include `detail.trace_id`, so audit history joins NDJSON trace segments.
- `engine.cancel` trace event with cancelled/running/queued counts and duration.
- End-to-end trace integration test covering session creation, tool error,
  cancellation and API error correlation (`internal/api/trace_integration_test.go`).
- W-40 cross-platform delivery: a CI matrix builds and tests Linux and Windows,
  cross-compiles `GOOS=windows` (amd64/arm64) and `GOOS=android` (arm64), and
  fails if cgo sneaks into the dependency graph.
- Windows process sandbox: Job Objects replace rlimits for process-tree
  containment, memory, CPU and active-process limits; commands run under a
  `CreateRestrictedToken(DISABLE_MAX_PRIVILEGE)` token and are assigned to the
  Job before their primary thread is resumed.
- `agent-runtime service install|uninstall|start|stop|status|run` manages the
  binary as a Windows service through the SCM; `scripts/install-windows-service.ps1`
  provides the equivalent `sc.exe` flow.
- Windows-aware PATH/PATHEXT resolution, `USERPROFILE`/`TEMP`/`TMP` isolation,
  case-insensitive environment and path comparisons, and a `file:///C:/...`
  SQLite DSN.
- Cross-platform path/permission tests for config, auth, workspace tools and the
  audit/state database; POSIX-only assertions skip on Windows.
- [`docs/PLATFORMS.md`](docs/PLATFORMS.md) (three-platform install matrix and
  differences) and [`docs/android.md`](docs/android.md) (Termux delivery plus a
  gomobile binding draft).
- P17 idempotency hardening: identical concurrent requests are coalesced by an
  in-process singleflight keyed by key + method + path + body hash, and a
  SQLite `pending` reservation in `idempotency_keys` makes the first handler
  the only executor across processes. Followers wait and replay the winner's
  response, and the same key with a different body returns
  `409 idempotency_conflict`.
- `0003_idempotency_state.sql`: an additive `state` column on
  `idempotency_keys`; existing rows are treated as completed responses.
- Concurrency coverage for same-key same-body, same-key different-body, and two
  independent stores sharing one SQLite file, plus store reservation lifecycle
  tests. P17 benchmark results are recorded in
  [`docs/benchmarks.md`](docs/benchmarks.md) §8.1.

### Changed

- Idempotency no longer serializes requests per key with the P12 `keyGate`.
  Expired reservations are replaced atomically with `INSERT ... ON CONFLICT DO
  UPDATE ... WHERE`, and a 5xx handler response releases only its own pending
  reservation so a retry can run.
- The SQLite schema advances from version 2 to version 3 because of the
  additive `0003_idempotency_state.sql` migration.

### Fixed

- `examples/release-demo` asserts `schema_version=3` after the P17 migration and
  its checked-in expected output tracks `0.8.0`, restoring the release smoke
  gate. Release, upgrade and platform docs plus archive version examples were
  aligned to `0.8.0`.

### Compatibility

- Upgrading from 0.7 applies one additive migration; existing idempotency rows
  become `complete` with no data rewrite.
- The public HTTP API is unchanged. Concurrent same-key requests may now be
  served by a follower replaying the winner's response instead of waiting on a
  per-key lock.

## [0.7.0] - 2026-12-12

### Added

- Multi-client API tokens: `<data_dir>/api-token` accepts bare tokens (the
  `default` client) and `client_id:token` lines, is re-read on change without a
  restart, and fails closed on permission/format errors. `agent-runtime token
  list|add|rotate|remove` manages credentials and rotation overlap.
- Per-client concurrency quotas: `limits.max_concurrent_requests_per_client`
  returns `429 client_quota_exceeded` with `Retry-After`, and
  `limits.max_concurrent_sessions_per_client` keeps excess session workers
  queued in SQLite instead of dropping turns.
- Sessions now persist the authenticated `client_id`
  (`0002_client_quota.sql`); existing rows are attributed to `default`.
- Session audit details include `client_id`, and API responses expose the
  server-derived `client_id`.
- GA release checklist (`docs/ga-checklist.md`) covering auth, quotas, SSE
  resume boundaries, recovery, artifacts and sign-off.
- Reproducible GA release demo (`examples/release-demo/run.sh` /
  `make release-demo`) with a checked-in expected output; it exercises build
  metadata, multi-client tokens, rotation, an end-to-end turn over HTTP/SSE,
  per-client quotas, usage and audit verification.
- Release notes (`RELEASE_NOTES.md`) and an upgrade/rollback guide
  (`docs/upgrade.md`) covering the 0.6 → 0.7 migration and token-file changes.
- Contract tests for multi-client identity, request quotas, SSE resume
  boundaries (future/negative/malformed IDs, replay windows) and per-client
  session scheduling.

### Changed

- `Last-Event-ID` replay treats IDs ahead of the current process as truncated
  so clients resync from `/messages` instead of waiting forever.
- `docs/API.md`, `docs/config.md`, `docs/release.md`, `README.md` and
  `config.example.json` document the new auth, quota and release behavior.

### Compatibility

- Upgrading from 0.6 applies one additive migration; the single-line token file
  keeps working, and requests without a client identity map to `default`.

## [0.6.0] - 2026-12-12

### Added

- Release engineering: `VERSION`, this changelog, build metadata via
  `internal/buildinfo`, `make release`, and cross-platform archives with
  SHA-256 checksums plus a `release.json` manifest.
- `agent-runtime version` prints version, commit and build date; `GET
  /v1/version` exposes the same build metadata alongside the SQLite schema
  version.
- Reliability regression suite covering crash recovery (including idempotent
  recovery and resuming on a recovered session), multi-session concurrency
  backpressure, and SSE reconnect after a broken stream.
- One-click acceptance script (`examples/acceptance/run.sh`) that exercises
  `serve -> API -> SSE -> audit` against the real binary and writes a JSON +
  Markdown acceptance report.
- `scripts/quickstart.sh` and `make quickstart` verify the README install path
  with a temporary data directory.

### Changed

- SSE streams now carry monotonic `id:` fields. A reconnect can send
  `Last-Event-ID` (or `?after_event_id=`) to replay the retained event window
  (256 events per session); clients should still use
  `GET /messages?after_seq=` when the replay window is truncated.
- `GET /v1/version` also returns `build_date`.

### Fixed

- SSE subscribers no longer miss events published between reconnect and
  subscription: replay and registration happen under one hub lock.
- Replayed events keep their original IDs, so clients can resume without gaps
  or duplicates inside the retention window.

## [0.5.0] - 2026-12-11

### Added

- Process-level tool sandbox and `run_command` with argv allowlists, workspace
  path constraints, process-group timeout handling, rlimits and Landlock on
  Linux (`docs/sandbox.md`).
- Product CLI: `run`, `replay`, `doctor`, plus configuration/env reference
  (`docs/config.md`).

## [0.4.0] - 2026-12-11

### Added

- Streaming turn loop, cancellation propagation into provider requests, partial
  assistant persistence, and SSE turn/tool events (`docs/streaming.md`).
- Provider retries, usage accounting and normalized provider errors.

## [0.3.0] - 2026-12-11

### Added

- Crash recovery transaction, queued-turn replay, multi-session concurrency
  backpressure, and recovery audit events (`docs/recovery.md`).
- End-to-end integration coverage for the tool loop and audit chain
  (`docs/e2e.md`).

## [0.2.0] - 2026-12-11

### Added

- HTTP API contract, bearer-token auth, idempotency, unified error envelopes,
  hash-chained audit log, and SQLite/session persistence.

## [0.1.0] - 2026-12-11

### Added

- Initial Go skeleton, design review and project conventions.
