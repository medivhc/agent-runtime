# 流式响应与请求取消传播（W-13）

本文说明 turn 执行循环如何把模型流式输出推给 HTTP SSE 客户端，以及
`POST /v1/sessions/{id}/cancel` 如何把取消传播到 running turn 的 provider 请求。
API 契约见 [`docs/API.md`](./API.md) §4.9 / §4.10，设计依据见
[`docs/DESIGN.md`](./DESIGN.md) §8.2 / §9.2。

## 1. 执行模型

```text
POST /turns             engine.Submit
   │                        │
   │  202 {status:queued}   └─ wake ──▶ dispatcher (per process)
   │                                        │
GET /events (SSE)                           ├─ 每 100ms 扫描 queued session
   │                                        └─ 每个 session 最多一个 worker
   │                                              │
   │                                              ├─ ClaimNextTurn:
   │                                              │    turn=queued→running
   │                                              │    session→running
   │                                              │    user message 落库
   │                                              │
   │   message.delta ◀── ChatStream(yield) ◀──────┤
   │   tool.started  ◀── Registry.Invoke ─────────┤
   │   tool.finished ◀────────────────────────────┤
   │   turn.finished ◀── FinishTurn ──────────────┘
   │                        session→idle
   └─ 断线后 GET /messages?after_seq= 补齐
```

要点：

- **一个 session 同时最多一个 running turn**；worker 串行 claim，队列顺序由 `turn.seq`
  保证。多个 session 并行，受 `limits.max_concurrent_sessions`（默认 8）全局背压限制。
- worker 只由 `engine.Start` 启动。未配置 provider 时引擎保持“只恢复、不执行”模式，
  提交的 turn 会留在队列中，避免误调用模型。
- SSE 事件带 per-session 单调 `id:`。客户端断线后可带 `Last-Event-ID` 重连，hub 会
  回放最近 256 个事件；超出窗口（响应头 `X-SSE-Replay-Truncated: true`）或进程重启后，
  用 `GET /messages?after_seq=` 从持久化消息补齐（与 DESIGN 一致）。
- 事件通过 `engine.EventSink` 交给 API 的 `eventHub`。hub 对每个订阅者使用有界缓冲，
  慢客户端丢事件而不是阻塞 turn；丢失的事件仍可从 replay 窗口补回。
- 每次模型调用在 `provider_calls` 留一条记录（请求/响应快照经 `BasicRedactor` 脱敏），
  `GET /v1/sessions/{id}` 的 `usage` 由这些记录聚合。

## 2. SSE 事件

| 事件 | 触发点 | data |
|---|---|---|
| `turn.started` | 提交入队（`queued`）与 worker 领取（`running`） | `turn_id`、`status`、`at` |
| `message.delta` | provider 流式文本增量 | `turn_id`、`text`、`at` |
| `tool.started` | 开始执行一个 tool call | `turn_id`、`tool_call_id`、`name`、`at` |
| `tool.finished` | 工具成功/失败/拒绝/取消 | `turn_id`、`tool_call_id`、`name`、`status`、`duration_ms`、`at`，失败时含 `error_code` |
| `turn.finished` | turn 进入终态 | `turn_id`、`status`、`finish_reason`、`error_code`、`at` |

`status` 取值：工具为 `succeeded` / `failed` / `denied` / `cancelled`；turn 为
`completed` / `failed` / `cancelled` / `interrupted`（恢复流程写入）。

### 事件顺序示例

```text
id: 1
event: turn.started
data: {"turn_id":"turn_x","status":"queued","at":"..."}

id: 2
event: turn.started
data: {"turn_id":"turn_x","status":"running","at":"..."}

id: 3
event: message.delta
data: {"turn_id":"turn_x","text":"正在检查","at":"..."}

id: 4
event: message.delta
data: {"turn_id":"turn_x","text":"配置","at":"..."}

id: 5
event: tool.started
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"read_file","at":"..."}

id: 6
event: tool.finished
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"read_file","status":"succeeded","duration_ms":3,"at":"..."}

id: 7
event: turn.finished
data: {"turn_id":"turn_x","status":"completed","finish_reason":"stop","at":"..."}
```

心跳仍为注释行（`: keepalive`），客户端应忽略。

订阅者的实时缓冲不小于回放窗口（256 条）：重连时 handler 先写回放事件，期间新发布的
事件会先进入缓冲，因此只要事件仍在回放窗口内，就不会因为“回放尚未写完”而丢失。
超出窗口的突发仍按慢客户端处理，可用 `Last-Event-ID` 重连或 `/messages?after_seq=`
补齐。

