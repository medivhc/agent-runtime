# agent-runtime HTTP API（MVP 契约）

> 状态：**MVP 已落地**（2026-12-12，P3；分支 `p2-api-impl` + `p3-integration`）。
> 依据：[`docs/DESIGN.md`](./DESIGN.md) 第 8 节（HTTP API）、第 4.9 节（`internal/api`）。
>
> - 可执行契约：[`internal/api/contract_test.go`](../internal/api/contract_test.go)
> - API 表面快照（P38）：[`internal/api/testdata/api-surface.golden.json`](../internal/api/testdata/api-surface.golden.json)、
>   回归说明见 [`docs/api-contract.md`](./api-contract.md) §1.4
> - 端到端联调：[`internal/api/e2e_contract_test.go`](../internal/api/e2e_contract_test.go)、[`docs/e2e.md`](./e2e.md)
> - 实现差距：[`docs/api-contract-gaps.md`](./api-contract-gaps.md)。
> - 快速上手与错误处理示例：[`docs/quickstart.md`](quickstart.md)。
>
> DESIGN §8.2 的 13 个端点、鉴权、严格 JSON、统一错误体（含 404/405）、幂等、审计与 SSE
> 已实现，`AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run Contract` 全绿。
> W-13 补齐了模型/工具 turn 执行循环：流式文本经 SSE `message.delta` 实时推送，工具调用
> 推送 `tool.started` / `tool.finished`，正常结束推送 `turn.finished`；`POST /cancel`
> 会把取消传播到 running turn 的 provider context，并取消所有 queued turn。
> P3 进一步补齐 provider_calls usage 记账、会话/工具生命周期审计与工具循环 e2e。
> 事件与取消的端到端说明见 [`docs/streaming.md`](./streaming.md)。本文档已按 v0.8.0
> 实现同步；仍标「建议」的地方仅为客户端使用建议，不是未定契约。

### 1.0 实现状态（P22 · v0.8.0 GA）

| 能力 | 状态 |
|---|---|
| 13 个 `/v1/*` 路由 | ✅ |
| Bearer 鉴权 + 常量时间比较 | ✅ |
| 严格 JSON / 未知字段 400 / 1 MiB 413 | ✅ |
| 统一错误体 + `session_not_found` | ✅ |
| 统一 JSON 404 / 405 + `Allow` 头 | ✅ |
| sessions 创建/详情/列表 + usage | ✅ |
| `provider_calls` 记账 + usage 汇总 | ✅（每次模型调用） |
| turn 提交 + SQLite 幂等 + `queue_position` | ✅ |
| turns / messages 分页 | ✅ |
| cancel / complete 状态机 | ✅（running + queued 取消传播） |
| SSE | ✅ `turn.started` / `message.delta` / `tool.started` / `tool.finished` / `turn.finished` |
| 审计列表 + 哈希链校验 | ✅ `api.request` + session/turn/tool 生命周期 + 幂等重放 |
| `serve` + loopback 限制 + token 0600 | ✅ |
| 模型/工具 turn 执行循环（流式） | ✅ `engine.Start` 按会话拉起 worker |
| 取消/失败时保留已流出文本 | ✅ 部分 assistant 消息落库 |
| 多 token / 多客户端身份 | ✅ `client_id:token`，热加载，常量时间比较 |
| 每客户端请求与会话并发配额 | ✅ `429 client_quota_exceeded` / 引擎排队 |
| SSE 断点续传边界 | ✅ `Last-Event-ID` / `after_event_id` / 截断提示 |
| P21 失败路径契约 | ✅ provider / tools / session / store / engine 超时与恢复用例 |
| API 表面 schema 快照（P38） | ✅ golden 快照 + 漂移报告（`make contract-surface`） |
| Prometheus 运维指标（P39） | ✅ `GET /metrics`：请求数、延迟直方图、错误码（非 `/v1`，无需 token） |
| I2 组合标准接口（P50） | ✅ 公开 `GET /healthz`、`GET /version`、`GET /api/trace/tail`；`/metrics` 增补标准汇总字段与 `?format=json` |

---

## 1. 总览

