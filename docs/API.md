# agent-runtime HTTP API

> 状态：**已实现并随 `go test ./...` 校验**。
>
> 本文是当前 `internal/api` 的行为契约。可执行测试见
> [`internal/api/contract_test.go`](../internal/api/contract_test.go)、
> [`internal/api/e2e_contract_test.go`](../internal/api/e2e_contract_test.go)、
> [`internal/api/stream_contract_test.go`](../internal/api/stream_contract_test.go)、
> [`internal/api/contract_errors_test.go`](../internal/api/contract_errors_test.go)、
> [`internal/api/fail_test.go`](../internal/api/fail_test.go)；
> 端到端说明见 [`docs/e2e.md`](e2e.md)。文档与实际路由、错误码的一致性由
> [`internal/docs/docs_test.go`](../internal/docs/docs_test.go) 守护。
>
> 快速上手与错误处理示例见 [`docs/quickstart.md`](quickstart.md)。

## 1. 总览

| 项 | 取值 |
|---|---|
| Base URL | `http://127.0.0.1:7419`（默认，仅 loopback） |
| API 版本 | 路径前缀 `/v1` |
| 鉴权 | `Authorization: Bearer <api-token>`，**所有** `/v1/*` 端点都要求 |
| 请求类型 | `application/json; charset=utf-8` |
| 响应类型 | `application/json; charset=utf-8`（SSE 为 `text/event-stream`） |
| 请求体上限 | 默认 1 MiB（`limits.max_request_body_bytes`） |
| 时间格式 | RFC3339Nano，UTC |
| ID 形式 | `ses_...` / `turn_...` / `msg_...` / `call_...`；对调用方不透明 |

实际注册 **11 条路径、13 个 method-route**：

```text
GET    /v1/healthz
GET    /v1/version
POST   /v1/sessions
GET    /v1/sessions
GET    /v1/sessions/{id}
POST   /v1/sessions/{id}/turns
GET    /v1/sessions/{id}/turns
GET    /v1/sessions/{id}/messages
GET    /v1/sessions/{id}/events
POST   /v1/sessions/{id}/cancel
POST   /v1/sessions/{id}/complete
GET    /v1/sessions/{id}/audit
GET    /v1/audit/verify
```

> DESIGN §8.2 按“操作”计为 13 项；实现把 `GET/POST /v1/sessions` 与
> `GET/POST /v1/sessions/{id}/turns` 分别放在同一条路径上，因此是 11 条路径、13 个
> method-route。

### 1.1 鉴权

- `serve` 首次启动时生成 `<data_dir>/api-token`（`0600`）。
- 所有 `/v1/*` 请求（包括 `/v1/healthz`、`/v1/version`、未知路由）都要带 Bearer token。
- token 缺失或错误返回 `401 unauthorized`，并带 `WWW-Authenticate: Bearer realm="agent-runtime"`。
- 比较使用常量时间比较；token 不会出现在日志、审计 detail 或错误消息中。

```bash
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz"
```

### 1.2 请求处理约定

- JSON 使用严格解码：未知字段、多个顶层 JSON 值、非法 JSON 都返回 `400 invalid_request`。
- 请求体超过上限返回 `413 payload_too_large`。
- 未知路由返回 `404 not_found`；方法不匹配返回 `405 method_not_allowed` 并带 `Allow` 头。
- 这两类错误和业务错误都使用同一错误体，不使用 Go `ServeMux` 的纯文本。

错误体：

```json
{
  "error": {
    "code": "session_not_found",
    "message": "session not found",
    "retryable": false
  }
}
```

| 字段 | 含义 |
|---|---|
| `code` | 稳定、适合程序判断的错误码（见 §6）。 |
| `message` | 已脱敏、可直接展示的文本。 |
| `retryable` | 是否可以用相同请求重试。仅 `503 unavailable` 当前为 `true`。 |

### 1.3 分页