断线重连示例：

```bash
# 第一次连接读到 id: 4 后网络中断
curl -N -H "Authorization: Bearer $TOKEN" \
  -H 'Last-Event-ID: 4' \
  "$BASE/v1/sessions/$SID/events"
# 依次收到 id: 5、6、7（窗口内不重不漏）
```

`after_event_id` 查询参数是给无法设置请求头的 curl 客户端的等价写法：

```bash
curl -N -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/$SID/events?after_event_id=4"
```

## 3. 取消传播

取消链路：

```text
POST /v1/sessions/{id}/cancel
  └─ engine.Cancel
       ├─ 取消该 session 所有 running turn 的 context
       │     └─ provider ChatStream → http.NewRequestWithContext
       │        （工具执行同样收到该 ctx）
       ├─ 等待 worker 落盘终态（上限 5s）
       ├─ session.CancelQueued: queued→cancelled
       └─ 返回 {"cancelled_turns": running + queued}
```

行为约定：

- running turn 收到 `ctx.Done()` 后不再产生新的 assistant 文本/工具调用；该边界由引擎
  强制执行：即使 provider 忽略自己的 context 并在取消后继续 yield，`message.delta`
  也会被丢弃。已经推给客户端的 delta 不回滚，并以部分 `assistant` 消息落库，断线后
  用 messages 可补齐。
- provider 在流式过程中失败同样保留已流出文本，turn 落盘 `failed` 并带归一化
  `error_code`（`auth` / `rate_limit` / `server` / `timeout` / ...）。
- assistant 消息里已声明但未执行的 tool call 会补一条
  `role=tool`、内容 `{"error":"cancelled"}` 的合成结果，保证历史消息组完整
  （DESIGN §9.5），下一条用户消息不会因孤立 tool call 被 provider 拒绝。
- turn 落盘为 `cancelled`，session 回到 `idle`；`POST /cancel` 不把 session 置为
  `cancelled`。
- 进程收到 `SIGINT`/`SIGTERM` 时 `engine.Start` 退出路径同样取消所有 running turn，
  并等待最多 5s 让 worker 落盘。
- 模型调用可重试错误（429/5xx/超时）由 provider 内部重试；一旦开始流式输出则不再
  重试整个请求，中断按 `failed`/`cancelled` 处理。
- 取消与 worker 领取并发时不会漏取消：`engine.Cancel` 先递增 session generation 并
  阻止 dispatcher 启动新 worker，再循环取消 running/queued turn；循环会一直观察到
  该 session 的 worker 退出，覆盖 `ClaimNextTurn` 已成功但 `runningTurn` 尚未注册的
  窗口。旧 worker 在 `ClaimNextTurn` 返回后会检查 generation，把刚领到的 turn 直接
  落盘为 `cancelled`。API 返回前会等待旧 worker 退出，因此 `cancelled_turns` 覆盖
  running 与 queued。
- 提交 turn 时 `turn.started(status=queued)` 由 `engine.Submit` 在唤醒 dispatcher
  之前同步发布，worker 的 `status=running` 不可能反超；并发提交时事件 id 顺序稳定。
- 流式响应异常会归一化为 `provider.Error`：非 2xx、`200 + application/json`、SSE
  内嵌 `error` 对象、非法 SSE、流在 `finish_reason`/`[DONE]` 前结束分别映射到
  `auth`/`rate_limit`/`server`/`timeout`/`unavailable`/`bad_request` 等类别；在首个
  delta 之前失败才会重试。

## 4. 配置

`serve` 仅在配置了 provider 时才启动 turn loop：

```bash
export AGENT_RUNTIME_PROVIDER_BASE_URL=https://api.openai.com/v1
export AGENT_RUNTIME_PROVIDER_API_KEY_ENV=OPENAI_API_KEY
export OPENAI_API_KEY=sk-...
agent-runtime serve
```