| 项 | 取值 |
|---|---|
| Base URL | `http://127.0.0.1:7419`（默认，仅 loopback） |
| API 版本 | 路径前缀 `/v1` |
| 鉴权 | `Authorization: Bearer <api-token>` |
| 请求类型 | `application/json; charset=utf-8` |
| 响应类型 | `application/json; charset=utf-8` |
| 事件流 | `text/event-stream` |
| 时间格式 | RFC3339Nano，UTC（例：`2026-12-11T15:00:00.123456789Z`） |
| ID 前缀 | `ses_` / `turn_` / `msg_` / `call_` / `lease_` |
| 请求体上限 | 1 MiB（`limits.max_request_body_bytes`） |
| 追踪 | `/v1/*` 响应头 `X-Trace-Id`（关闭追踪时省略）；审计 `detail.trace_id`（见 [`tracing.md`](tracing.md)） |

**默认只监听 loopback。** 非 loopback 监听需要显式 `--allow-remote` 并配置 token；
MVP 不内置 TLS，远程访问建议通过 nexus 隧道或本机反向代理。

### 1.1 鉴权与客户端身份

- token 首次启动生成，写入 `<data_dir>/api-token`（`0600`）。文件支持多行：
  - 第一行可以是裸 token，代表 `default` 客户端（兼容旧版本 `cat api-token`）。
  - 其他行使用 `client_id:token`，一个客户端可有多个 token（滚动轮换）。
  - 以 `#` 开头的行和空行会被忽略。
- 所有 `/v1/*` 端点都要求 Bearer token。缺失/错误 token 返回 `401 unauthorized`，并带 `WWW-Authenticate: Bearer realm="agent-runtime"`；
  文件权限错误、包含重复 token 或格式错误时**失败关闭**（全部请求 401），不会回退到旧 token。
- 服务在每次请求时按 mtime/size 检查 token 文件，修改后无需重启即可生效。
- 比较使用常量时间比较；token 不写入日志、审计 detail 或错误消息。审计只记录
  `client_id` 和 token 指纹（`agent-runtime token list`）。
- 通过鉴权的请求会绑定 `client_id`；创建会话时写入 `sessions.client_id`，用于
  每客户端并发配额与排障。响应中的 `client_id` 由服务端决定，请求体不能覆盖。
- 滚动轮换：`agent-runtime token rotate -client <id> -keep 2` 会保留新旧两个 token
  同时有效，客户端切换完成后再执行一次 `rotate -keep 1` 或 `remove`。

### 1.2 时间与 ID

- 所有时间字段为 UTC RFC3339Nano 文本。
- ID 对调用方不透明；不要把前缀之外的格式当作契约。
- 分页游标是不透明字符串/整数，按服务端返回原样回传。

### 1.3 请求处理约定

- JSON 使用**严格解码**：未知字段返回 `400`（DESIGN §4.9）。
- 请求体超过上限返回 `413`。
- 每个 `/v1/*` 请求（包括 401/404/405/413 等错误响应）生成一个 trace 跨度，响应头
  `X-Trace-Id` 返回其 trace id；`AGENT_TRACE=off` 时省略该头。`/metrics` 不在 `/v1`
  下，不参与请求跨度。
- API 审计记录（包括未鉴权请求的 `api.request`）在 `detail.trace_id` 写入同一个 id，
  可把响应、`GET /v1/sessions/{id}/audit` 历史与 NDJSON tracekit 事件按 id 串起来；
  异步 turn 的 `engine.*`/`tool.*`/`provider.*` 事件沿用提交请求的 trace id（进程内
  交接，重启后恢复的 turn 另起 trace）。
- 未知路由返回 `404 not_found`，方法不匹配返回 `405 method_not_allowed` 并带 `Allow`
  头；两者都使用下面的统一错误体，不再返回 Go `ServeMux` 的纯文本。
- 响应统一使用下面的错误体（成功响应不使用 `error` 字段）。

```json
{
  "error": {
    "code": "session_not_found",
    "message": "session not found",
    "retryable": false
  }
}
```

`message` 是已脱敏、可直接展示给用户的文本；`code` 供程序判断；`retryable`
表示调用方是否可以用相同请求重试（例如 5xx/限流）。

### 1.4 运维指标端点（非 `/v1`）

`GET /metrics` 以 Prometheus 文本格式暴露进程内指标，**不在 `/v1` 下，也不需要
Bearer token**，便于本机 Prometheus 抓取：

- `agent_runtime_api_requests_total{method,route,status}`：请求计数。
- `agent_runtime_api_request_duration_seconds{method,route}`：延迟直方图，默认桶
  `0.005` ～ `10` 秒。
- `agent_runtime_api_errors_total{code,method,route,status}`：按统一错误体的
  `error.code` 分类的错误计数。
