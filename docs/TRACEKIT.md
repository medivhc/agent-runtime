# TRACEKIT — agent-runtime 接入包

> 依赖：`medivhc/tracekit v0.5.0`（`replace` 到 `github.com/medivhc/tracekit`）
> 基线：`origin/main`（P44）
> 状态：已接入进程、会话/turn、引擎、工具、provider、存储与 HTTP API；进程根 span 统一进程内 trace（P49）

本文是 tracekit 接入包的入口说明；逐事件的字段目录、级别约定与测试清单以
[`tracing.md`](tracing.md) 为准，Prometheus 指标见
[`observability.md`](observability.md)。

## 1. 接入点

| 模块 | 文件 | 事件 |
| --- | --- | --- |
| 进程生命周期 | `cmd/agent-runtime/main.go` | `process.start` / `process.stop` |
| 会话 / turn | `internal/session/manager.go` | `session.*`、`turn.*` |
| 工具调用 | `internal/tools/invoke.go` | `tool.*` |
| provider | `internal/provider/openai/client.go`、`stream.go` | `provider.*` |
| 引擎调度 / 取消 | `internal/engine/` | `engine.*` |
| HTTP API / SSE | `internal/api/api.go`、`internal/api/sse.go` | `api.*` |
| 存储 / 恢复 | `internal/store/` | `store.*` |
| 初始化 / 环境变量 | `internal/tracing/tracing.go` | 进程级 tracer 与进程根 span |

`internal/tracing` 是 nil-safe facade：未初始化、`AGENT_TRACE=off` 或关闭后，
`Init`/`Start`/`Event`/`End`/`Flush`/`Close` 都是 no-op，调用点不需要判空。
事件先进入内存 ring buffer，后台 goroutine 落成 NDJSON 分段，热路径不等待磁盘。

## 2. 配置

| 环境变量 | 默认 | 说明 |
| --- | --- | --- |
| `PLTN_TRACE` / `AGENT_TRACE` | 开 | `off` / `false` / `0` / `no` 关闭；`PLTN_` 优先 |
| `PLTN_TRACE_DIR` / `AGENT_TRACE_DIR` | `./out` | NDJSON 分段目录；生产建议 `/var/log/tracekit/agent-runtime`；也接受 `PLTN_TRACE_PATH` |
| `PLTN_TRACE_LEVEL` / `AGENT_TRACE_LEVEL` | `info` | `trace` / `debug` / `info` / `warn` / `error` / `fatal` |
| `PLTN_TRACE_CAPACITY` / `AGENT_TRACE_CAPACITY` | `65536` | ring 容量，非 2 的幂会向上取整 |

`PLTN_TRACE*`（含模块作用域 `PLTN_AGENT_TRACE_*`）优先于历史 `AGENT_TRACE*`；
同一变量同时存在时取第一个非空值。分段文件名为
`tracekit-<start-unix-ns>-<seq>.ndjson`。`GET /api/trace/tail?lines=200` 以
`text/plain` 返回当前活动 tracer 目录最近的非空 NDJSON 行（未开启追踪时为空响应）。

## 3. 进程生命周期

`cmd/agent-runtime` 的 `run()` 对 `serve`、`run`、`replay`、`doctor`、`token`、
`service` 六个子命令初始化 tracer，并写一对生命周期事件：

| 事件 | 级别 | 字段 | 时机 |
| --- | --- | --- | --- |
| `process.start` | info | `command`、`version`、`commit` | tracer 初始化成功后、执行子命令前 |
| `process.stop` | info | `command`、`version`、`commit`、`dur` | 子命令返回后、`tracing.Close()` 前 |

`process.stop` 由 `run()` 的 deferred teardown 发出，因此覆盖：

- 子命令正常返回（如 `token list`、`doctor` 全项通过）；
- 子命令返回错误（flag/配置/存储/provider 失败）；
- `serve` 的优雅关闭：`SIGTERM`/`SIGINT` 取消根 context，HTTP server 和 engine
  结束后从同一路径返回；
- Windows service 的 SCM stop/shutdown（`serveWithContext`）。

`dur` 是从 `tracing.Init` 之前开始计的进程存活时间（含 tracer 启动）。事件先于
`Close()` 写入，因此退出时不会因为先关 writer 而丢掉 `process.stop`。