| 端点 | 参数 | 默认/上限 | 响应游标 |
|---|---|---|---|
| `GET /v1/sessions` | `status`、`limit`、`after` | 默认 50，最大 200 | `next_after`（session id） |
| `GET /v1/sessions/{id}/turns` | `limit`、`after_seq` | `limit<=0` 表示不限制 | `next_after_seq` |
| `GET /v1/sessions/{id}/messages` | `limit`、`after_seq` | `limit<=0` 表示不限制 | `next_after_seq` |
| `GET /v1/sessions/{id}/audit` | `limit`、`after_seq` | `limit<=0` 表示不限制 | `next_after_seq` |

- 排序：sessions 按 `updated_at DESC, id DESC`；turns/messages/audit 按 `seq ASC`。
- 只有 `limit > 0` 且本次返回条数恰好等于 `limit` 时才包含 `next_after*`。
- 游标原样回传；`after` 指向不存在的 session 会返回 `404 session_not_found`。
- 非 sessions 列表不设最大 `limit`；对大数据集请显式传 `limit`，避免一次拉取全部。
- sessions 的 `limit` 请传 `1..200`。传 `0` 时服务端按 50 返回，但不会附带游标；传
  `>200` 时服务端按 200 返回，但游标判断使用原始 `limit`，因此可能没有 `next_after`。
- `GET /v1/sessions?status=` 的过滤发生在取回当前页之后。若当前页被过滤后条数不足
  `limit`，响应不会包含 `next_after`。需要完整遍历时请不带 `status` 分页后在客户端过滤。

### 1.4 幂等

`Idempotency-Key` 只作用于两个 POST：

- `POST /v1/sessions`
- `POST /v1/sessions/{id}/turns`

精确语义：

| 情况 | 行为 |
|---|---|
| 未带 key / key 为空 | 正常处理，不保证幂等。 |
| 首次请求状态码 `< 500` | 记录 method、path、body 哈希、状态码、响应体，保留 24 小时。 |
| 同 key + 同 method/path + 同 body | 直接重放首次响应（状态码与 body 相同），并写 `idempotency.replay` 审计。 |
| 同 key + 不同 body | `409 idempotency_conflict`。 |
| 同 key 用在另一个端点 | 同样视为冲突（key 是全局的，不按端点隔离）。 |
| 首次请求返回 `5xx` | 不记录，可安全重试。 |
| key 过期 | 删除旧记录后重新处理。 |

```bash
curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: nexus-task-t-123-attempt-1" \
  -d '{"provider":"openai","model":"gpt-4o-mini","workspace":"/tmp/ws"}'
```

注意：首次响应即使是 `400`/`404`/`409` 也会被缓存（只要 `<500`）。重试前请确认请求体
完全一致；不确定时换一个新的 key。

## 2. 端点

### 2.1 `GET /v1/healthz`

存活检查，不查询数据库。

```bash
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz"
```

**200**

```json
{"status":"ok"}
```

### 2.2 `GET /v1/version`

**200**

```json
{
  "schema_version": 1
}
```


### 2.3 `POST /v1/sessions`

创建会话。

请求：