- `agent_runtime_build_info{version,commit}`：当前二进制构建信息。
- `agent_runtime_requests_total`、`agent_runtime_errors_total`、
  `agent_runtime_latency_ms_p99`：I2 标准汇总指标（总请求数、总错误响应数、
  最近 10000 次完成请求的 P99 延迟毫秒值）。

`GET /metrics?format=prometheus`（或 `?format=text`）与默认响应相同；
`GET /metrics?format=json` 返回包含 `requests_total`、`errors_total`、
`latency_ms_p99` 的 JSON 汇总（含 `ok`、`status`、`uptime`、`version`），供
nexus-ui / watchtower 统一解析。`format` 忽略大小写和首尾空白；非法 `format`
返回 `400 invalid_request`。`route` 使用路径模式（如 `/v1/sessions/{id}`），不会
包含具体 ID。指标在进程内聚合，重启后归零；汇总与各路由直方图在同一把锁内取
一致快照，`latency_ms_p99` 取最近 10000 次完成请求并四舍五入到 3 位小数；SSE
长连接的耗时在连接结束时记录。`/metrics` 的文本、JSON 与错误响应均带
`Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`。
完整的抓取配置、PromQL 查询与告警示例见 [`observability.md`](observability.md)。

### 1.5 组合标准接口（I2，非 `/v1`，公开）

以下端点与 platoon `docs/integration-registry.md` 的登记一致，默认只监听 loopback，
不要求 Bearer token，便于 nexus-ui / watchtower-go 直接探测；它们会计入
`/metrics` 的请求汇总（`/metrics` 自身不计入），但不写审计、不参与请求 trace。
成功与错误响应均带 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff`；
非 `GET` 方法返回统一 JSON 错误体 `405 method_not_allowed` 与 `Allow: GET`：

- `GET /healthz`：返回 `{"ok":true,"status":"ok","uptime":<秒>,"version":"<版本>"}`，
  与 `/v1/healthz` 一样仅表示进程存活，不查询 DB。
- `GET /version`：返回 `{"version":"<版本>"}`，与 `/v1/version` 的四字段版本详情
  互为补充。
- `GET /api/trace/tail?lines=200`：以 `text/plain; charset=utf-8` 返回 tracekit
  NDJSON 分段最近的 `lines`（也接受 `limit` 别名，范围 `1..5000`）条有效行；
  仅按文件名校验并读取追踪目录下的普通 `.ndjson` 文件，跳过符号链接、空行、
  非 JSON 行、未以换行结束的残缺尾行和超过 1 MiB 的超长行，因此响应始终是
  合法 NDJSON；未开启追踪时返回 `200` 空文本。非法行数返回
  `400 invalid_request`（`lines` 非空时优先于 `limit` 校验）。

```json
{"ok": true, "status": "ok", "uptime": 12.345, "version": "0.8.0-dev"}
```

---

## 2. 快速开始

```bash
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419

# 存活检查
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz"

# 版本
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/version"

# 运维指标（不需要 token）
curl -sS "$BASE/metrics" | head

# 创建会话
curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{
    "title": "修一个 bug",
    "provider": "openai",
    "model": "gpt-5.6-terra",
    "system_prompt": "你是……",
    "workspace": "/home/me/ws/project",
    "metadata": {"source": "nexus", "task_id": "t-123"}
  }'

# 提交 turn（建议带幂等键）
curl -sS -X POST "$BASE/v1/sessions/ses_.../turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: nexus-task-t-123-attempt-1' \
  -d '{"input":"请修复 ..."}'

# 实时事件
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  -H 'Accept: text/event-stream' \
  "$BASE/v1/sessions/ses_.../events"

