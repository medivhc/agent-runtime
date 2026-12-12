# HTTP API 契约 vs 骨架实现 · 差距清单

> 生成：2026-12-12 · AR-P1（分支 `p1-api-contract`）
> 契约来源：[`docs/API.md`](./API.md)、[`docs/DESIGN.md`](./DESIGN.md) §4.9 / §8 / §10.3
> 可执行契约：[`internal/api/contract_test.go`](../internal/api/contract_test.go)
>
> 结论（基线）：W-02 的 `internal/api` 曾是空路由骨架，DESIGN §8 的 13 个端点全部未接线。
> **P3 / `p2-api-impl` 已落地全部 P0 契约项**；**W-P4 补齐全部端点与错误码的显式
> 契约测试并移除所有 skip**。当前
> `AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail'` 全绿。
> 本清单保留基线用于对照，第 0 节给出最新状态。
>
> 严重度：**P0** = 阻断 API 可用；**P1** = 契约不完整/行为不正确；**P2** = 文档、错误体、体验完善。

---

## 0. P3 落地状态（2026-12-12）

| ID | 状态 | 说明 |
|---|---|---|
| GAP-01 | ✅ | 13 个路由已注册（Go 1.22 method-aware ServeMux） |
| GAP-02 | ✅ | `api.Server.Serve` 优雅退出；`serve` 可启动 |
| GAP-03 | ✅ | `config.Load/Validate`、env 覆盖、token 0600 |
| GAP-04 | ✅ | Bearer + `subtle.ConstantTimeCompare`；401 错误体 |
| GAP-05 | ✅ | `DisallowUnknownFields`、`MaxBytesReader`、400/413 |
| GAP-06 | ✅ | 统一 `{error:{code,message,retryable}}` + sentinel 映射 |
| GAP-07 | ✅ | healthz / version（version/commit/schema_version） |
| GAP-08 | ✅ | 会话创建/详情/列表 |
| GAP-09 | ✅ | `provider_calls` 每次模型调用记账，`GET /sessions/{id}` 聚合 usage/cost |
| GAP-10 | ✅ | turn 提交 202 + 幂等 |
| GAP-11 | ✅ | turns / messages 分页 |
| GAP-12 | ✅ | SSE hub；`turn.started` / `message.delta` / `tool.*` / `turn.finished` 全量事件（W-13） |
| GAP-13 | ✅ | 契约套件 strict 全绿；进程内 harness 可注入 provider + tools 启 turn loop |
| GAP-14 | ✅ | cancel / complete；running turn 取消经 provider context 传播（W-13） |
| GAP-15 | ✅ | Emit/List/Verify、redaction、哈希链；turn outcome 归一化到审计枚举 |
| GAP-16 | ✅ | 状态机经 `session.Manager` 接线 |
| GAP-17 | ✅ | SQLite `idempotency_keys` + 24h TTL |
| GAP-18 | ✅ | `queue_position` 返回 |
| GAP-19 | ✅ | `api.request` 审计（只记 method/path/status） |
| GAP-20 | ✅ | loopback 校验、`--allow-remote`、token 文件 0600 |
| GAP-21 | ✅ | 405/未知路由统一 JSON 错误体 + `Allow` 头（P3） |
| GAP-22 | ✅ | 列表/审计/verify/cancel/complete 包封已按 API.md 实现 |
| GAP-23 | ✅ | README / API.md / 契约测试入口 |
| GAP-24 | ✅ | 会话/工具生命周期审计：create/complete/cancel/tool.start/tool.finish（P3） |
| GAP-25 | ✅ | 取消/失败时已流出 assistant 文本落库（P3） |
| GAP-26 | ✅ | provider 错误归一化后经 turn `error_code` 与 SSE 暴露（P3） |

**W-13 已补齐（流式响应与取消传播）：**

- 模型/工具 turn 执行循环：`engine.Start` 按会话拉起 worker，流式文本、工具调用与
  `turn.finished` 实时推送；提交的 turn 不再永久停在 queued。
- running turn 的取消传播：`POST /cancel` 取消 provider HTTP context，并等待 worker
  落盘 `cancelled`；未完成的 tool call 补 `{"error":"cancelled"}` 合成结果。
- 沙箱进程组取消：W-15 已落地 `run_command`，其进程组沿用同一 turn context；参见
  [`docs/sandbox.md`](sandbox.md)。

