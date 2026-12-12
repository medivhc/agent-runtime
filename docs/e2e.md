# 端到端集成联调（P3）

本文说明 P3 的端到端测试：用**真实 HTTP 服务 + 真实 SQLite + 真实 turn 执行循环**
覆盖「创建会话 → 提交 turn → 模型调用 → 工具调用 → SSE 事件 → 消息/usage/审计」
整条链路。目标是让契约之外的行为（落盘、记账、审计链）也有可执行断言，而不是只验证
HTTP 状态码。

相关文档：

- HTTP 契约：[`docs/API.md`](./API.md)
- 流式与取消：[`docs/streaming.md`](./streaming.md)
- 契约差距清单：[`docs/api-contract-gaps.md`](./api-contract-gaps.md)

## 1. 测试环境

`internal/api/contract_test.go` 的 `startInProcessWith` 会启动**生产同款**组件：

```text
httptest.Server
   └─ api.Server（鉴权、路由、错误体、SSE、审计中间件）
        ├─ session.Manager → session.SQLRepository → store.Store（临时目录 agent.db）
        ├─ engine.Engine（worker 扫描 queued turn，执行模型/工具循环）
        └─ audit.Logger（哈希链写入 SQLite）
```

与生产唯一的差别是注入点：

| 依赖 | 生产 | 测试 |
|---|---|---|
| Provider | `provider/openai` | 进程内脚本化 provider（可控 delta / tool calls / 错误） |
| Tools | `tools.RegisterFileTools` 等 | 同一注册表，工作区指向 `t.TempDir()` |
| Token | `~/.agent-runtime/api-token` | 固定测试 token |
| 传输 | loopback TCP | `httptest.NewServer` |

因此这些测试同时覆盖了路由、state machine、SQL、SSE hub 与审计链，而不是各自 mock。

## 2. 运行方式

```bash
# 全部契约 + 错误码 + e2e（in-process）
go test ./internal/api -run 'Contract|Fail' -v

# 门禁模式：任一失败即失败（无 skip 分支）
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail' -v

# 只跑工具循环 e2e
go test ./internal/api -run TestContractToolLoopEndToEnd -v

# 黑盒模式：对已运行实例执行契约套件（不跑注入 provider 的 e2e）
AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
go test ./internal/api -run Contract -v
```

> 注入 provider 的用例需要进程内 harness；黑盒模式只执行不依赖脚本 provider 的契约项。

## 3. 工具循环（`TestContractToolLoopEndToEnd`）

脚本化 provider 按请求次数推进：

```text
第 1 次调用：delta "writing "  + tool_call write_file(note.txt, "hello e2e\n")
        │
        ├─ 引擎执行 write_file → 落盘 → 写 tool 消息
        ▼
第 2 次调用：delta "reading "  + tool_call read_file(note.txt)
        │
        ├─ 引擎执行 read_file → 结果写 tool 消息
        ▼
第 3 次调用：delta "done" → finish_reason=stop
```

每次调用返回 usage：prompt=10、completion=5、total=15，共 3 次。

断言清单：

| 层 | 断言 |
|---|---|
| SSE | 收到该 turn 的 `turn.finished`，`status=completed` |
| turn | `GET /turns` 中该 turn 为 `completed` |
| 文件系统 | `$workspace/note.txt` 内容等于 `hello e2e\n` |
| 消息 | 角色顺序 `user, assistant, tool, assistant, tool, assistant`；tool 消息的 `tool_call_id` 分别对应 write/read；read 结果包含文件内容 |
| 上下文 | 第 3 次 provider 请求的 messages 中包含 read_file 的工具结果（证明循环从持久化历史构建上下文） |
| usage | session `usage` = prompt 30 / completion 15 / total 45，cost > 0（3 次 `provider_calls` 聚合） |
| 审计 | 存在 `session.create`、`turn.queued`、`turn.start`、`tool.start`×2、`tool.finish`×2、`turn.finish`；`GET /v1/audit/verify` 返回 `ok=true` 且 `checked>0` |

## 4. provider 失败（`TestContractTurnFailureSurfacesErrorCode`）

脚本 provider 直接返回 `provider.Error{Kind: rate_limit}`：