# 断线后补齐消息
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_.../messages?after_seq=0"
```

---

## 3. 通用语义

### 3.1 幂等

`Idempotency-Key` 用于 `POST` 创建/提交类请求：

| 情况 | 行为 |
|---|---|
| 同 key + 同 method/path + 同 body | 返回首次响应（状态码与 body 相同） |
| 同 key + 不同 body | `409 idempotency_conflict` |
| 未带 key | 不保证幂等，正常处理 |

- key 的作用域是 method + path；同一 key 不能跨端点复用。
- 保留时间 24 小时（`idempotencyTTL`）；过期后同 key 按新请求处理。
- 幂等命中不应重复入队 turn，也不应重复产生副作用。
- 并发同 key 同 body 在进程内由单飞合并为一次执行；跨进程由 SQLite pending
  预留保证只有一个 handler 能执行，其他请求等待后复用首个响应。
- 若单飞的 leader 请求被客户端断开或超时，其取消结果不会返回给仍在等待的 follower：
  连接仍存活的 follower 会重试并成为新的 leader（或复用已完成的响应），不会收到空
  响应。
- 冲突响应固定为统一错误体 `{"error":{"code":"idempotency_conflict","message":...,"retryable":false}}`，
  不会包含首次成功响应的 body 或资源 id；同 key 复用在不同 method/path 上也视为冲突。

### 3.2 分页

| 端点 | 参数 | 说明 |
|---|---|---|
| `GET /v1/sessions` | `status`、`limit`、`after` | `after` 为上一页最后一个 session id |
| `GET /v1/sessions/{id}/turns` | `limit`、`after_seq` | 按 `seq` 升序 |
| `GET /v1/sessions/{id}/messages` | `limit`、`after_seq` | 按 `seq` 升序，用于断线补齐 |
| `GET /v1/sessions/{id}/audit` | `limit`、`after_seq` | 按审计链 `seq` 升序 |

- `GET /v1/sessions` 的 `limit` 默认 50、最大 200（由 `session.Manager` 套用）；
  超过 200 时按 200 返回，需要翻页时请传 `<= 200` 的正数 `limit`。
- `limit`/`after_seq` 必须完整解析为十进制整数（可带符号）；空值取默认。
  `limit=1x`、超出 `int64` 等写法返回 `400 invalid_request`，不会被截断成合法值。
- `turns`/`messages`/`audit` 的 `limit` 可选；省略或 `<= 0` 表示不限制，返回全部匹配行。
  生产客户端应显式传 `limit` 分页，避免一次拉取过多历史。
- 列表响应包封为 `{"sessions": [...]}` / `{"turns": [...]}` / `{"messages": [...]}` /
  `{"events": [...]}`；仅当请求显式传了**正数** `limit` 且本页恰好装满时才返回
  `next_after` / `next_after_seq`。字段省略表示没有下一页。
- `GET /v1/sessions` 的 `after` 指向不存在的会话时返回 `404 session_not_found`。
  该端点的 `status` 过滤在服务端分页**之后**应用：一页中不匹配的会话会被丢弃，
  可能少于 `limit`，此时不会返回 `next_after`。需要完整遍历某一状态时，请用
  `limit=200` 逐页拉取并自行去重/过滤。

### 3.3 状态码约定

| 场景 | 状态码 |
|---|---|
| 读取成功 | `200` |
| 创建成功 | `201` |
| 已接受、异步处理 | `202` |
| 无响应体成功 | `204`（预留；当前所有成功响应都带 JSON body） |
| 参数/JSON/未知字段错误 | `400` |
| 缺少/错误 token | `401` |
| 资源不存在 | `404` |
| 方法不支持 | `405` |
| 幂等冲突 / 会话终态 | `409` |
| 请求体过大 | `413` |
| 每客户端并发配额超限 | `429`（带 `Retry-After`） |
| 内部错误 | `500` |
| Provider/依赖暂时不可用 | `503`（`retryable=true`） |

### 3.4 错误码

DESIGN 只固定了 `session_not_found` 这一例；下表为最终实现。每个码都有显式契约测试：
HTTP 层见 [`internal/api/contract_errors_test.go`](../internal/api/contract_errors_test.go)，
无法稳定从线上触发的 `internal_error` / `unavailable` / `turn_not_found` 见
[`internal/api/fail_test.go`](../internal/api/fail_test.go)。可在线路上触发的错误码、
错误体字段集与数值边界由 golden 快照
[`internal/api/testdata/error-contract.golden.json`](../internal/api/testdata/error-contract.golden.json)
固定（`make contract-errors`）；相邻边界（`limit` int64 溢出、显式 `+`、`after_seq`
最大 int64、超限且未闭合的 JSON、空闲会话 cancel 后提交、`HEAD`）由
[`internal/api/testdata/error-boundaries.golden.json`](../internal/api/testdata/error-boundaries.golden.json)
固定（`make contract-errors-boundaries`）。

| `code` | HTTP | 说明 |
|---|---|---|
| `unauthorized` | 401 | token 缺失/错误 |
| `invalid_request` | 400 | JSON、字段、分页参数错误 |
| `bad_request` | 400 | SSE `Last-Event-ID` / `after_event_id` 非法 |
| `payload_too_large` | 413 | 超过请求体上限 |
| `session_not_found` | 404 | DESIGN §4.9 示例 |
| `turn_not_found` | 404 | turn 不存在 |
| `not_found` | 404 | 未知路由 |
| `method_not_allowed` | 405 | 路由存在但不支持该方法 |
| `idempotency_conflict` | 409 | 同 key 不同 body |
| `session_terminal` | 409 | 会话已 `completed`/`cancelled` |
| `queue_full` | 409 | 会话排队 turn 已达上限（默认 8） |
| `client_quota_exceeded` | 429 | 该客户端 in-flight 请求超过配额（`retryable=true`） |
| `internal_error` | 500 | 未分类内部错误 |
| `unavailable` | 503 | Provider/vault 等暂时不可用 |

### 3.5 多客户端并发配额

配额以 token 对应的 `client_id` 为粒度，和全局上限叠加：

| 层 | 配置 | 超限行为 |
|---|---|---|
| HTTP in-flight 请求 | `limits.max_concurrent_requests_per_client` | `429 client_quota_exceeded`，带 `Retry-After: 1` 和 `X-Client-Limit` |
| 会话 worker | `limits.max_concurrent_sessions_per_client` | 会话留在 SQLite 队列，引擎稍后自动重试（不丢 turn） |
| 全局会话 worker | `limits.max_concurrent_sessions` | 同上，所有客户端共享 |

- SSE 请求在整个连接生命周期内占用一个 HTTP 配额；断开或取消后立即释放。
- `0` 表示禁用该层配额。默认值分别为 `16` 和 `4`。
- 配额只按服务端解析出的 `client_id` 计算，客户端无法通过请求头伪造身份。
- 429 响应示例：

```json
{
  "error": {
    "code": "client_quota_exceeded",
    "message": "client \"default\" has 16 in-flight requests (limit 16)",
    "retryable": true
  }
}
```

---

## 4. 端点

### 4.1 `GET /v1/healthz`

存活检查，不查询 DB。

- **200**，body：`{"status":"ok"}`
- 不做依赖检查；依赖诊断用 `agent-runtime doctor`。

### 4.2 `GET /v1/version`

- **200**

```json
{
  "version": "0.8.0",
  "commit": "f352f8f",
  "build_date": "2026-12-12T01:23:45Z",
  "schema_version": 3
}
```

字段名固定为上述四项（`build_date` 为 P6 新增）；`schema_version` 为整数迁移版本。
公开标准接口 `GET /version` 仅返回 `{"version":"<版本>"}`，见 §1.5。

### 4.3 `POST /v1/sessions`

创建会话。

请求（DESIGN §8.2）：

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

- `provider`、`model`、`workspace`：**必填**；缺失或空值返回 `400 invalid_request`。
- `title`、`system_prompt`、`metadata`：可选。

响应 **201 Created**（DESIGN 示例，字段与 v0.8.0 实现一致）：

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
  "created_at": "2026-12-11T15:00:00.123456789Z",
  "updated_at": "2026-12-11T15:00:00.123456789Z"
}
```