**P3 已补齐（集成联调/错误处理/审计）：**

- 未知路由与方法不匹配统一返回 JSON 错误体（`not_found` / `method_not_allowed`）。
- 每次 provider 调用写入 `provider_calls`，session usage/cost 不再恒为 0。
- 审计覆盖 session create/complete/cancel、turn queued/start/finish、tool start/finish、
  幂等重放；turn 终态映射到审计允许的 `ok|error|cancelled`。
- 取消/失败时已推送的流式文本以部分 assistant 消息落库。
- 新增工具循环 e2e：write_file → read_file → 最终答复，断言文件、消息顺序、usage、审计链。

**W-P4 已补齐（契约测试全覆盖）：**

- 契约套件不再有 skip 分支：`TestContractSSE` 注入确定性 provider，`healthz` 探测
  失败即 `Fatal`。
- `contract_errors_test.go` 从 HTTP 层覆盖 `unauthorized` / `invalid_request` /
  `payload_too_large` / `session_not_found` / `not_found` / `method_not_allowed` /
  `idempotency_conflict` / `session_terminal` / `queue_full`。
- `fail_test.go` 在包内覆盖无法稳定从线上触发的 `internal_error` / `unavailable`
  （含 `retryable=true`）以及 `turn_not_found` sentinel 映射。
- CLI 三件套 `run` / `replay` / `doctor` 与配置文档落地（见
  [`docs/config.md`](./config.md)），端到端生命周期见
  [`examples/lifecycle/run.sh`](../examples/lifecycle/run.sh)。

**仍未完成（不阻塞 API 契约）：**

- 无。P7 已补齐 `Last-Event-ID` 断点续传（含窗口外截断标记），
  可执行证据见 [`docs/product-acceptance.md`](./product-acceptance.md) 的 J4。

---

## 1. 总览

| ID | 严重度 | 契约点 | 骨架现状 | 归属 |
|---|---|---|---|---|
| GAP-01 | P0 | 13 个 `/v1/*` 路由注册 | `api.New` 只建空 `ServeMux`，0 条路由 | W-15 |
| GAP-02 | P0 | 启动 HTTP server | `api.Server.Serve` 与 `cmd runServe` 都返回 `ErrNotImplemented` | W-15 |
| GAP-03 | P0 | 配置/监听/数据目录/token | `config.Load`、`config.Validate` 未实现 | W-15（或配置线） |
| GAP-04 | P0 | Bearer 鉴权 + 常量时间比较 + 401 | 无鉴权中间件 | W-15 |
| GAP-05 | P0 | 严格 JSON 解码、未知字段 400、1 MiB 上限 413 | 未解码、无上限处理 | W-15 |
| GAP-06 | P0 | 统一错误体与错误码映射 | 无错误体；错误直接 404/500 | W-15 |
| GAP-07 | P1 | `healthz` / `version` | 未实现；`version` 仅有 `const version = "dev"` | W-15 |
| GAP-08 | P0 | 会话创建/详情/列表 | Handler 缺失（`session.Manager` 已实现） | W-15 |
| GAP-09 | P1 | 会话详情 usage 汇总 | `provider_calls` 无聚合查询 | W-15 |
| GAP-10 | P0 | 提交 turn + 幂等 | Handler 缺失；`engine.Submit` 未实现 | W-15 |
| GAP-11 | P1 | turns / messages 列表 | Handler 缺失（`Manager.Messages` 已实现；turns 列表需仓储方法） | W-15 |
| GAP-12 | P0 | SSE 事件流 | 无 event hub、无事件编码、engine 不产出事件 | W-15 |
| GAP-13 | P1 | 契约测试运行时 | 契约套件已就绪，但 in-process harness 未启动 engine worker | W-15 |
| GAP-14 | P0 | cancel / complete | Handler 缺失；`engine.Cancel` 未实现 | W-15 |
| GAP-15 | P0 | 审计列表 + 哈希链校验 | `audit.Emit/List/Verify` 全部未实现 | W-15 |
| GAP-16 | P1 | 取消/完成后的状态机 | `session.Manager` 已实现，但未接到 API | W-15 |
| GAP-17 | P0 | 幂等持久化 | schema 有 `idempotency_keys`，无仓储/Handler 使用 | W-15 |
| GAP-18 | P1 | `queue_position` | `engine.SubmitResult` 只有 `TurnID`/`Queued`，无位置 | W-15 |
| GAP-19 | P1 | `api.request` 审计 | 无请求级审计 | W-15 |
| GAP-20 | P0 | loopback 限制 / `--allow-remote` / token 文件 0600 | 未实现 | W-15 |
| GAP-21 | P2 | 405 / 未知路由统一错误体 | 依赖 `ServeMux` 默认文本响应 | W-15 |
| GAP-22 | P2 | 响应包封与字段名定稿 | DESIGN 未固定；`docs/API.md` 为建议 | W-15 + 协调者 |
| GAP-23 | P2 | 文档入口 | API.md 已建骨架，README 未链接 | AR-P1（已补） |