- `AGENT_RUNTIME_PROVIDER_TYPE` 目前支持 `openai`（OpenAI 兼容 Chat Completions）。
- `AGENT_RUNTIME_PROVIDER_BASE_URL` 为空时引擎只做崩溃恢复，不执行 turn。
- 超时与重试策略（配置文件或环境变量，二者等价）：
  - `provider.timeout` / `AGENT_RUNTIME_PROVIDER_TIMEOUT`，默认 `120s`，覆盖整个请求
    包括流式 body；
  - `provider.max_retries` / `AGENT_RUNTIME_PROVIDER_MAX_RETRIES`，默认 `4`，设为
    `0` 表示禁用重试；
  - `provider.retry_backoff` / `AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF`，默认 `500ms`；
  - `provider.retry_max_backoff` / `AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF`，默认
    `8s`。
- 工具循环注册内置 `read_file` / `write_file` / `list_dir`，工作区取 session.workspace。
- 引擎上限来自 config/limits：`max_context_bytes`、`max_tool_result_bytes`；
  单 turn 默认最多 16 步（`engine.Config.MaxStepsPerTurn`）。
- 每次 `ChatStream` 成功/失败都会写 `provider_calls`（含 tokens、cost、latency、
  error_code）；写审计和写 usage 都使用脱离取消的短超时上下文。
- 构造 provider 后，HTTP 请求上下文即取消传播边界，详见
  [`internal/provider/openai/stream.go`](../internal/provider/openai/stream.go)。

## 5. 测试

确定性契约测试位于
[`internal/api/stream_contract_test.go`](../internal/api/stream_contract_test.go)、
[`internal/api/sse_sequence_contract_test.go`](../internal/api/sse_sequence_contract_test.go)、
[`internal/api/cancel_contract_test.go`](../internal/api/cancel_contract_test.go) 与
[`internal/api/idempotency_conflict_contract_test.go`](../internal/api/idempotency_conflict_contract_test.go)：

| 测试 | 断言 |
|---|---|
| `TestContractStreamingTurn` | 订阅 SSE → 提交 turn → 拼接 `message.delta` 得到完整文本；`turn.finished=completed/stop`；assistant 消息落库；session usage 汇总；session 回 `idle` |
| `TestContractSSETextEventSequence` | 事件顺序固定为 `turn.started(queued)` → `turn.started(running)` → `message.delta*` → `turn.finished`；id 连续；终态后无该 turn 事件 |
| `TestContractSSEToolEventSequence` | 工具循环中 `tool.started`/`tool.finished` 按 call id 配对且顺序正确，`turn.finished` 最后 |
| `TestContractSSEReconnectAfterBreak` | 读到首个 delta 后断开连接；turn 继续完成；用 `Last-Event-ID` 重连，校验事件 id 连续、文本无缺口、`turn.finished` 可回放、落盘 assistant 一致 |
| `TestContractSSERejectsInvalidLastEventID` | 非法 `Last-Event-ID` 返回 400 + 统一错误体 |
| `TestContractCancelPropagatesToProvider` | provider 在首个 delta 后阻塞；`POST /cancel` 返回 `cancelled_turns>=1`；provider 观察到 ctx 取消；部分 assistant 文本落库；turn 落盘 `cancelled`；session 回 `idle`；SSE 收到该 turn 的 `turn.finished` |
| `TestContractCancelStopsLateProviderOutput` | provider 忽略取消并尝试继续输出；取消后不再出现 `message.delta`，落库只含取消前文本 |
| `TestContractCancelQueuedTurnProducesNoOutput` | running+queued 同时取消；queued turn 无 running/delta/assistant 输出，`cancelled_turns` 覆盖两者 |
| `TestContractTurnFailureSurfacesErrorCode` | provider 返回 `rate_limit` → turn `failed`、`error_code=rate_limit`、SSE 一致 |
| `TestContractToolLoopEndToEnd` | write_file → read_file → 最终答复；文件内容、消息顺序、tool 结果、usage、审计链全部断言 |
| `TestCancelCountsRunningAndQueuedTurns` | 1 个 running + 2 个 queued turn 取消后全部落盘 `cancelled`，返回值覆盖 3 个 turn，session 回 `idle` |
| `TestChatStreamApplicationJSONFailsClearly` / `TestChatStreamEmbeddedErrorPayload` | 200 JSON 响应与 SSE 内嵌 error 对象归一化为明确的 provider 错误，不无限等待 |

测试 harness 通过 `startInProcessWith(t, provider, tools)` 注入脚本化 provider，
使用真实 SQLite、session manager 与 HTTP 路由，不依赖外部模型。

运行：

```bash
go test ./internal/api -run 'TestContractStreamingTurn|TestContractCancelPropagatesToProvider' -v
go test -race ./internal/api ./internal/session ./internal/tools
```