- 总是出现：`id`、`title`（可为空串）、`status`、`provider`、`model`、`workspace`、
  `client_id`、`created_at`、`updated_at`。
- 非空时出现：`system_prompt`、`metadata`。
- 创建响应不包含 `usage`；`parent_session`、`completed_at` 由后续流程产生
  （当前 HTTP API 不设置 `parent_session`，会话完成后 `GET` 详情才会出现 `completed_at`）。

错误：`400`（非法/未知字段）、`413`、`409`（可选幂等冲突）。

### 4.4 `GET /v1/sessions`

列表。

查询参数：`status`、`limit`、`after`。

- **200**，响应包封：

```json
{
  "sessions": [ { "id": "ses_...", "status": "idle", "...": "..." } ],
  "next_after": "ses_..."
}
```

- `next_after` 为空或省略表示没有下一页。
- 排序按 `updated_at` 倒序、`id` 倒序打破平局（与 `session.Manager.List` 一致）。
- `sessions[]` 的字段与 §4.3 的创建响应相同（不包含 `usage`）。
- `status` 过滤在分页之后应用；`after` 指向不存在的会话时返回
  `404 session_not_found`。分页细节见 §3.2。

### 4.5 `GET /v1/sessions/{id}`

会话详情 + usage 汇总。

- **200**：§4.3 的会话字段，外加**总是出现**的 `usage`（无调用时为全 0）；
  会话完成后还会出现 `completed_at`。`parent_session` 当前不经 HTTP 创建，通常不出现。