---

## 2. 逐项说明

### GAP-01 路由未注册（P0）

- 现状：`internal/api/api.go:32` 的 `New` 只执行 `http.NewServeMux()`；没有任何
  `HandleFunc`/`Handle` 调用。`Handler()` 返回空 mux。
- 影响：`GET /v1/healthz`、`/v1/version` 及 §8.2 全部端点返回 404。
- 契约测试：`newContractEnv` 探测 404 后整组 skip。
- 验收：DESIGN §8.2 的 13 个端点均由契约套件覆盖（`TestContractRoutes` + 各行为测试），方法不匹配返回 405。

### GAP-02 服务无法启动（P0）

- 现状：
  - `internal/api/api.go:42` `Serve` 直接 `return errs.ErrNotImplemented`。
  - `cmd/agent-runtime/main.go:68` `runServe` 在 `config.Load` 后也返回
    `ErrNotImplemented`。
- 影响：单二进制无法对外提供 HTTP。
- 验收：`agent-runtime serve --config ...` 能监听默认 `127.0.0.1:7419`，收到
  `SIGINT`/ctx 取消后优雅退出。

### GAP-03 配置加载未实现（P0）

- 现状：`internal/config/config.go:70` `Load`、`:110` `Validate` 均返回
  `ErrNotImplemented`；`main.runServe` 第一步就失败。
- 影响：监听地址、data_dir、token、请求体上限、provider 配置都不可用。
- 验收：配置文件 + `AGENT_RUNTIME_*` 环境变量 + flag 的优先级按 DESIGN §3.3 生效；
  明文 API key 出现在配置文件中必须拒绝启动。

### GAP-04 鉴权缺失（P0）

- 现状：`api.Deps.Token` 字段存在，但无中间件消费；无 401 分支。
- 契约：DESIGN §8.1/§4.9 —— 仅 loopback、`Authorization: Bearer`、常量时间比较。
- 验收：`TestContractAuthRequired` 的 13 个端点 + 错误 token 全部 401 且带错误体。
- 备注：`healthz`/`version` 是否豁免鉴权 DESIGN 未明确；当前契约测试按“全部要求”
  假设，需 W-15 确认（API.md §8 待定项 1）。

### GAP-05 严格解码与请求体上限（P0）

- 现状：无 `json.Decoder.DisallowUnknownFields`、无 `http.MaxBytesReader`。
- 契约：DESIGN §4.9（1 MiB、严格解码）、§10.3（未知字段 400、超限 413）。
- 验收：`TestContractSessionCreateGetList/validation` 与
  `TestContractErrorEnvelopeAndLimits` 通过。

### GAP-06 统一错误体（P0）

- 现状：无 `{"error":{"code","message","retryable"}}` 编码；无 domain error →
  HTTP code 的映射表。
- 已具备：`session.ErrSessionNotFound`、`store.ErrNotFound` 等 sentinel 可用于映射。
- 验收：`session_not_found` 精确匹配；其余错误 `code/message` 非空、`retryable`
  语义正确。

### GAP-07 healthz / version（P1）

- 现状：未实现。`cmd/agent-runtime/main.go` 的 `const version = "dev"` 未注入
  `api.Deps.Version`。
- 契约：`healthz` 不查 DB；`version` 返回 version/commit/schema_version。
- 验收：`TestContractHealthAndVersion`；建议增加 `GET /v1/version` 的 schema version
  来源（`schema_migrations` 最大值）。

### GAP-08 会话 CRUD Handler（P0）

- 现状：Handler 缺失。
- 已具备：`session.Manager.Create/Get/List/SetStatus`（W-10）已完成；`SQLRepository`
  已落盘 sessions/turns/messages。
- 验收：`POST /v1/sessions` 201、`GET /v1/sessions/{id}` 200、
  `GET /v1/sessions` 200；错误映射 400/404。

