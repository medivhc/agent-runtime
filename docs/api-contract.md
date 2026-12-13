# agent-runtime API 请求/响应契约（P26 / P27 / P28 / P33 / P34 / P38）

> 状态：**已落地**（2026-12-14，P26 资源字段 + P27 事件/幂等/分页 +
> P28 端点/错误码/终页边界矩阵 + P33 超时/重连语义 +
> P34 全路由方法矩阵、错误路径与 SSE 握手 + P38 API 表面 schema 快照）。
> 可执行契约：
> [`internal/api/contract_p26_test.go`](../internal/api/contract_p26_test.go)（REST 字段）、
> [`internal/api/contract_p27_test.go`](../internal/api/contract_p27_test.go)（SSE、幂等、分页）、
> [`internal/api/contract_p28_test.go`](../internal/api/contract_p28_test.go)（端点矩阵、错误码矩阵、分页终页）、
> [`internal/api/contract_p33_test.go`](../internal/api/contract_p33_test.go)（provider 超时、SSE 重连/坏游标）、
> [`internal/api/contract_p34_test.go`](../internal/api/contract_p34_test.go)（405 矩阵、错误路径、SSE 握手）、
> [`internal/api/contract_p38_test.go`](../internal/api/contract_p38_test.go)（API 表面快照与回归对比）。
> 通用语义、鉴权与完整端点列表见 [`docs/API.md`](./API.md)；设计依据见
> [`docs/DESIGN.md`](./DESIGN.md) 第 8 节。
>
> 本文固定核心端点的**线上字段集合、JSON 类型、ID 前缀和时间格式**。行为语义
> （状态机、幂等、SSE、取消传播）仍以 `docs/API.md` 和契约测试为准。

---

## 1. 覆盖范围

`contract_p26_test.go` 对以下端点做请求/响应形状断言：