- SSE `turn.finished`：`status=failed`、`error_code=rate_limit`
- 持久化 turn：`status=failed`、`finish_reason=error`、`error_code=rate_limit`
- session 回到 `idle`（单个 turn 失败不影响会话状态）
- 该次调用仍写入 `provider_calls`（`status=failed`、`error_code=rate_limit`）

## 5. 取消与部分输出（`TestContractCancelPropagatesToProvider`）

provider 推送首个 delta 后阻塞，测试随后调用 `POST /v1/sessions/{id}/cancel`：

- 取消经 turn context 传播到 provider 的 `ChatStream`（provider 观察到 `ctx.Done()`）
- API 返回 `cancelled_turns >= 1`
- 已流出的文本以部分 `assistant` 消息落库，断线后用 `messages?after_seq=` 可补齐
- turn 落盘 `cancelled`，session 回 `idle`
- SSE 收到该 turn 的 `turn.finished(status=cancelled)`
- 审计记录 `session.cancel` / `turn.finish(outcome=cancelled)`

## 6. 生命周期 demo：cancel + crash/recover（`examples/lifecycle`）

进程内用例之外，[`examples/lifecycle/run.sh`](../examples/lifecycle/run.sh) 用**真实进程 +
真实 HTTP API + 真实 SQLite** 跑完整生命周期，用来验证跨进程的恢复语义：

| 阶段 | 动作 | 断言 |
|---|---|---|
| 1 | 创建会话，提交 turn，mock 返回 `write_file` | turn `completed`，文件落盘 |
| 2 | 提交 turn，运行中 `POST /cancel` | turn `cancelled`，无工具副作用 |
| 3 | 提交 turn，运行中 `kill -9` 进程，重启 | turn `interrupted`，session `idle` |
| 4 | 在原会话再提交 turn | turn `completed`，复用同一会话 |

运行：

```bash
bash examples/lifecycle/run.sh
# 可调端口与延迟窗
LIFECYCLE_AGENT_PORT=17419 LIFECYCLE_MOCK_PORT=17420 LIFECYCLE_DELAY=2s \
  bash examples/lifecycle/run.sh
```

它补上了进程内 harness 覆盖不到的部分：崩溃恢复事务、跨进程 turn 状态、重启后 token 复用。

## 7. 一键验收（P6）

[`examples/acceptance/run.sh`](../examples/acceptance/run.sh) 用真实二进制、真实
HTTP/SSE 与 SQLite 跑完整的 `serve → API → SSE → audit`，并注入一次 SSE 断线：

```bash
bash examples/acceptance/run.sh
# 或 make acceptance
```

流程：

1. 构建 `agent-runtime`、mock provider、acceptance client
2. 启动 `serve`，健康检查与 `/v1/version`
3. 创建会话、订阅 SSE、提交 turn
4. 收到首个 `message.delta` 后主动断开连接
5. 等待 turn `completed`，用 `Last-Event-ID` 重连并校验事件 id 连续、文本无缺口
6. 校验消息落盘、工作区文件、审计动作与 `/v1/audit/verify`
7. 写出 `out/acceptance/acceptance-report.{json,md}`

验收报告包含版本/commit/build_date、session/turn、SSE 首尾事件 id、断线前后事件数、
重建文本，以及逐项 PASS/FAIL 表。详见
[`examples/acceptance/README.md`](../examples/acceptance/README.md) 与
[`docs/release.md`](./release.md)。

## 8. 与生产 smoke 的关系

进程内 e2e 不能替代真实 provider 的 smoke。发布前仍建议：

```bash
# 1. 启动服务（真实 SQLite / token / loopback）
agent-runtime serve --config ~/.agent-runtime/config.json

# 2. 健康检查
curl -s -H "Authorization: Bearer $(cat ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/healthz

# 3. 创建会话并提交 turn
curl -s -X POST http://127.0.0.1:7419/v1/sessions \
  -H "Authorization: Bearer $(cat ~/.agent-runtime/api-token)" \
  -H 'Content-Type: application/json' \
  -d '{"provider":"openai","model":"gpt-4o-mini","workspace":"/tmp/ar-smoke"}'

# 4. 订阅 SSE，同时提交 turn，观察 message.delta / turn.finished
curl -N -H "Authorization: Bearer $(cat ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/sessions/<id>/events
```

真实 provider smoke 关注：鉴权、网络错误重试、真实 token 计费、SSE 心跳与断线重连后的
`messages?after_seq=` 补齐。确定性行为以本文 e2e 为准。