### GAP-09 usage 汇总（P1）

- 现状：schema 有 `provider_calls`（prompt/completion/cached/reasoning/cost），
  但没有按 session 聚合的仓储/查询。
- 契约：DESIGN §8.2 —— `GET /sessions/{id}` 返回累计 tokens/cost。
- 验收：`TestContractSessionCreateGetList` 可扩展断言 usage；无调用时为 0。

### GAP-10 提交 turn + 幂等（P0）

- 现状：Handler 缺失；`engine.Submit`（`internal/engine/engine.go:66`）返回
  `ErrNotImplemented`。
- 已具备：`session.Manager.EnqueueTurn`、`ClaimNextTurn`、队列上限 8；
  schema 有 `idempotency_keys`。
- 契约：202 + `{turn_id,status:"queued",queue_position}`；同 key 同 body 返回首次响应；
  同 key 不同 body 409。
- 验收：`TestContractTurnSubmitAndIdempotency`。

### GAP-11 turns / messages 列表（P1）

- 现状：Handler 缺失。`Manager.Messages` 已实现；turns 列表在 `session.Repository`
  中**没有**列表方法（只有 `ClaimNextTurn`），需要补 `ListTurns` 查询。
- 契约：`after_seq`/`limit` 分页，断线后 messages 补齐。
- 验收：`TestContractTurnSubmitAndIdempotency/turns and messages are readable`。

### GAP-12 SSE（P0）

- 现状：无事件广播/订阅结构；engine 不产生 `turn.started`/`message.delta`/
  `tool.started`/`tool.finished`/`turn.finished` 事件。
- 契约：DESIGN §8.2 —— `text/event-stream`，实时推送，断线用 messages 补齐。
- 验收：`TestContractSSE` 收到合法首事件；建议另加事件顺序与断线补齐 e2e。
- 备注：SSE 不建事件表是 DESIGN 的明确选择，不要为回放新增表。

### GAP-13 契约测试运行时（P1）— W-P4 已解决

- 现状：`startInProcessWith` 注入确定性 provider + 工具注册表并启动真实 engine
  worker；`TestContractSSE` 改用该 harness，不再有 skip 分支。
- 影响：turn 提交/工具执行/SSE 的端到端契约已真正跑起来。
- 验收：`AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail'`
  全绿，SSE 收到 `message.delta` 与 `turn.finished`。

### GAP-14 cancel / complete（P0）

- 现状：Handler 缺失；`engine.Cancel`（`internal/engine/engine.go:71`）未实现。
- 已具备：`Manager.CancelQueued`、`Manager.SetStatus`（含状态机校验）。
- 契约：cancel 取消 running+queued、会话回 `idle`；complete 进入 `completed` 终态。
- 验收：`TestContractCancelAndComplete`。

### GAP-15 审计（P0）

- 现状：`audit.LoggerImpl.Emit/List/Verify`（`internal/audit/audit.go:71/76/81`）
  全部返回 `ErrNotImplemented`；无哈希链、无 redaction 接入。
- 已具备：schema `audit_events`（含 prev_hash/hash、append-only 触发器）、
  `audit.Event/Filter/VerifyResult` 类型。
- 契约：`GET /sessions/{id}/audit` 分页；`GET /audit/verify` 返回 `ok/checked/...`；
  detail 不含 secret。
- 验收：`TestContractAudit`；另加篡改/尾部截断测试（DESIGN §10.3）。

### GAP-16 状态机接线（P1）

- 现状：`session.Manager` 已实现状态机与终态校验，但 API 没有调用。
- 契约：普通 turn 失败只影响 turn；`completed` 不可再提交；cancel 不把会话置
  `cancelled`。
- 验收：`TestContractCancelAndComplete/complete is terminal`。

### GAP-17 幂等持久化（P0）

- 现状：`idempotency_keys` 表已建（key/method/path/request_hash/response_code/
  response_body/expires_at），但没有仓储方法或 API 使用。
- 契约：同 key 同 body 返回首次响应；不同 body 409；TTL 建议 24h。
- 验收：`TestContractTurnSubmitAndIdempotency`；建议加“重启后仍幂等”的 SQLite 测试。

### GAP-18 queue_position（P1）

- 现状：`engine.SubmitResult`（`internal/engine/engine.go:61`）只有 `TurnID`、
  `Queued`；返回给 API 的 202 无法给出位置。