`usage` 片段：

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

- usage 由 `provider_calls` 聚合；无调用时返回全 0。
- **404** `session_not_found`。

### 4.6 `POST /v1/sessions/{id}/turns`

提交用户输入，入队（不等待模型完成）。

请求：

```json
{"input":"请修复 ..."}
```

- `Idempotency-Key`：建议必带；语义见 §3.1。

响应 **202 Accepted**（DESIGN 示例）：

```json
{"turn_id":"turn_...","status":"queued","queue_position":0}
```

- `queue_position` 从 0 开始，表示该 turn 在当前队列中的位置。
- **404** `session_not_found`；**409** `session_terminal` / `queue_full`。

### 4.7 `GET /v1/sessions/{id}/turns`

轮次列表。

- **200**，响应包封：`{"turns":[...],"next_after_seq":N}`。
- turn 字段：`id`、`session_id`、`seq`、`status`、`input`、`finish_reason`、
  `error_code`、`error_message`、`queued_at`、`started_at`、`finished_at`。
  除 `finish_reason`/`error_code`/`error_message`/`started_at`/`finished_at`
  在无值时省略外，其余字段总是出现。
- **404** `session_not_found`。

### 4.8 `GET /v1/sessions/{id}/messages`

消息列表，按 `seq` 升序；`after_seq` 用于断线重连补齐。

- **200**，响应包封：`{"messages":[...],"next_after_seq":N}`。
- message 字段：`id`、`session_id`、`turn_id`、`seq`、`role`、`content`、`name`、
  `tool_call_id`、`tool_calls[]`、`created_at`。`turn_id`/`name`/`tool_call_id`/
  `tool_calls` 在无值时省略；`tool_calls[]` 每项为 `id`、`name`、`arguments`（原始 JSON）。
- 工具消息组完整性由服务端保证（DESIGN §9.5）；孤立 tool call 会在上下文中补合成结果，
  但历史查询仍返回已持久化内容。

### 4.9 `GET /v1/sessions/{id}/events`（SSE）

实时事件流。每个事件带 per-session 单调 `id:`；客户端断线后可带
`Last-Event-ID`（或 `?after_event_id=`）重连，服务端回放最近 256 个事件。
`Last-Event-ID` 优先于 query 参数；`0`/缺省表示只订阅实时事件，不要求回放。

边界语义：

| 请求的 after id | 行为 |
|---|---|
| 缺省 / `0` | 只订阅实时事件，`X-SSE-Replay-Truncated` 不出现 |
| 等于当前最大 id | 不重复回放，继续接收实时事件 |
| 在保留窗口内 | 严格按 id 升序回放所有 `> after` 的事件 |
| 早于保留窗口 | 回放仍保留的事件，并设置 `X-SSE-Replay-Truncated: true`；用 `GET /messages?after_seq=` 补齐缺口 |
| 大于当前最大 id | 视为不同会话/恢复后的未来 id，设置截断头且不回放 |
| 负数 / 非整数 | `400 bad_request` |

响应头：

```text
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive
X-Accel-Buffering: no
X-SSE-Replay-Truncated: true（仅截断时出现；完整回放不带该头）
```

事件（DESIGN §8.2；以下 data 与 v0.8.0 实现一致）：

```text
id: 1
event: turn.started
data: {"turn_id":"turn_...","status":"queued","at":"..."}

id: 2
event: message.delta
data: {"turn_id":"turn_...","text":"正在检查","at":"..."}

id: 3
event: tool.started
data: {"turn_id":"turn_...","tool_call_id":"call_...","name":"read_file","at":"..."}

id: 4
event: tool.finished
data: {"turn_id":"turn_...","tool_call_id":"call_...","name":"read_file","status":"succeeded","duration_ms":12,"at":"..."}

id: 5
event: turn.finished
data: {"turn_id":"turn_...","status":"completed","finish_reason":"stop","error_code":"","at":"..."}
```

| 事件 | data 字段 |
|---|---|
| `turn.started` | `turn_id`、`status`（`queued`/`running`）、`at` |
| `message.delta` | `turn_id`、`text`、`at` |
| `tool.started` | `turn_id`、`tool_call_id`、`name`、`at` |
| `tool.finished` | `turn_id`、`tool_call_id`、`name`、`status`、`duration_ms`、`at`；失败时另有 `error_code` |
| `turn.finished` | `turn_id`、`status`、`finish_reason`、`error_code`（成功时为空串）、`at`；落盘失败时另有 `persisted=false` |