```json
{
  "title": "修一个 bug",
  "provider": "openai",
  "model": "gpt-4o-mini",
  "system_prompt": "你是一个谨慎的工程师。",
  "workspace": "/home/me/ws/project",
  "metadata": {"source": "nexus", "task_id": "t-123"}
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `provider` | 是 | 非空；当前只有 `openai` 适配器。 |
| `model` | 是 | 非空；turn 执行时使用这个模型名。 |
| `workspace` | 是 | 非空；文件工具只能访问该目录内部。 |
| `title` | 否 | 会话标题。 |
| `system_prompt` | 否 | 作为 system 消息加入上下文。 |
| `metadata` | 否 | 任意 JSON 对象，原样持久化/返回。 |

**201 Created**：

```json
{
  "id": "ses_0123456789abcdef",
  "title": "修一个 bug",
  "status": "idle",
  "provider": "openai",
  "model": "gpt-4o-mini",
  "system_prompt": "你是一个谨慎的工程师。",
  "workspace": "/home/me/ws/project",
  "metadata": {"source": "nexus", "task_id": "t-123"},
  "created_at": "2026-12-12T08:00:00.123456789Z",
  "updated_at": "2026-12-12T08:00:00.123456789Z"
}
```

错误：`400 invalid_request`（必填缺失/未知字段）、`413 payload_too_large`、
`409 idempotency_conflict`。

### 2.4 `GET /v1/sessions`

列表。

```bash
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions?limit=20&status=idle"
```

**200**

```json
{
  "sessions": [
    {
      "id": "ses_0123456789abcdef",
      "title": "修一个 bug",
      "status": "idle",
      "provider": "openai",
      "model": "gpt-4o-mini",
      "workspace": "/home/me/ws/project",
      "created_at": "2026-12-12T08:00:00.123456789Z",
      "updated_at": "2026-12-12T08:00:00.123456789Z"
    }
  ],
  "next_after": "ses_0123456789abcdef"
}
```

- `status` 必须是 `idle`、`running`、`paused`、`completed`、`failed`、`cancelled` 之一，
  否则 `400 invalid_request`。
- 只有 `limit > 0` 且返回条数等于 `limit` 时才出现 `next_after`。
- 列表项不包含 `usage`；需要 usage 请请求详情。

### 2.5 `GET /v1/sessions/{id}`

会话详情 + usage 汇总。

**200**：在创建响应的字段之外，总是包含 `usage`：

```json
{
  "id": "ses_0123456789abcdef",
  "title": "修一个 bug",
  "status": "idle",
  "provider": "openai",
  "model": "gpt-4o-mini",
  "workspace": "/home/me/ws/project",
  "created_at": "2026-12-12T08:00:00.123456789Z",
  "updated_at": "2026-12-12T08:05:00.123456789Z",
  "usage": {
    "prompt_tokens": 1234,
    "completion_tokens": 567,
    "cached_tokens": 0,
    "reasoning_tokens": 0,
    "total_tokens": 1801,
    "cost_usd": 0.0123
  }
}
```

- `usage` 由该会话所有 `provider_calls` 聚合；没有模型调用时各项为 0。
- `total_tokens = prompt_tokens + completion_tokens`。
- `parent_session` 与 `completed_at` 仅在存在时出现。
- `404 session_not_found`。

### 2.6 `POST /v1/sessions/{id}/turns`

提交用户输入并异步执行；不等待模型完成。

```bash
curl -sS -X POST "$BASE/v1/sessions/ses_0123456789abcdef/turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: turn-1" \
  -d '{"input":"在工作区写入 hello.txt，然后告诉我结果"}'
```

请求：

```json
{"input":"在工作区写入 hello.txt，然后告诉我结果"}
```

**202 Accepted**

```json
{
  "turn_id": "turn_0123456789abcdef",
  "status": "queued",
  "queue_position": 0
}
```

- `input` 不能为空白；否则 `400 invalid_request`。
- `queue_position` 从 0 开始，只统计同会话中排在该 turn 前面的 queued turn。
- 每会话 queued turn 上限固定为 8；超限 `409 queue_full`。
- 会话处于 `completed`/`cancelled`/`failed` 时 `409 session_terminal`。
- `404 session_not_found`。
- 未配置 provider 时 turn 会保持 `queued`，直到配置并重启服务后由 dispatcher 继续执行。

### 2.7 `GET /v1/sessions/{id}/turns`

```bash
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_0123456789abcdef/turns?limit=50&after_seq=0"
```

**200**

```json
{
  "turns": [
    {
      "id": "turn_0123456789abcdef",
      "session_id": "ses_0123456789abcdef",
      "seq": 1,
      "status": "completed",
      "input": "在工作区写入 hello.txt，然后告诉我结果",
      "finish_reason": "stop",
      "queued_at": "2026-12-12T08:00:01.000000000Z",
      "started_at": "2026-12-12T08:00:01.010000000Z",
      "finished_at": "2026-12-12T08:00:01.900000000Z"
    }
  ]
}
```

turn 状态：`queued`、`running`、`completed`、`failed`、`cancelled`、`interrupted`。

`finish_reason`：`stop`、`tool_calls`、`length`、`content_filter`、`error`；达到引擎单 turn
步数上限时为 `max_steps`。失败时另有 `error_code` / `error_message`。`404 session_not_found`。

### 2.8 `GET /v1/sessions/{id}/messages`


响应头：

```text
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive
```

事件：

```text
id: 1
event: turn.started
data: {"turn_id":"turn_x","status":"queued","at":"2026-12-12T08:00:01.000000000Z"}

