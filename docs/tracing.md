# Tracing (tracekit)

agent-runtime emits structured trace events through
[`medivhc/tracekit`](https://github.com/medivhc/tracekit). Events go into an
in-memory ring buffer and a background writer drains them into NDJSON segments;
the request path never blocks on I/O.

## Configuration

| Env | Default | Meaning |
| --- | --- | --- |
| `AGENT_TRACE` | on | `off`, `false`, `0` or `no` disables tracing |
| `AGENT_TRACE_DIR` | `./out` | NDJSON segment directory |
| `AGENT_TRACE_LEVEL` | `info` | `trace`, `debug`, `info`, `warn`, `error`, `fatal` |
| `AGENT_TRACE_CAPACITY` | `65536` | ring capacity (rounded up to a power of two) |

Segments are named `tracekit-<start-ns>-<seq>.ndjson`. Example:

```bash
AGENT_TRACE_DIR=/var/log/agent-runtime ./agent-runtime serve
go run medivhc/tracekit/cmd/tracekit query --dir /var/log/agent-runtime --event 'tool.*'
```

The dependency is pinned to `tracekit v0.2.0`. Because tracekit's module path
(`medivhc/tracekit`) has no domain, `go.mod` redirects it to the tagged GitHub
module:

```text
replace medivhc/tracekit => github.com/medivhc/tracekit v0.2.0
```

A standalone clone therefore builds without a sibling `../tracekit` checkout or
any extra setup. Bump the replacement version together with `go.sum` when
upgrading tracekit.

## Event catalog

All values are emitted with the active span's `trace`/`span` ids; spans are
propagated through `context.Context`, so nested work (session -> tool ->
provider) shares one trace id.

Every HTTP request starts an `api.request` span. Its trace id is returned in the
`X-Trace-Id` response header (omitted when tracing is disabled) and merged into
each API audit record's `detail.trace_id`, so a response, its audit history and
the NDJSON events can be joined by one id.

When a request queues a turn, the engine keeps that request's span and hands it
to the asynchronous session worker. `engine.turn.start`, `turn.finish`,
`tool.*` and `provider.*` events emitted for the turn therefore share the trace
id returned by the original `POST /v1/sessions/{id}/turns`. The hand-off is
process-local: a turn recovered from SQLite after a restart has no request span
and starts a new trace. Each traced unit also emits `span.start` / `span.end`
with `name` and `dur`.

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
| `tool.result` | `tool`, `call`, `outcome`, `is_error`, `truncated`, `dur`, `code` |
| `tool.error` / `tool.denied` / `tool.cancelled` | same as `tool.result` |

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

## Tests

Instrumentation is covered by deterministic tests that initialize a tracer in a
temporary directory, run the real code path, flush, and assert the NDJSON
contains the expected events with a non-zero trace id:

- `internal/tracing/tracing_test.go` — sink, span propagation, env config, no-op mode
- `internal/api/trace_integration_test.go` — HTTP request trace propagation, `X-Trace-Id`,
  submit → engine/tool correlation, session create/cancel, tool error and audit
  `detail.trace_id` join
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
- `internal/tools/trace_test.go` — tool success, error, denial, cancellation and handler
  context propagation
- `internal/provider/openai/trace_test.go` — non-streaming, streaming and error provider calls
- `internal/engine/recovery_test.go` — startup recovery + worker scheduling events