```text
{"level":"info","event":"process.start","kv":{"command":"serve","version":"...","commit":"..."}}
{"level":"info","event":"process.stop","kv":{"command":"serve","version":"...","commit":"...","dur":...}}
```

`Init` 创建名为 `agent-runtime` 的进程根 span，并在 `Close()` 时先写根 span 的
`span.end` 再关闭 writer。`process.start`/`process.stop` 与所有无上下文 span 的
`tracing.Event` 都挂在根 span 上；顶层 `tracing.Start` 在没有父 span 时也以根
span 为父（同时保留调用方的 context 值与取消），所以进程事件与 API、session、
engine、tool、provider 业务事件共享同一个 trace id，并通过各自子 span 的
`parent` 保留层次关系。

## 4. 事件类别

| 类别 | 关键事件 | 详细目录 |
| --- | --- | --- |
| 进程 | `process.start`、`process.stop` | 本文 §3 |
| HTTP API / SSE | `api.request`、`api.panic`、`api.sse.subscribe`/`disconnect`/`drop` | [`tracing.md`](tracing.md) §HTTP API |
| 会话 / turn | `session.create`、`session.status`、`session.cancel`、`session.recover`、`turn.enqueue`、`turn.claim`、`turn.finish` | [`tracing.md`](tracing.md) §Session |
| 引擎 | `engine.start`、`engine.worker.*`、`engine.turn.start`、`engine.cancel`、`engine.recover` | [`tracing.md`](tracing.md) §Engine |
| 工具 | `tool.call`、`tool.result`、`tool.error`/`denied`/`cancelled`、`tool.limit` | [`tracing.md`](tracing.md) §Tool calls |
| Provider | `provider.request`、`provider.retry`、`provider.response`、`provider.error` | [`tracing.md`](tracing.md) §Provider calls |
| 存储 | `store.provider_call.*`、`store.usage`、`store.recover` | [`tracing.md`](tracing.md) §Store |

调用链通过 `context.Context` 传递 span：每个顶层 span 都是进程根 span 的子 span，
异步 turn 沿用提交请求的 span（进程内交接），重启后恢复的 turn 也挂在同一进程根
trace 下。

## 5. 查询

```bash
TRACE_DIR=/var/log/tracekit/agent-runtime

tracekit query --dir "$TRACE_DIR" --event 'process.*'
tracekit query --dir "$TRACE_DIR" --event 'tool.*' --level warn
tracekit query --dir "$TRACE_DIR" --trace 0x<trace-id> --format text
tracekit stats --dir "$TRACE_DIR" --by event --top 20
tracekit tail  --dir "$TRACE_DIR" -f --level error
```

## 6. 测试

```bash
go test ./cmd/agent-runtime ./internal/tracing ./internal/api \
  ./internal/session ./internal/tools ./internal/provider/openai \
  ./internal/store ./internal/engine -count=1
```

- `cmd/agent-runtime/process_trace_test.go`：`run()` 在成功和错误路径都落
  `process.start` + `process.stop`，字段为 `command`/`version`/`commit`/`dur`，
  且 stop 在 start 之后、与 start 共享进程 trace；serve 集成测试走真实 HTTP
  session 创建与 engine 恢复事件，断言它们与 `process.*`、`X-Trace-Id` 同一 trace；
- `internal/api/trace_integration_test.go`：HTTP/session/engine/tool 四类关键
  事件共享 trace id，并与 `X-Trace-Id`、审计 `detail.trace_id` 对齐；
- `internal/tracing/tracing_test.go`：NDJSON 落盘、进程根 span 共享 trace 与
  父子 span 传播、env 配置、no-op 与重初始化；
- `internal/docs/docs_test.go` / `tracing_fields_test.go`：事件目录和字段名与代码
  双向校验。

## 7. 升级提示

tracekit `v0.5.0` 的评估（依赖、API 差异、验证结果）见
[`p44-tracekit-v05-upgrade.md`](p44-tracekit-v05-upgrade.md)。当前分支仍固定在
`v0.5.0`，升级时同时更新 `go.mod` 的 `require` 与 `replace` 以及 `go.sum`。

## 8. 数据红线

不得写入 trace：prompt、模型输出、工具参数/结果、文件内容、API token/key、
证书私钥、完整凭据或用户敏感数据。允许写入：session/turn/call id、工具名、
provider/model 名、状态、计数、布尔值、耗时、脱敏或截断后的错误文本
（`tracing.Err` 最多 160 字节）。
