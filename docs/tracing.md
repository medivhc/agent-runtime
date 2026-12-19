# Tracing (tracekit)

agent-runtime emits structured trace events through
[`medivhc/tracekit`](https://github.com/medivhc/tracekit). Events go into an
in-memory ring buffer and a background writer drains them into NDJSON segments;
the request path never blocks on I/O.

Aggregated Prometheus counters and latency histograms are exposed separately at
`/metrics`; see [`observability.md`](observability.md) for the catalog, scrape
configuration and example PromQL. Trace events answer “what happened in this
request/turn”; metrics answer “how often and how slow is it overall”.

## Configuration

| Env | Default | Meaning |
| --- | --- | --- |
| `PLTN_TRACE` / `AGENT_TRACE` | on | `off`, `false`, `0` or `no` disables tracing; `PLTN_` wins |
| `PLTN_TRACE_DIR` / `AGENT_TRACE_DIR` | `./out` | NDJSON segment directory; `PLTN_TRACE_PATH` is also accepted |
| `PLTN_TRACE_LEVEL` / `AGENT_TRACE_LEVEL` | `info` | `trace`, `debug`, `info`, `warn`, `error`, `fatal` |
| `PLTN_TRACE_CAPACITY` / `AGENT_TRACE_CAPACITY` | `65536` | ring capacity (rounded up to a power of two) |

`PLTN_TRACE*` variables take precedence over the historical `AGENT_TRACE*` names.
`GET /api/trace/tail?lines=200` (also `limit`, 1..5000) returns the tail of the
active segment directory as `text/plain`, or an empty 200 response when tracing
is disabled. Only regular `.ndjson` segment files are read; symlinks, blank or
non-JSON lines, incomplete trailing lines and lines over 1 MiB are skipped so
the response is always valid NDJSON. Invalid line counts return
`400 invalid_request`; success and error responses carry `Cache-Control: no-store`
and `X-Content-Type-Options: nosniff`. Segments are named
`tracekit-<start-ns>-<seq>.ndjson`. Example:

```bash
AGENT_TRACE_DIR=/var/log/agent-runtime ./agent-runtime serve
go run medivhc/tracekit/cmd/tracekit query --dir /var/log/agent-runtime --event 'tool.*'
```

The dependency is pinned to `tracekit v0.5.0`. Because tracekit's module path
(`medivhc/tracekit`) has no domain, `go.mod` redirects it to the tagged GitHub
module:

```text
replace medivhc/tracekit => github.com/medivhc/tracekit v0.5.0
```

A standalone clone therefore builds without a sibling `../tracekit` checkout or
any extra setup. Bump the replacement version together with `go.sum` when
upgrading tracekit.

## Process root span and trace propagation

`tracing.Init` creates one process root span named `agent-runtime`. Every
top-level `tracing.Start` (an HTTP request, engine startup, a recovered turn)
becomes a child of that root span when its context carries no span, while
preserving the caller's context values and cancellation. `tracing.Event` with
a context span attaches to it; without a span it attaches to the process root
instead of minting a throwaway trace. `Close` emits the root span's `span.end`
before shutting the writer down.

The practical consequence is one trace id per process: `process.start` /
`process.stop`, `api.request`, `session.*`, `engine.*`, `tool.*` and
`provider.*` events all share it, while span `parent` links still distinguish
the individual requests and nested work (session -> tool -> provider).

## Event catalog

All values are emitted with the active span's `trace`/`span` ids; spans are
propagated through `context.Context`, so nested work (session -> tool ->
provider) keeps parent links inside the process trace.

Every `/v1/*` request (including auth and validation failures) starts an
`api.request` child span of the process root. Its trace id is returned in the
`X-Trace-Id` response header (omitted when tracing is disabled) and merged into
each API audit record's `detail.trace_id`, so a response, its audit history and
the NDJSON events can be joined by one id. `/metrics` and the I2 standard
endpoints (`/healthz`, `/version`, `/api/trace/tail`) are outside `/v1` and are
not part of the request trace.

When a request queues a turn, the engine keeps that request's span and hands it
to the asynchronous session worker. `engine.turn.start`, `turn.finish`,
`tool.*` and `provider.*` events emitted for the turn therefore share the trace
id returned by the original `POST /v1/sessions/{id}/turns`. The hand-off is
process-local: a turn recovered from SQLite after a restart has no request span
and attaches to the process root trace. Each traced unit also emits `span.start`
/ `span.end` with `name` and `dur`.

### HTTP API

| Event | Fields |
| --- | --- |
| `api.request` | `method`, `path`, `status`, `dur`, `client` |
| `api.panic` | `method`, `path`, `panic` |
| `api.sse.subscribe` | `session`, `after`, `replayed`, `truncated` |
| `api.sse.disconnect` | `session`, `after`, `delivered`, `replayed`, `dur`, `error`（写失败时） |
| `api.sse.drop` | `session`, `id` |

4xx requests are emitted at `warn`, 5xx and panics at `error`.

SSE is the one long-lived request class, so it has its own lifecycle events. A
fresh subscription emits `api.sse.subscribe` with `after=0`; a reconnect emits
the same event with the client's `Last-Event-ID` (`after>0`), the number of
events replayed from the retained window and whether that cursor fell outside
it (`truncated`). `api.sse.disconnect` closes the loop with the number of
events actually delivered, the replay count and the connection duration; a
write failure raises the level to `warn` and adds `error`. When a subscriber's
live buffer is full, the event is dropped rather than blocking the turn loop
and `api.sse.drop` records `session` plus the dropped `id`, so reconnect storms
and slow consumers are both visible in the trace stream.

### Session / turn lifecycle

| Event | Fields |
| --- | --- |
| `session.create` / `session.create.failed` | `session`, `provider`, `model`, `error` |
| `session.status` / `session.status.rejected` | `session`, `from`, `to`, `error` |
| `session.cancel` / `session.cancel.failed` | `session`, `reason`, `turns`, `error` |
| `session.recover` / `session.recover.failed` | `turns`, `repaired_tools`, `queued_sessions`, `error` |
| `turn.enqueue` / `turn.enqueue.failed` | `session`, `turn`, `error` |
| `turn.claim` / `turn.claim.empty` / `turn.claim.failed` | `session`, `turn`, `wait`, `error` |
| `turn.finish` / `turn.finish.failed` | `turn`, `status`, `reason`, `code`, `error` |

### Tool calls (external execution)

| Event | Fields |
| --- | --- |
| `tool.call` | `tool`, `call` |
| `tool.result` | `tool`, `call`, `outcome`, `is_error`, `truncated`, `arg_bytes`, `result_bytes`, `dur`, `code` |
| `tool.limit` | `tool`, `call`, `kind`, `bytes`, `limit` |
| `tool.error` / `tool.denied` / `tool.cancelled` | same as `tool.result` |

`tool.result` doubles as the per-call metric event: `arg_bytes` is the raw
argument payload size before schema validation, `result_bytes` is the redacted
content size after truncation. `tool.limit` is emitted at `warn` only when a
call hits the argument limit (`kind=arguments`) or has its result truncated
(`kind=result`), with the original `bytes` and the effective `limit`.

### Store persistence / recovery

| Event | Fields |
| --- | --- |
| `store.provider_call.start` | `call`, `session`, `turn`, `provider`, `model`, `status` |
| `store.provider_call.finish` | `call`, `status`, `prompt_tokens`, `completion_tokens`, `cached_tokens`, `reasoning_tokens`, `cost_usd`, `latency_ms`, `estimated`, `error_code` |
| `store.usage` | `session`, `prompt_tokens`, `completion_tokens`, `cached_tokens`, `reasoning_tokens`, `cost_usd` |
| `store.recover` | `turns`, `repaired_tools`, `queued_sessions`, `dur` |

`store.provider_call.start` and `store.usage` are `debug`; `store.provider_call.finish`
is `info` for `succeeded` and `warn` otherwise. Token counts and `cost_usd`
(rendered with six decimals) come from the persisted usage row, so dashboards
can alert on spend without reading SQLite. `store.recover` reports the startup
recovery counts plus transaction duration.

### Provider calls (external HTTP)

| Event | Fields |
| --- | --- |
| `provider.request` | `provider`, `model`, `stream`, `messages` |
| `provider.retry` | `kind`, `attempt`, `delay` |
| `provider.response` | `provider`, `model`, `finish`, `request`, `in_tokens`, `out_tokens`, `chunks`, `ttfb`, `dur` |
| `provider.error` | `provider`, `model`, `kind`, `error`, `chunks`, `dur` |

### Process

| Event | Fields |
| --- | --- |
| `process.start` | `command`, `version`, `commit` |
| `process.stop` | `command`, `version`, `commit`, `dur` |

Both events are emitted by `cmd/agent-runtime` `run()` for every traced
subcommand and attached to the process root span, so they share one trace id
with the subcommand's business events (for example `api.request` and
`session.create` under `serve`). `process.stop` is written by the deferred
teardown immediately before `tracing.Close()`, so it covers normal completion,
command errors and the `serve` SIGTERM/SIGINT shutdown path; `dur` is the wall
time since before `tracing.Init` (including tracer startup).