event: turn.started
data: {"turn_id":"turn_x","status":"running","at":"2026-12-12T08:00:01.010000000Z"}

id: 2
event: message.delta
data: {"turn_id":"turn_x","text":"正在检查","at":"2026-12-12T08:00:01.100000000Z"}

id: 3
event: tool.started
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"read_file","at":"2026-12-12T08:00:01.200000000Z"}

id: 4
event: tool.finished
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"read_file","status":"succeeded","duration_ms":3,"at":"2026-12-12T08:00:01.203000000Z"}

id: 5
event: turn.finished
data: {"turn_id":"turn_x","status":"completed","finish_reason":"stop","error_code":"","at":"2026-12-12T08:00:02.000000000Z"}
```

| 事件 | data 字段 |
|---|---|
| `turn.started` | `turn_id`、`status`（`queued` 或 `running`）、`at` |
| `message.delta` | `turn_id`、`text`、`at` |
| `tool.started` | `turn_id`、`tool_call_id`、`name`、`at` |
| `tool.finished` | `turn_id`、`tool_call_id`、`name`、`status`、`duration_ms`、`at`；失败时含 `error_code` |
| `turn.finished` | `turn_id`、`status`、`finish_reason`、`error_code`、`at`；持久化失败时含 `persisted:false` |

取值：

- turn `status`：`completed` / `failed` / `cancelled` / `interrupted`。
- tool `status`：`succeeded` / `failed` / `denied` / `cancelled`。
- `error_code`：turn 失败时为 provider 归一化类别（`auth`、`rate_limit`、`server`、
  `timeout`、`bad_request`、`context_length`、`unavailable`、`provider_error`）或内部码；
  正常完成时为空字符串。该字段总是存在。
- `POST /cancel` 额外广播一条没有 `turn_id` 的汇总事件：
  `{"status":"cancelled","cancelled_turns":N,"at":"..."}`，仅当 `N > 0`。


- 每 15 秒发送一行注释 `: keepalive`；客户端应忽略以 `:` 开头的行。
- 每个订阅者有 32 条事件缓冲；慢客户端会**丢事件**而不是阻塞 turn。断线/丢事件后用
  `GET /messages?after_seq=` 补齐。
- 支持 `Last-Event-ID` 断线重连（每会话保留最近 256 个事件，见上）。
- 订阅前会校验会话，不存在返回 `404 session_not_found`。
- 建议先建立 SSE 连接，再提交 turn，避免错过最早的 `turn.started`。

### 2.10 `POST /v1/sessions/{id}/cancel`

取消当前 running turn 与该会话所有 queued turn。

```bash
curl -sS -X POST -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_0123456789abcdef/cancel"
```

**200**

```json
{"cancelled_turns": 2}
```

- `cancelled_turns` = running turn（0 或 1）+ queued turn 数。
- running turn 的 provider 请求 context 会被取消；命令工具收到同一 context 并杀进程组。
- 服务端最多等待约 5 秒，让 worker 落盘终态后再返回。
- 已流出的 assistant 文本保留；未执行的 tool call 补 `{"error":"cancelled"}`。
- turn 落盘为 `cancelled`，session 回到 `idle`。
- 请求体被忽略；`404 session_not_found`。

### 2.11 `POST /v1/sessions/{id}/complete`

标记会话完成。

```bash
curl -sS -X POST -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_0123456789abcdef/complete"
```

**200**：返回更新后的会话对象（不含 usage）：

```json
{
  "id": "ses_0123456789abcdef",
  "title": "修一个 bug",
  "status": "completed",
  "provider": "openai",
  "model": "gpt-4o-mini",
  "workspace": "/home/me/ws/project",
  "created_at": "2026-12-12T08:00:00.123456789Z",
  "updated_at": "2026-12-12T08:10:00.123456789Z",
  "completed_at": "2026-12-12T08:10:00.123456789Z"
}
```

- 完成后不能再提交 turn（`409 session_terminal`）。
- 对已 `completed` 的会话重复调用是幂等的，仍返回 `200`。
- 请求体被忽略；`404 session_not_found`。

### 2.12 `GET /v1/sessions/{id}/audit`

会话审计分页。

```bash
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_0123456789abcdef/audit?limit=50&after_seq=0"
```

**200**

```json
{
  "events": [
    {
      "seq": 1,
      "ts": "2026-12-12T08:00:00.123456789Z",
      "session_id": "ses_0123456789abcdef",
      "actor": "api",
      "action": "session.create",
      "outcome": "ok",
      "target": "ses_0123456789abcdef",
      "detail": {"provider": "openai", "model": "gpt-4o-mini"}
    }
  ],
  "next_after_seq": 1
}
```

常见 action：`api.request`、`session.create`、`session.complete`、`session.cancel`、
`session.recover`、`turn.queued`、`turn.start`、`turn.finish`、`turn.interrupted`、
`tool.start`、`tool.finish`、`idempotency.replay`。

outcome：`ok`、`error`、`cancelled`、`denied`。

- `detail` 在写入前经过脱敏；任何情况下都不应包含凭据值。
- `404 session_not_found`。

### 2.13 `GET /v1/audit/verify`

校验全库审计哈希链。

```bash
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/audit/verify"
```

**200**

```json
{"ok": true, "checked": 42, "broken_seq": 0, "reason": ""}
```

- `ok` 为 false 时，`broken_seq` 指向第一条校验失败的记录，`reason` 说明原因。
- 哈希链只能证明链内记录未被原地篡改；不能发现整个尾部被截断。

## 3. 状态机

会话：

```text
idle ──submit──▶ running ──turn 结束──▶ idle
  │                 └─ turn 失败只影响 turn
  ├─ complete ──────────────────────────▶ completed（终态）
  └─ pause（状态机保留值，API 未暴露）──▶ paused