> **实现状态（W-13）**：提交 turn 时推送 `turn.started`（`status=queued`）；worker 领取后
> 再推送一次 `turn.started`（`status=running`）。流式文本按 provider delta 逐条推送
> `message.delta`，工具调用推送 `tool.started` / `tool.finished`，turn 终止时推送
> `turn.finished`（含 `finish_reason`，失败时含 `error_code`）。取消时 running turn 也会
> 收到 `turn.finished`（`status=cancelled`）；API 另会广播一条带 `cancelled_turns` 的
> `turn.finished` 汇总事件。

- 流式过程中被取消或 provider 失败时，已经推送的文本会以部分 `assistant` 消息落库，
  客户端断线后用 `messages?after_seq=` 仍能看到相同内容。
- 每次 provider 调用都会写入 `provider_calls`（请求/响应快照已脱敏），并在
  `GET /v1/sessions/{id}` 的 `usage` 中聚合 tokens 与 cost。

- 心跳/注释行（以 `:` 开头）允许出现，客户端应忽略；服务端每 15s 发送一条
  `: keepalive`。
- **断点续传**：支持标准 `Last-Event-ID` 请求头；`?after_event_id=N` 为其等价形式。
  服务端保留每会话最近 256 个事件，回放 id 严格大于 N 且保持原 id。窗口不足时
  返回 `X-SSE-Replay-Truncated: true`，客户端应以 `messages?after_seq=` 重建。
- 非法 `Last-Event-ID` 返回 **400** `bad_request`。
- **404** `session_not_found`（订阅前校验会话）。

### 4.10 `POST /v1/sessions/{id}/cancel`

取消当前 running turn 与所有 queued turn。

- running turn：取消 provider 请求上下文、杀掉沙箱进程组。
- 已完成的消息/工具结果保留；仅为已声明的 tool call 补合成结果（DESIGN §9.5），
  合成结果内容为 `{"error":"cancelled"}`。
- 会话回到 `idle`（MVP 的 cancel **不会**把会话置为 `cancelled`）。
- 响应 `200`：`{"cancelled_turns":N}`；`N` 同时包含 running turn（0 或 1）与 queued turn。
- 服务端会短暂等待 running worker 落盘终态（上限 5s）再返回，便于客户端立即读取 turns。
- 取消是输出的硬边界：`POST /cancel` 返回后不再为该 turn 推送 `message.delta`。即使
  provider 忽略自己的 context 并在取消后继续 yield，引擎也会丢弃该增量；queued turn
  从未运行，因此不会产生 running/delta/assistant 消息。
- **404** `session_not_found`。

### 4.11 `POST /v1/sessions/{id}/complete`

标记会话完成。

- 进入 `completed` 终态，不可再提交 turn。
- 响应 `200`，返回更新后的 session。
- 重复 complete 幂等返回成功。
- **404** `session_not_found`。

### 4.12 `GET /v1/sessions/{id}/audit`

会话审计分页。

- **200**，响应包封：`{"events":[...],"next_after_seq":N}`。
- event 字段：`seq`、`ts`、`session_id`、`turn_id`、`tool_call_id`、`actor`、`action`、
  `outcome`、`target`、`detail`；关联 ID 为空时省略。
- `detail` 已脱敏；**任何情况下不得包含凭据值**。

### 4.13 `GET /v1/audit/verify`

校验审计哈希链。

- **200**：

```json
{"ok": true, "checked": 42, "broken_seq": 0, "reason": ""}
```

- 字段名与 `audit.VerifyResult` 对应；`broken_seq`/`reason` 仅在 `ok=false` 时有意义。
- 哈希链只能证明“未被原地篡改”，不能发现尾部截断（DESIGN §4.7、开放问题 6）。

---

## 5. 会话/轮次状态机

```text
idle ──submit──▶ running ──finish────────▶ idle
  │                 ├─turn fail（可恢复）──▶ idle
  │                 ├─fatal（配置/鉴权）───▶ failed
  │                 └─cancel───────────────▶ idle（turn=cancelled）
  ├─complete──────────────────────────────▶ completed（不可再提交）
  └─pause（预留）─────────────────────────▶ paused
```