### Engine scheduling / recovery

| Event | Fields |
| --- | --- |
| `engine.start` | `max_concurrent`, `queued_sessions` |
| `engine.readonly` | （未配置 provider，仅恢复） |
| `engine.recover` / `engine.recover.failed` | `turns`, `repaired_tools`, `queued_sessions`, `error` |
| `engine.worker.start` / `engine.worker.stop` | `session`, `client`, `active` / `turns` |
| `engine.backpressure` | `session`, `active`, `max`（debug） |
| `engine.client_backpressure` | `session`, `client`, `active`, `max`（debug） |
| `engine.turn.start` | `session`, `turn` |
| `engine.turn.finish_failed` | `session`, `turn`, `error`（error） |
| `engine.cancel` | `session`, `reason`, `turns`, `running`, `queued`, `dur`, `error` |

## Integration coverage

The end-to-end test drives one real HTTP request path per category and requires
at least three categories to be complete, so a refactor cannot drop a whole
class of instrumentation while the remaining assertions still pass:

| Category | Key events asserted end to end | Test |
| --- | --- | --- |
| API | `api.request` (success and 404/warn) | `internal/api/trace_integration_test.go` |
| Session / turn | `session.create`, `session.cancel` | `internal/api/trace_integration_test.go` |
| Engine | `engine.turn.start`, `engine.cancel` | `internal/api/trace_integration_test.go` |
| Tool | `tool.call`, `tool.error` | `internal/api/trace_integration_test.go` |
| Provider | `provider.request` / `response` / `retry` / `error` | `internal/provider/openai/trace_test.go` |
| Store | `store.provider_call.*`, `store.usage`, `store.recover` | `internal/store/observability_test.go` |
| SSE | `api.sse.subscribe` / `disconnect` / `drop` | `internal/api/trace_sse_test.go` |
| Process | `process.start`, `process.stop` | `cmd/agent-runtime/process_trace_test.go` |