- 契约：DESIGN §8.2 示例包含 `queue_position`。
- 验收：同会话连续提交两个 turn，位置为 0/1；第一个完成后第二个位置前移。

### GAP-19 请求级审计（P1）

- 现状：无 `api.request` 事件。
- 契约：DESIGN §4.7 事件动作列表，只记 method/path/status，不记 body。
- 验收：一次请求后 audit 中出现 `actor=api,action=api.request`，且无 body/secret。

### GAP-20 loopback / token 文件 / `--allow-remote`（P0）

- 现状：无监听地址校验、无 token 生成/读取、无 flag。
- 契约：DESIGN §3.2/§4.9 —— 默认 loopback；非 loopback 需显式 `--allow-remote`；
  token 文件 0600；常量时间比较。
- 验收：`doctor`/启动日志显示监听地址；非 loopback 无 flag 时拒绝启动。

### GAP-21 405 / 未知路由错误体（P2）

- 现状：Go 1.22 `ServeMux` 默认 405 为文本 `Method Not Allowed`；未知路由为
  `404 page not found`。
- 契约：统一错误体（建议 `method_not_allowed` / `not_found`）。
- 验收：`TestContractRoutes` 的 405/未知路由分支（当前只断言状态码）。

### GAP-22 响应包封/字段名未定稿（P2）

- DESIGN §8 只固定了创建会话、提交 turn、SSE 的示例。以下由 `docs/API.md`
  给出**建议**，需要 W-15 确认后把契约测试收紧：
  - sessions/turns/messages/audit 列表包封与 `next_after*`；
  - `GET /sessions/{id}` 的 usage 字段；
  - cancel/complete 响应；
  - `/audit/verify` 的 `ok/checked/broken_seq/reason`；
  - 错误码表。
- 现状：P3 已按 `docs/API.md` 实现包封；W-P4 的 `contract_errors_test.go` 进一步断言
  每个错误码的 HTTP 状态、`error.code`、`error.message` 与 `error.retryable`，
  `fail_test.go` 覆盖 `internal_error` / `unavailable` / `turn_not_found`。

### GAP-23 文档入口（P2）

- 现状：`docs/API.md` 已建骨架；README 原无链接。
- 已处理：README 增加 API 文档与契约测试入口。

---

## 3. 已具备的基础（W-15 可直接复用）

| 能力 | 位置 | 说明 |
|---|---|---|
| 会话/轮次/消息持久化 | `internal/session/sql_repository.go`、`internal/store/migrations/0001_init.sql` | W-10 已完成，含状态机、队列、消息 seq、恢复 |
| 会话管理 API | `internal/session/manager.go` | Create/Get/List/SetStatus/Enqueue/Claim/Finish/Cancel/Messages/Context |
| OpenAI Provider | `internal/provider/openai` | W-11 已完成（SSE、tool calls、重试、usage） |
| 审计表与触发器 | `0001_init.sql` | `audit_events` append-only；哈希字段已预留 |
| 幂等表 | `0001_init.sql` | `idempotency_keys` 已预留 |
| 领域类型 | `internal/domain/types.go` | Message/ToolCall/ToolSpec/Usage/FinishReason |
| 错误 sentinel | `internal/session/types.go`、`internal/store/store.go` | 可映射为 API 错误码 |

---

## 4. 建议的 W-15 落地顺序

1. **配置 + 启动**：`config.Load/Validate`、token 文件、loopback 校验、`Serve`。
2. **中间件**：鉴权 → body limit → 严格 JSON → 错误体 → `api.request` 审计。
3. **只读端点**：healthz/version/sessions get/list、turns/messages/audit 查询。
4. **写端点**：create session、submit turn、cancel、complete。
5. **幂等 + queue_position**：复用 `idempotency_keys`，扩展 `SubmitResult`。
6. **审计链**：`Emit/List/Verify` + redaction。
7. **SSE**：事件 hub、engine 事件、断线补齐 e2e。
8. **门禁**：`AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run Contract -v`
   全绿，并扩展 in-process harness（GAP-13）。

---

## 5. 复现方式

```bash
# 契约 + 错误码（进程内，真实 SQLite/engine）
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail' -v

# 黑盒模式：对已运行实例
AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
go test ./internal/api -run Contract -v

# 端到端生命周期（session -> tool call -> cancel -> recover）
bash examples/lifecycle/run.sh
```