```

> 数据库和状态机允许 `failed` / `cancelled` / `paused`，但当前 API/engine 不会把会话
> 主动置为这三个状态：turn 失败/取消后会话回 `idle`，`complete` 才进入 `completed`。

turn：

```text
queued ──claim──▶ running ──▶ completed | failed | cancelled | interrupted
```

- 单 turn 失败只影响该 turn，不会把会话置为 `failed`。
- 进程崩溃后重启：`running` turn → `interrupted`，session → `idle`；queued turn 继续执行。
- 恢复不会重新执行工具，详见 [`docs/recovery.md`](recovery.md)。

## 4. 错误码

| `code` | HTTP | 触发条件 | `retryable` |
|---|---|---|---|
| `unauthorized` | 401 | token 缺失/错误 | false |
| `invalid_request` | 400 | 非法 JSON、未知字段、字段缺失、分页参数错误 | false |
| `payload_too_large` | 413 | 请求体超过上限 | false |
| `session_not_found` | 404 | 会话不存在/游标指向不存在的会话 | false |
| `turn_not_found` | 404 | turn 不存在 | false |
| `not_found` | 404 | 未知路由 | false |
| `method_not_allowed` | 405 | 路由存在但方法不支持；响应带 `Allow` | false |
| `idempotency_conflict` | 409 | 同 key 不同 body 或跨端点复用 | false |
| `session_terminal` | 409 | 会话处于 `completed`/`cancelled`/`failed` | false |
| `queue_full` | 409 | 会话 queued turn 已达 8 | false |
| `internal_error` | 500 | 未分类内部错误 | false |
| `unavailable` | 503 | 请求 context 超时 | true |

请求处理失败不会自动重试；只有 `retryable=true` 的错误（当前是 `503`）适合原样重试。
带 `Idempotency-Key` 的 POST 可以安全重试，但必须使用完全相同的请求体。

## 5. 资源与限制

| 项 | 默认/固定值 | 配置 |
|---|---|---|
| 请求体 | 1 MiB | `limits.max_request_body_bytes` |
| 每会话 queued turn | 8 | 固定，无配置项 |
| sessions 列表 | 默认 50，最大 200 | 固定 |
| turns/messages/audit 列表 | 不传 `limit` 时返回全部 | 固定 |
| 同时运行的会话 worker | 8 | `limits.max_concurrent_sessions` |
| 模型上下文 | 1 MiB | `limits.max_context_bytes` |
| 单个工具结果 | 64 KiB | `limits.max_tool_result_bytes` |
| 单个写入文件 | 16 MiB | `sandbox.max_file_bytes` |
| 命令输出 | 1 MiB/stdout+stderr 各自 | `sandbox.max_output_bytes` |
| 命令超时 | 120s | `sandbox.max_timeout` |
| Provider 超时 | 120s | `provider.timeout` |
| Provider 重试 | 4 次 | `provider.max_retries` |
| Provider 退避 | 500ms 起，8s 上限 | `provider.retry_backoff` / `retry_max_backoff` |
| 每会话 turn 总数 | **未强制执行** | `limits.max_turns_per_session` 仅校验 |

## 6. 可运行示例与错误处理

下面是一个最小的 curl 脚本，演示创建会话、订阅 SSE、提交 turn 与断线补齐：

```bash
set -eu
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419
WS=$(mktemp -d)

curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: readme-session-1" \
  -d "{\"provider\":\"openai\",\"model\":\"gpt-4o-mini\",\"workspace\":\"$WS\"}"

# 另开终端订阅事件：
# curl -sS -N -H "Authorization: Bearer $TOKEN" \
#   -H "Accept: text/event-stream" \
#   "$BASE/v1/sessions/<session-id>/events"

curl -sS -X POST "$BASE/v1/sessions/<session-id>/turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: readme-turn-1" \
  -d '{"input":"在工作区写入 hello.txt，然后告诉我结果"}'

curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/<session-id>/messages?after_seq=0"
```

解析错误体（Go）：

```go
type apiError struct {
    Code      string `json:"code"`
    Message   string `json:"message"`
    Retryable bool   `json:"retryable"`
}

type envelope struct {
    Error *apiError `json:"error"`
}
```

处理建议：

1. `401`：检查 token 文件与 `Authorization` 头。
2. `400`：打印 `message`；常见原因是未知字段或空 `input`。
3. `404`：会话 ID 写错，或列表游标失效。
4. `409 idempotency_conflict`：同 key 请求体不同。换 key 或复用首次请求体。
5. `409 session_terminal`：会话已完成/取消；新建会话。
6. `409 queue_full`：等待已有 turn 执行完或先取消。
7. `413`：缩小请求体或调大 `limits.max_request_body_bytes`。
8. `500`：可查看审计 `api.request` 与服务日志；不要盲目重试非幂等 POST。
9. `503`：`retryable=true`，按指数退避重试；POST 请带 `Idempotency-Key`。
10. SSE 断开：记录已收到的最后一条消息的 `seq`，用
    `GET /messages?after_seq=<seq>` 补齐，再重新订阅。

完整可运行客户端见 [`examples/quickstart/main.go`](../examples/quickstart/main.go)，
教程见 [`docs/quickstart.md`](quickstart.md)。另外三个分主题示例见
[`docs/examples.md`](examples.md)：[`examples/curl`](../examples/curl/README.md)
（纯 curl）、[`examples/sse-client`](../examples/sse-client/README.md)（SSE 客户端）
和 [`examples/resume`](../examples/resume/README.md)（断线后 `messages?after_seq=`
补齐，不使用 `Last-Event-ID`）。

## 7. 契约测试

```bash
# in-process：真实 SQLite + session manager + engine + 确定性 provider
go test ./internal/api -run 'Contract|Fail' -v

# 门禁：跳过即失败（无 skip 分支）
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail' -v

# 黑盒：对已运行实例执行不依赖脚本 provider 的契约项
AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
go test ./internal/api -run Contract -v
```

覆盖：鉴权、404/405、严格 JSON、413、创建/详情/列表、幂等、turns/messages 分页、
SSE、取消传播、provider 错误归一化、工具循环、usage、审计链，以及逐个错误码的
HTTP 状态 / `error.code` / `error.retryable` 断言（`contract_errors_test.go`、
`fail_test.go`）。

  "version": "0.6.0",
  "commit": "f352f8f",
  "build_date": "2026-12-12T01:23:45Z",
| 字段 | 说明 |
|---|---|
| `version` | 二进制版本；当前源码默认是 `dev`。 |
| `commit` | 构建提交；当前 `serve` 传入的也是版本值。 |
| `schema_version` | 已应用的 SQLite 迁移版本。 |
| `build_date` | 发布构建注入的构建时间；本地 `go build` 时为空或占位。 |
按 `seq` 升序返回持久化消息，用于断线补齐。

```bash
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_0123456789abcdef/messages?after_seq=0&limit=100"
```

**200**

```json
{
  "messages": [
    {
      "id": "msg_0123456789abcdef",
      "session_id": "ses_0123456789abcdef",
      "turn_id": "turn_0123456789abcdef",
      "seq": 1,
      "role": "user",
      "content": "在工作区写入 hello.txt，然后告诉我结果",
      "created_at": "2026-12-12T08:00:01.010000000Z"
    }
  ],
  "next_after_seq": 1
}
```

- role 取值为 `system`、`user`、`assistant`、`tool`。
- assistant 消息可能带 `tool_calls[]`；tool 消息带 `name`、`tool_call_id`。
- 工具消息组由服务端保证完整：取消/恢复时会给已声明但未执行的 tool call 补
  `{"error":"cancelled"}` 或 `{"error":"interrupted"}`。
- `404 session_not_found`。

### 2.9 `GET /v1/sessions/{id}/events`（SSE）

实时事件流，**只推送新事件，不做历史回放**。

```bash
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  -H "Accept: text/event-stream" \
  "$BASE/v1/sessions/ses_0123456789abcdef/events"
```
实时事件流。每个事件带 per-session 单调 `id:`；客户端断线后可带
`Last-Event-ID`（或 `?after_event_id=`）重连，服务端回放最近 256 个事件。
超出回放窗口时响应头为 `X-SSE-Replay-Truncated: true`，此时用
`GET /messages?after_seq=` 从持久化消息补齐。
X-Accel-Buffering: no
X-SSE-Replay-Truncated: false（仅截断时为 true）
- 心跳/注释行（以 `:` 开头）允许出现，客户端应忽略。
- **断点续传**：支持标准 `Last-Event-ID` 请求头；`?after_event_id=N` 为其等价形式。
  服务端保留每会话最近 256 个事件，回放 id 严格大于 N 且保持原 id。窗口不足时
  返回 `X-SSE-Replay-Truncated: true`，客户端应以 `messages?after_seq=` 重建。
- 非法 `Last-Event-ID` 返回 **400** `bad_request`。
- **404** `session_not_found`（订阅前校验会话）。
| 测试 | DESIGN 依据 | 断言 |
|---|---|---|
| `TestContractAuthRequired` | §8.1 | 所有端点缺 token/错 token → 401 + 错误体 |
| `TestContractRoutes` | §8.2 | 只读端点路由矩阵、404/405 行为、`session_not_found` |
| `TestContractJSONFallbacks` | §8.2 | 未知路由/方法不匹配返回统一 JSON 错误体 + `Allow` |
| `TestContractHealthAndVersion` | §8.2 | 200、JSON、version/commit/build_date/schema_version |
| `TestContractSessionCreateGetList` | §8.2 | 201、ID 前缀、时间格式、严格解码 |
| `TestContractTurnSubmitAndIdempotency` | §8.1/§8.2/§10.3 | 202、queue_position、同 key 幂等、不同 body 409 |
| `TestContractCancelAndComplete` | §8.3 | cancel→idle、complete 终态 |
| `TestContractAudit` | §4.7/§8.2 | 审计列表、`/audit/verify` 的 `ok` |
| `TestContractSSE` | §8.2 | `text/event-stream`、首事件名合法 |
| `TestContractSSEReconnectAfterBreak` | §4.9 | 断线后 `Last-Event-ID` 回放、事件 id 连续、文本无缺口 |
| `TestContractSSERejectsInvalidLastEventID` | §4.9 | 非法续传 id → 400 + 统一错误体 |
| `TestContractErrorEnvelopeAndLimits` | §4.9/§10.3 | 400/413、统一错误体 |
| `TestContractToolLoopEndToEnd` | §10.3 | write_file→read_file 工具循环、文件落盘、消息顺序、usage、审计链 |
| `TestContractStreamingTurn` | §8.2/§10.3 | SSE delta 拼接、assistant 落库、usage 汇总 |
| `TestContractCancelPropagatesToProvider` | §9.2 | cancel 传播、部分 assistant 文本落库、turn=cancelled |
| `TestContractTurnFailureSurfacesErrorCode` | §4.3/§8.2 | provider 错误归一化为 `error_code`，SSE/落盘一致 |

---

## 8. 已定稿 / 待补齐

**P3 已定稿（实现与契约测试一致）：**

1. `healthz`/`version` 与其他端点一样要求 Bearer token。
2. `provider`/`model`/`workspace` 必填；缺失返回 400。
3. 列表包封：`sessions`/`turns`/`messages`/`events` + `next_after*`。
4. `POST /cancel` 返回 `200 {"cancelled_turns":N}`；`POST /complete` 返回 200 + session。
5. 幂等 key 保留 24h；同 key 不同 body 返回 409 `idempotency_conflict`。
6. `queue_full` 使用 409。
7. usage 字段：`prompt/completion/cached/reasoning/total_tokens` + `cost_usd`。

**W-13 已补齐：**

8. `message.delta` / `tool.started` / `tool.finished` / 正常完成时的 `turn.finished`。
9. running turn 的取消传播（provider HTTP context；沙箱进程组沿用同一 context）。

**P3 已补齐：**

10. 未知路由/方法不匹配统一 JSON 错误体（`not_found` / `method_not_allowed` + `Allow`）。
11. `provider_calls` 记账与 session usage 聚合；provider 失败也保留记录。
12. 审计补全：`session.create` / `session.complete` / `session.cancel` / `tool.start` /
    `tool.finish` / `idempotency.replay`，取消与失败路径同样落审计。
13. 取消/失败时已流出的 assistant 文本落库，避免 SSE 与历史消息不一致。

**W-15 已补齐：**

14. `run_command` 工具与进程级沙箱：argv allowlist、workspace 路径约束、独立进程组、
    超时杀组、输出上限、环境变量过滤、Linux rlimit/Landlock。
15. 未配置 `sandbox.command_allowlist` 时不注册 `run_command`；策略拒绝以 `denied`
    审计 outcome 呈现，不会启动进程。
16. `agent-runtime doctor` 检查数据目录、provider 配置、沙箱能力和 allowlist 状态。

**P6 已补齐：**

17. `Last-Event-ID` 断点续传：每会话保留最近 256 个事件，重连无缺口回放；
    超出窗口以 `X-SSE-Replay-Truncated` 标记并回退到 `messages?after_seq=`。
## 9. 已知边界

- 仅 loopback；`--allow-remote` 只解除监听限制，不提供 TLS。
- `GET /v1/sessions?status=` 的分页过滤有 §1.3 描述的当前页限制。
- turns/messages/audit 不传 `limit` 会返回全部记录，大数据集请分页。
- `limits.max_turns_per_session` 当前不生效。
- `run`/`replay` 是本地 CLI，不经过 HTTP API；`serve` 的会话模型来自创建请求，`run` 使用
  `--model` 或 `provider.model`。