The four end-to-end categories (API, session, engine, tool) share one trace id
from `POST /v1/sessions/{id}/turns`, and that trace is the process root trace
shared with `process.*`; provider, store and SSE events are covered by their
own tests because they need a real HTTP provider, a real SQLite store or a
long-lived stream.

## Tests

Instrumentation is covered by deterministic tests that initialize a tracer in a
temporary directory, run the real code path, flush, and assert the NDJSON
contains the expected events with a non-zero trace id:

- `internal/tracing/tracing_test.go` — sink, span propagation, env config, no-op mode
- `internal/api/trace_integration_test.go` — HTTP request trace propagation, `X-Trace-Id`,
  submit → engine/tool correlation, session create/cancel, tool error, audit
  `detail.trace_id` join, and the >=3-category coverage contract
- `internal/api/trace_sse_test.go` — `api.sse.subscribe` / `api.sse.disconnect`
  on a real break-and-resume cycle, including `after`, `replayed` and `truncated`
  fields
- `internal/docs/docs_test.go` — `TestTracingEventsDocumented` parses every
  `tracing.Event` call site and fails if this catalog is missing an emitted
  event
- `internal/docs/tracing_fields_test.go` — `TestTracingFieldsDocumented`
  resolves each event's static `tracing.Str`/`Int`/`Bool`/`Dur`/`Err` fields
  (and same-function `fields...` slices) and fails if this catalog omits one,
  so dashboards and alerts cannot drift from the emitted field names
- `internal/session/trace_test.go` — session/turn lifecycle plus create/status/enqueue/claim/finish
  failure paths
- `internal/tools/trace_test.go` — tool success, error, denial, cancellation, handler
  context propagation, plus per-call `arg_bytes`/`result_bytes` metrics and
  `tool.limit` on argument/result limits
- `internal/store/observability_test.go` — provider-call usage metrics,
  `store.usage` and `store.recover` counts on a real SQLite store
- `internal/provider/openai/trace_test.go` — non-streaming, streaming and error provider calls
- `cmd/agent-runtime/process_trace_test.go` — `run()` emits `process.start` and
  `process.stop` on the shared process root trace (command/version/commit/dur) on
  success and error paths; real `serve` HTTP + engine recovery events match the
  process trace and `X-Trace-Id`
- `internal/engine/recovery_test.go` — startup recovery + worker scheduling events