turn 状态：

```text
queued ──claim──▶ running ──▶ completed | failed | cancelled | interrupted
```

- 普通 turn 失败（模型 500、工具失败）只影响 turn，不把会话置为 `failed`。
- 进程崩溃后启动时：`running` turn → `interrupted`，session → `idle`，不自动重放工具。

---

## 6. 限制与安全

| 项 | 默认 |
|---|---|
| 请求体 | 1 MiB |
| 每会话排队 turn | 8 |
| 每会话 turn 数 | 20 |
| 同时运行的会话 worker | 8（`limits.max_concurrent_sessions`） |
| 上下文 | 1 MiB |
| 单个工具结果 | 64 KiB（超出写 artifact） |
| Provider 超时 | 120s（`provider.timeout` / `AGENT_RUNTIME_PROVIDER_TIMEOUT`） |
| Provider 重试 | 4 次（`provider.max_retries`；仅 429/5xx/连接错误/超时；设 0 禁用） |
| Provider 退避 | 500ms 起、8s 上限（`retry_backoff` / `retry_max_backoff`） |

- 只监听 loopback；token 文件 `0600`。
- API 日志/审计只记录 method/path/status，不记录 body。
- 任何响应、错误、审计中都不得出现明文凭据。

---

## 7. 契约测试

```bash
# 默认：in-process 契约套件（当前应全绿）
go test ./internal/api -run Contract -v

# 门禁：任一契约失败即失败
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run Contract -v

# 对已运行实例做黑盒契约测试
AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
go test ./internal/api -run Contract -v
```

覆盖范围：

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
| `TestContractSSETextEventSequence` | §4.9 | 文本 turn 事件顺序固定为 queued→running→delta*→finished，事件 id 连续，终态后无该 turn 事件 |
| `TestContractSSEToolEventSequence` | §4.9/§10.3 | 工具事件顺序：running 先于 delta；每个 `tool.started` 后必有同 id 的 `tool.finished`；`turn.finished` 最后 |
| `TestContractCancelStopsLateProviderOutput` | §4.10 | provider 忽略取消仍尝试输出时，取消后不出现 `message.delta`；部分文本/落库与终态一致 |
| `TestContractCancelQueuedTurnProducesNoOutput` | §4.10 | running+queued 同时取消；queued turn 无 running/delta/assistant 消息；汇总 `cancelled_turns` 覆盖两者 |
| `TestContractIdempotencyReplayAndConflict` | §3.1 | 同 key 同请求字节级重放；不同 body/跨端点 409 统一错误体；不泄漏 winner id |
| `TestContractIdempotentTurnConflictDoesNotEnqueue` | §3.1 | turn 冲突返回 409 且不重复入队；同请求重放 202 |
| `TestContractIdempotencyConcurrentConflictResponse` | §3.1 | 并发不同 body 同 key：恰好 1 个 201，其余 409 且错误体一致 |
| `TestContractTurnFailureSurfacesErrorCode` | §4.3/§8.2 | provider 错误归一化为 `error_code`，SSE/落盘一致 |
| `TestContractErrorCodes` | §3.4 | 文档中的错误码与 HTTP 状态/可重试标志一致 |
| `TestP42ContractErrorSnapshot` | §3.4/§3.2 | 错误码、错误体字段、副作用头与边界值（1 MiB 请求体、分页 limit 0/负数/200/201、`after_seq` 溢出、队列满、429 配额）的 golden 快照；`make contract-errors-update` 接受有意变更 |
| `TestP43ContractErrorBoundarySnapshot` | §3.4/§3.2 | P42 相邻边界：`limit` int64 溢出 400、显式 `+` 与 `after_seq` 最大 int64 为 200、超限未闭合 JSON 为 413、空闲 cancel 后提交 202、`HEAD` 200；`make contract-errors-boundaries-update` 接受有意变更 |

非 `Contract` 前缀的门禁用例（同样随 `go test ./...` 执行）覆盖多客户端身份与配额
（`TestMulticlientSessionsCarryClientIdentity`、`TestPerClientRequestQuota`）、跨进程幂等预留
（`TestIdempotentReservationAcrossServers`）、事件 hub 边界（`TestEventHubResumeBoundaries`）
以及 tracekit 关联（`TestTracekitIntegrationKeyEvents` 断言 API/会话/引擎/工具四类关键事件，且至少 3 类完整覆盖）。

---

## 8. 已定稿契约（按工作包）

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