| 端点 | 测试 | 断言重点 |
|---|---|---|
| `GET /v1/healthz` | `TestP26ContractHealthAndVersion` | 只有 `status`，值为 `ok` |
| `GET /v1/version` | `TestP26ContractHealthAndVersion` | 四个固定字段与类型 |
| `POST /v1/sessions` | `TestP26ContractCreateSession` | 201、字段回显、`ses_` 前缀、严格 JSON、必填校验 |
| `GET /v1/sessions/{id}` | `TestP26ContractSessionDetailAndList` | 会话字段 + `usage` 六字段 |
| `GET /v1/sessions` | `TestP26ContractSessionDetailAndList` | `sessions` 包封、`next_after`、非法 `status` |
| `POST /v1/sessions/{id}/turns` | `TestP26ContractTurnSubmitAndList` | 202、`turn_id`/`status`/`queue_position` |
| `GET /v1/sessions/{id}/turns` | `TestP26ContractTurnSubmitAndList` | `turns` 包封、turn 字段与 `next_after_seq` |
| `GET /v1/sessions/{id}/messages` | `TestP26ContractMessages` | `messages` 包封、role/seq/时间字段 |
| `GET /v1/sessions/{id}/audit` | `TestP26ContractAuditListAndVerify` | `events` 包封、事件字段、`detail` 为合法 JSON |
| `GET /v1/audit/verify` | `TestP26ContractAuditListAndVerify` | `ok`/`checked`/`broken_seq`/`reason` |
| `POST /v1/sessions/{id}/cancel` | `TestP26ContractCancelAndComplete` | 只有 `cancelled_turns` |
| `POST /v1/sessions/{id}/complete` | `TestP26ContractCancelAndComplete` | 完成态、`completed_at`、重复 complete 幂等 |
| `GET /v1/sessions/{id}/events`（SSE） | `TestContractSSE` / `TestContractSSEReconnectAfterBreak` | 事件名、`text/event-stream`、断点续传；data 字段见 [`API.md` §4.9](./API.md#49-get-v1sessionsideventssse) |
| SSE 文本/tool 事件 data | `TestP27ContractSSETextEventFields` / `TestP27ContractSSEToolEventFields` | 事件名、data 字段集合、`turn_id` 对应、`id` 单调 |
| 幂等重放 | `TestP27ContractIdempotentReplayIdentity` | 字节级重放、冲突错误体、副作用仅一次 |
| 分页边界 | `TestP27ContractPaginationBoundaries` | turns/messages/audit/sessions 游标与跨页不重复 |
| 12 端点成功矩阵 | `TestP28ContractEndpointMatrix` | 状态码、`Content-Type`、顶层字段集合 |
| 错误码矩阵 | `TestP28ContractErrorMatrix` | 401/400/404/405/409/413 覆盖全部 session 路由与 `Allow` |
| 分页终页边界 | `TestP28ContractPaginationBoundaries` | 末页空页、短页无游标、`limit=0`/超大 `limit`、非法参数 |
| 错误与路由 | `TestP26ContractErrorEnvelopeAndRouting` | 404/405/400 统一错误体与 `Allow` 头 |

### 1.1 P28 分页与错误边界

`contract_p28_test.go` 把以下边界固定为契约：

- **会话列表**：`limit<=0` 使用默认值 50，`limit>200` 截断为 200；游标
  `next_after` 等于本页最后一条会话 `id`；短页不带游标；`after` 指向不存在的
  会话返回 `404 session_not_found`。
- **turns / messages / audit**：`limit<=0` 表示不设上限；`limit>0` 且本页装满时
  返回 `next_after_seq`（等于本页最后一条 `seq`）；短页不带游标；`after_seq`
  超过最大 `seq` 返回空数组且无游标；`limit`/`after_seq` 非整数返回
  `400 invalid_request`。
- **错误响应**：所有错误体均为 `application/json`，统一
  `{error:{code,message,retryable}}`；405 响应带 `Allow`，且覆盖
  healthz、sessions、session detail、audit verify 与 SSE events。

### 1.2 P33 超时与重连边界

[`internal/api/contract_p33_test.go`](../internal/api/contract_p33_test.go) 固定
以下三类高频故障的线上语义：

| 场景 | 测试 | 断言重点 |
|---|---|---|
| Provider 超时 | `TestP33ContractProviderTimeoutRecovers` | `turn.finished` 为 `failed`/`error`/`timeout`；落库 turn 的 `error_code=timeout`；会话回到 `idle`；下一次 turn 正常完成（超时不粘滞） |
| 重连回放隔离 | `TestP33ContractSSEReconnectReplayIsolation` | 同一游标重复重连回放完全一致；id 严格 `+1` 递增；会话 B 的事件不会出现在会话 A 的回放中；文本可无损重建 |
| 查询参数续传 | `TestP33ContractSSEResumeByQueryAndBadRequest` | `?after_event_id=N` 与 `Last-Event-ID` 等价；非法 header/query 与负数游标返回 `400 bad_request`（`retryable=false`） |
| 进程重启丢窗口 | `TestP33ContractSSERestartTruncatesReplay` | 新进程用旧 id 续传返回 200 且 `X-SSE-Replay-Truncated: true`，客户端应改走 `messages?after_seq=` |

连接生命周期本身通过 tracekit 事件观测：`api.sse.subscribe` 记录 `after` /
`replayed` / `truncated`，`api.sse.disconnect` 记录 `delivered` / `dur`，
慢消费者丢事件时发 `api.sse.drop`。字段目录见
[`docs/tracing.md`](./tracing.md#http-api)，并由
`TestTracingEventsDocumented` / `TestTracingFieldsDocumented` 做代码/文档一致性守卫。

### 1.3 P34 方法与错误路径补齐

[`internal/api/contract_p34_test.go`](../internal/api/contract_p34_test.go) 补齐
P28 只抽样 5 条路由的 405 覆盖，以及 `POST /turns` 与 `GET /events` 的错误路径和
SSE 握手缺口：

| 场景 | 测试 | 断言重点 |
|---|---|---|
| 全路径 405 | `TestP34ContractMethodMatrix` | 11 条路径（13 个 method 组合）都返回统一错误体与精确、排序后的 `Allow` 头 |
| turns/events 错误路径 | `TestP34ContractSessionRouteErrorPaths` | session 校验先于 body/游标；非法/未知/空 turn 输入为 `400 invalid_request`；404 不泄漏 SSE 头 |
| SSE 握手 | `TestP34ContractSSEHandshakeHead` | 200 + `text/event-stream`、`no-cache`、`keep-alive`、`X-Accel-Buffering: no`，新流不带 truncated 头 |

观测性核对：P33 的 `TestTracingEventsDocumented` 已守事件名；P34 新增
`internal/docs/tracing_fields_test.go` 的 `TestTracingFieldsDocumented`，把每个
事件静态发射的字段（以及 `fields...` 切片）与 `docs/tracing.md` 的字段列逐项
比对。核对时发现 `session.recover` 行漏了 `repaired_tools` / `queued_sessions`，
已补齐；当前所有事件字段与目录一致。

### 1.4 P38 API 表面 schema 快照

[`internal/api/contract_p38_test.go`](../internal/api/contract_p38_test.go) 把公开
HTTP API 的**线上表面**固化成可审阅的 golden：

- [`internal/api/testdata/api-surface.golden.json`](../internal/api/testdata/api-surface.golden.json)
  记录 11 条路径的成功状态码、`Content-Type`、精确 `Allow`、响应 JSON 形状
  （对象字段、数组元素、nullable、`date-time` 标记）、SSE 握手头与事件 data 形状，
  以及 401/400/404/405/409 的代表性错误 envelope。
- 快照只记录**形状**，不记录 token、ID、时间或文本值；RFC3339 时间只标记为
  `date-time`，因此确定性 mock 运行可重复。
- 回归对比：`make contract-surface`（等价于
  `go test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1`）。
- 差异报告：快照漂移时测试失败，并写入
  `out/contract-surface/api-surface-report.json` 与
  `out/contract-surface/api-surface-report.md`，逐条列出新增、删除和变更的叶子
  路径，便于 review 或定位兼容性回归。
- 接受有意变更：先看报告，再执行 `make contract-surface-update`
  （等价于 `UPDATE_API_SURFACE=1 go test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1`）
  并提交更新后的 golden。

P38 与 P26/P28 的关系：P26/P28 断言具体字段集合和状态码，P38 额外提供一份全表面
快照，任何新增/删除字段、类型变化、SSE 事件字段变化或 `Allow` 变化都会形成可读
diff，而不是只留下一条泛化的测试失败。

---

## 2. 通用约定

### 2.1 连接与鉴权

| 项 | 取值 |
|---|---|
| Base URL | `http://127.0.0.1:7419`（默认，仅 loopback） |
| 鉴权 | `Authorization: Bearer <api-token>` |
| 请求类型 | `application/json; charset=utf-8` |
| 响应类型 | `application/json; charset=utf-8` |
| 时间格式 | RFC3339Nano，UTC |
| 请求体上限 | 1 MiB |

所有 `/v1/*` 端点（包括 `GET /v1/healthz`）都要求 Bearer token；`healthz` 只是
不查询数据库。缺失或错误 token 返回 `401 unauthorized`。

### 2.2 JSON 解码

- 请求体使用严格解码：未知字段、重复 JSON 值、类型不匹配均返回
  `400 invalid_request`。
- 请求体超过 `limits.max_request_body_bytes` 返回 `413 payload_too_large`。
- 响应只包含本文列出的字段；可选字段为空时按 `omitempty` 省略，而不是返回
  `null`（显式指针字段如 `completed_at` 也只在其有值时出现）。

### 2.3 标识与时间

- ID 前缀：`ses_`（会话）、`turn_`（轮次）、`msg_`（消息）、`call_`（工具调用）。
- 调用方不应依赖前缀之外的 ID 格式。
- 所有时间字段都是 RFC3339Nano UTC 文本，例如
  `2026-12-13T06:30:00.123456789Z`。

### 2.4 列表包封与分页

| 端点 | 包封 | 游标 |
|---|---|---|
| `GET /v1/sessions` | `{"sessions":[...]}` | `next_after`（session id） |
| `GET /v1/sessions/{id}/turns` | `{"turns":[...]}` | `next_after_seq` |
| `GET /v1/sessions/{id}/messages` | `{"messages":[...]}` | `next_after_seq` |
| `GET /v1/sessions/{id}/audit` | `{"events":[...]}` | `next_after_seq` |

- `next_after*` 仅在请求显式传了**正数** `limit` 且本页恰好装满时返回；字段省略
  表示没有下一页。
- `GET /v1/sessions` 的 `limit` 默认 50、最大 200；其余列表端点的 `limit` 省略或
  `<= 0` 表示不限制。

### 2.5 错误体

所有错误使用同一包封，且只包含以下三个字段：

```json
{
  "error": {
    "code": "session_not_found",
    "message": "session not found",
    "retryable": false
  }
}
```

`code` 供程序判断，`message` 已脱敏、可直接展示，`retryable` 表示调用方能否用相同
请求重试。

---

## 3. 端点契约

### 3.1 `GET /v1/healthz`

存活检查，不查询数据库。

**请求**：无参数、无请求体。

**响应 200**：仅一个字段。

| 字段 | 类型 | 说明 |
|---|---|---|
| `status` | string | 固定为 `ok` |

```json
{"status": "ok"}
```

---

### 3.2 `GET /v1/version`

**请求**：无参数、无请求体。

**响应 200**：

| 字段 | 类型 | 说明 |
|---|---|---|
| `version` | string | 构建版本，例如 `0.8.0` |
| `commit` | string | 构建 commit；未注入时为空串 |
| `build_date` | string | 构建时间；未注入时为空串 |
| `schema_version` | integer | SQLite 迁移版本，`>= 1` |

```json
{
  "version": "0.8.0",
  "commit": "75d2938",
  "build_date": "2026-12-13T00:00:00Z",
  "schema_version": 3
}
```

---

### 3.3 `POST /v1/sessions`

创建会话。

**请求**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `title` | string | 否 | 会话标题 |
| `provider` | string | 是 | 非空；例如 `openai` |
| `model` | string | 是 | 非空；例如 `gpt-5.6-terra` |
| `system_prompt` | string | 否 | 系统提示 |
| `workspace` | string | 是 | 非空；会话工作区 |
| `metadata` | object | 否 | 任意 JSON 对象 |

```json
{
  "title": "修一个 bug",
  "provider": "openai",
  "model": "gpt-5.6-terra",
  "system_prompt": "你是……",
  "workspace": "/home/me/ws/project",
  "metadata": {"source": "nexus", "task_id": "t-123"}
}
```

**响应 201**：

| 字段 | 类型 | 出现条件 | 说明 |
|---|---|---|---|
| `id` | string | 总是 | `ses_` 前缀 |
| `title` | string | 总是 | 回显请求值，可为空串 |
| `status` | string | 总是 | 新建会话为 `idle` |
| `provider` | string | 总是 | 回显请求值 |
| `model` | string | 总是 | 回显请求值 |
| `system_prompt` | string | 非空时 | 回显请求值 |
| `workspace` | string | 总是 | 回显请求值 |
| `client_id` | string | 总是 | 服务端从 token 解析，默认 `default` |
| `metadata` | object | 请求提供时 | 回显请求值 |
| `created_at` | string | 总是 | RFC3339Nano |
| `updated_at` | string | 总是 | RFC3339Nano |

创建响应不包含 `usage`、`parent_session`、`completed_at`。

```json
{
  "id": "ses_...",
  "title": "修一个 bug",
  "status": "idle",
  "provider": "openai",
  "model": "gpt-5.6-terra",
  "system_prompt": "你是……",
  "workspace": "/home/me/ws/project",
  "client_id": "default",
  "metadata": {"source": "nexus", "task_id": "t-123"},
  "created_at": "2026-12-13T06:30:00.123456789Z",
  "updated_at": "2026-12-13T06:30:00.123456789Z"
}
```

**错误**：`400 invalid_request`（未知字段/必填缺失/类型错误）、
`413 payload_too_large`、`409 idempotency_conflict`（带 `Idempotency-Key` 时）。

---

### 3.4 `GET /v1/sessions/{id}`

会话详情，附带 usage 汇总。

**响应 200**：会话字段同 §3.3，另加**总是出现**的 `usage`。会话完成后还会出现
`completed_at`；`parent_session` 当前不经 HTTP 创建，通常不出现。

| `usage` 字段 | 类型 | 说明 |
|---|---|---|
| `prompt_tokens` | integer | `>= 0` |
| `completion_tokens` | integer | `>= 0` |
| `cached_tokens` | integer | `>= 0` |
| `reasoning_tokens` | integer | `>= 0` |
| `total_tokens` | integer | `>= 0` |
| `cost_usd` | number | `>= 0` |

```json
{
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

**错误**：`404 session_not_found`。

---

### 3.5 `GET /v1/sessions`

会话列表。

**查询参数**：

| 参数 | 类型 | 说明 |
|---|---|---|
| `status` | string | 可选；必须是已知会话状态 |
| `limit` | integer | 默认 50、最大 200 |
| `after` | string | 上一页最后一个 session id |

**响应 200**：

| 字段 | 类型 | 出现条件 |
|---|---|---|
| `sessions` | array | 总是 |
| `next_after` | string | 显式分页且本页装满时 |

`sessions[]` 的字段与 §3.3 响应相同；列表项不包含 `usage`。

```json
{
  "sessions": [
    {
      "id": "ses_...",
      "title": "修一个 bug",
      "status": "idle",
      "provider": "openai",
      "model": "gpt-5.6-terra",
      "workspace": "/home/me/ws/project",
      "client_id": "default",
      "created_at": "2026-12-13T06:30:00.123456789Z",
      "updated_at": "2026-12-13T06:30:00.123456789Z"
    }
  ],
  "next_after": "ses_..."
}
```

**错误**：`400 invalid_request`（`status` 或 `limit` 非法）、
`404 session_not_found`（`after` 指向不存在的会话）。

> `status` 过滤在服务端分页之后应用；一页中不匹配的会话会被丢弃，可能少于
> `limit` 且不返回 `next_after`。完整遍历某一状态时请用 `limit=200` 并自行过滤。

---

### 3.6 `POST /v1/sessions/{id}/turns`

提交用户输入，异步入队，不等待模型完成。

**请求**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `input` | string | 是 | 用户输入 |

```json
{"input": "请修复 ..."}
```

**响应 202**：

| 字段 | 类型 | 说明 |
|---|---|---|
| `turn_id` | string | `turn_` 前缀 |
| `status` | string | 固定为 `queued` |
| `queue_position` | integer | 从 0 开始的队列位置，`>= 0` |

```json
{"turn_id": "turn_...", "status": "queued", "queue_position": 0}
```

**错误**：`400 invalid_request`、`404 session_not_found`、
`409 session_terminal` / `queue_full`。

---

### 3.7 `GET /v1/sessions/{id}/turns`

轮次列表，按 `seq` 升序。

**查询参数**：`limit`、`after_seq`。

**响应 200**：

| 字段 | 类型 | 出现条件 |
|---|---|---|
| `turns` | array | 总是 |
| `next_after_seq` | integer | 显式分页且本页装满时 |

`turns[]` 字段：

| 字段 | 类型 | 出现条件 | 说明 |
|---|---|---|---|
| `id` | string | 总是 | `turn_` 前缀 |
| `session_id` | string | 总是 | 所属会话 |
| `seq` | integer | 总是 | `>= 1`，会话内递增 |
| `status` | string | 总是 | `queued`/`running`/`completed`/`failed`/`cancelled`/`interrupted` |
| `input` | string | 总是 | 用户输入 |
| `finish_reason` | string | 有值时 | provider 归一化结束原因 |
| `error_code` | string | 有值时 | 失败码 |
| `error_message` | string | 有值时 | 失败信息 |
| `queued_at` | string | 总是 | RFC3339Nano |
| `started_at` | string | 有值时 | RFC3339Nano |
| `finished_at` | string | 有值时 | RFC3339Nano |

```json
{
  "turns": [
    {
      "id": "turn_...",
      "session_id": "ses_...",
      "seq": 1,
      "status": "queued",
      "input": "请修复 ...",
      "queued_at": "2026-12-13T06:30:00.123456789Z"
    }
  ]
}
```

**错误**：`400 invalid_request`、`404 session_not_found`。

---

### 3.8 `GET /v1/sessions/{id}/messages`

消息列表，按 `seq` 升序；`after_seq` 用于断线补齐。

**查询参数**：`limit`、`after_seq`。

**响应 200**：

| 字段 | 类型 | 出现条件 |
|---|---|---|
| `messages` | array | 总是 |
| `next_after_seq` | integer | 显式分页且本页装满时 |

`messages[]` 字段：

| 字段 | 类型 | 出现条件 | 说明 |
|---|---|---|---|
| `id` | string | 总是 | `msg_` 前缀 |
| `session_id` | string | 总是 | 所属会话 |
| `turn_id` | string | 有值时 | 所属轮次 |
| `seq` | integer | 总是 | `>= 1`，会话内递增 |
| `role` | string | 总是 | `system`/`user`/`assistant`/`tool` |
| `content` | string | 总是 | 文本内容，可为空串 |
| `name` | string | 有值时 | `role=tool` 时的工具名 |
| `tool_call_id` | string | 有值时 | `role=tool` 时回填 |
| `tool_calls` | array | 有值时 | assistant 消息携带的工具调用 |
| `created_at` | string | 总是 | RFC3339Nano |

**错误**：`400 invalid_request`、`404 session_not_found`。

---

### 3.9 `GET /v1/sessions/{id}/audit`

会话审计分页，按审计链 `seq` 升序。

**查询参数**：`limit`、`after_seq`。

**响应 200**：

| 字段 | 类型 | 出现条件 |
|---|---|---|
| `events` | array | 总是 |
| `next_after_seq` | integer | 显式分页且本页装满时 |

`events[]` 字段：

| 字段 | 类型 | 出现条件 | 说明 |
|---|---|---|---|
| `seq` | integer | 总是 | `>= 1`，审计链递增 |
| `ts` | string | 总是 | RFC3339Nano |
| `session_id` | string | 有值时 | 关联会话 |
| `turn_id` | string | 有值时 | 关联轮次 |
| `tool_call_id` | string | 有值时 | 关联工具调用 |
| `actor` | string | 总是 | 例如 `api`、`engine` |
| `action` | string | 总是 | 例如 `session.create`、`tool.start` |
| `outcome` | string | 总是 | 例如 `ok`、`denied`、`error` |
| `target` | string | 有值时 | 审计目标 |
| `detail` | object | 总是 | 已脱敏；不含凭据明文 |

**错误**：`400 invalid_request`、`404 session_not_found`。

---

### 3.10 `GET /v1/audit/verify`

校验审计哈希链。

**响应 200**：仅以下四个字段。

| 字段 | 类型 | 说明 |
|---|---|---|
| `ok` | boolean | 链是否完整 |
| `checked` | integer | 校验事件数，空库为 0 |
| `broken_seq` | integer | 断点序号；`ok=true` 时为 0 |
| `reason` | string | 失败原因；成功时为空串 |

```json
{"ok": true, "checked": 42, "broken_seq": 0, "reason": ""}
```

---

### 3.11 `POST /v1/sessions/{id}/cancel`

取消当前 running turn 与所有 queued turn。

**请求**：无请求体。

**响应 200**：仅一个字段。

| 字段 | 类型 | 说明 |
|---|---|---|
| `cancelled_turns` | integer | 实际取消的 turn 数，`>= 0` |

```json
{"cancelled_turns": 1}
```

**错误**：`404 session_not_found`。

---

### 3.12 `POST /v1/sessions/{id}/complete`

标记会话完成；会话进入不可再提交 turn 的终态。

**请求**：无请求体。

**响应 200**：会话对象（字段同 §3.3），其中：

- `status` 为 `completed`；
- `completed_at` 出现且为 RFC3339Nano；
- `usage` 不出现（该端点不聚合 usage）。

重复 complete 幂等返回 200 与相同终态。

**错误**：`404 session_not_found`；对已完成后会话提交 turn 返回
`409 session_terminal`。

---

## 4. 错误码

| `code` | HTTP | 场景 |
|---|---|---|
| `unauthorized` | 401 | token 缺失/错误 |
| `invalid_request` | 400 | JSON、字段、分页参数错误 |
| `bad_request` | 400 | SSE `Last-Event-ID`/`after_event_id` 非法 |
| `payload_too_large` | 413 | 请求体超过上限 |
| `session_not_found` | 404 | 会话不存在 |
| `turn_not_found` | 404 | 轮次不存在 |
| `not_found` | 404 | 未知路由 |
| `method_not_allowed` | 405 | 路由存在但方法不支持；带 `Allow` 头 |
| `idempotency_conflict` | 409 | 同 key 不同请求 |
| `session_terminal` | 409 | 会话已 `completed`/`cancelled` |
| `queue_full` | 409 | 会话排队 turn 达上限 |
| `client_quota_exceeded` | 429 | 客户端 in-flight 请求超限；带 `Retry-After` |
| `internal_error` | 500 | 未分类内部错误 |
| `unavailable` | 503 | Provider/vault 等暂时不可用 |

可在线路上触发的错误码、错误体字段集、副作用头和数值边界由 P42 golden 快照
[`internal/api/testdata/error-contract.golden.json`](../internal/api/testdata/error-contract.golden.json)
固定：1 MiB 请求体（恰好 / +1 字节）、分页 `limit`（省略 / 0 / 负数 / 200 / 201）、
`after_seq` int64 溢出、队列 cap 与 cap+1、429 配额。漂移报告写入
`out/contract-surface/error-contract/`，有意变更用 `make contract-errors-update`。

P43 边界快照
[`internal/api/testdata/error-boundaries.golden.json`](../internal/api/testdata/error-boundaries.golden.json)
固定 P42 相邻的边界：`limit` int64 溢出为 400、显式 `+` 号与 `after_seq` 最大 int64
仍是 200、超限请求体即使 JSON 未闭合也先返回 413、空闲会话取消后仍可提交（202）、
`HEAD /v1/healthz` 按 GET/HEAD 规则返回 200。漂移报告写入
`out/contract-surface/error-boundaries/`，有意变更用
`make contract-errors-boundaries-update`。CLI 侧的退出码与 stderr 形状由
`make contract-cli` 固定；子命令 `-h` 退出 0、flag 缺值、`--` 终止符、`--format`
大小写与 `token rotate --keep<=0` 等边界由 `make contract-cli-boundaries` 固定。

---

## 5. 运行契约测试

```bash
# 只跑 P26 请求/响应形状测试
go test ./internal/api -run 'TestP26' -count=1 -v

# 整个 API 契约套件（行为 + 形状）
go test ./internal/api -run Contract -count=1

# API 表面快照回归对比（失败时写 out/contract-surface/ 报告）
make contract-surface

# HTTP 错误码/边界与 CLI 退出码快照
make contract-errors
make contract-errors-boundaries
make contract-cli
make contract-cli-boundaries
make contract-snapshots   # 上面五个一起跑

# 对已运行实例做黑盒检查
AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
go test ./internal/api -run 'TestP26|Contract' -count=1
```

## 6. 变更规则

新增、删除或重命名上述字段时，必须在同一个 PR 内同时更新：

1. `internal/api/contract_p26_test.go` 的字段集合断言；
2. 本文对应端点的表格与示例；
3. 若影响通用语义，更新 [`docs/API.md`](./API.md)；
4. 审阅 `make contract-snapshots` 的漂移报告，确认是兼容变更后运行
   `make contract-surface-update` / `make contract-errors-update` /
   `make contract-errors-boundaries-update` / `make contract-cli-update` /
   `make contract-cli-boundaries-update` 并提交新的 golden。

否则 `go test ./internal/api -run TestP26` 会直接失败，避免文档与实现再次漂移。
