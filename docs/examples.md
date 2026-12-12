# 上手示例集

本文是 [`examples/`](../examples) 下三个可运行示例的教程和索引。它们覆盖同一条
HTTP API 的三种使用层次：

| 层次 | 示例 | 适合场景 |
|---|---|---|
| 手工调用 | [`examples/curl`](../examples/curl/README.md) | 第一次接触 API、排查服务、写 shell 脚本 |
| 客户端实现 | [`examples/sse-client`](../examples/sse-client/README.md) | 用 Go 消费 SSE、展示增量输出 |
| 可靠消费 | [`examples/resume`](../examples/resume/README.md) | 网络断线、事件丢失、客户端崩溃后继续 |

三个示例都不需要 API key 或外网。每个 `run.sh` 会：

1. 构建 `agent-runtime` 和确定性的 mock OpenAI provider；
2. 在临时目录启动两者（真实 SQLite、session manager、engine、工具、审计、SSE）；
3. 用对应的客户端走完一个完整 turn；
4. 退出时清理进程和临时目录。

## 0. 环境准备

- Go 1.22+
- `curl`
- `jq`（仅 `examples/curl` 需要）
- 仓库与 `tracekit` 位于同一父目录：

```text
workspace/
├── agent-runtime/
└── tracekit/
```

`go.mod` 里有 `replace medivhc/tracekit => ../tracekit`。单独 clone 时请把两个仓库
放在同一父目录，或自行调整 `replace`。

先确认基础构建通过：

```bash
go build ./...
go test ./...
```

## 1. curl：把 API 跑通

```bash
bash examples/curl/run.sh
```

脚本做 8 件事：

1. `GET /v1/healthz`、`GET /v1/version`
2. `POST /v1/sessions`，带 `Idempotency-Key`
3. 用 `curl -N` 订阅 `GET /v1/sessions/{id}/events`
4. `POST /v1/sessions/{id}/turns`
5. 等待 SSE 里的 `turn.finished`
6. `GET /v1/sessions/{id}/messages?after_seq=0`
7. `GET /v1/sessions/{id}` 查看状态和 usage
8. `GET /v1/audit/verify` 校验哈希链

适合先读脚本再对照 [`docs/API.md`](API.md)。你会看到 SSE 的原始文本：

```text
event: message.delta
data: {"turn_id":"turn_...","text":"...","at":"..."}

event: tool.finished
data: {"turn_id":"turn_...","tool_call_id":"call_1","name":"write_file","status":"succeeded",...}
```

要点：

- **先订阅再提交 turn**，否则最早的 `turn.started` 会错过；
- 非 2xx 响应统一是 `{"error":{"code","message","retryable"}}`；
- `Idempotency-Key` 只对创建会话和提交 turn 生效，重试时请求体必须完全一致；
- SSE 的 `: keepalive` 注释行要忽略。

## 2. sse-client：把手工步骤变成客户端

```bash
bash examples/sse-client/run.sh
```

[`examples/sse-client/main.go`](../examples/sse-client/main.go) 是零第三方依赖的
单文件客户端，重点在 SSE 解析和状态机：

```text
create session
  → open /events (before submit)
  → POST /turns
  → read event: / data: records
      : keepalive          ignore
      turn.started         print status
      message.delta        append text, print immediately
      tool.started         print tool name / call id
      tool.finished        print status
      turn.finished        terminal; stop reading
  → GET /messages?after_seq=0
```

它对以下边界做了处理：

- 多行 `data:` 按换行拼接；
- CRLF 行尾；
- 一个会话里其它 turn 的事件（按 `turn_id` 过滤）；
- 取消 API 发出的无 `turn_id` 汇总事件；
- 流在 `turn.finished` 前结束 → 返回明确错误，并提示用 messages 补齐。

直接对已运行的服务执行：

```bash
go run ./examples/sse-client \
  -base http://127.0.0.1:7419 \
  -token "$(cat "$HOME/.agent-runtime/api-token")" \
  -workspace /tmp/ar-sse \
  -input "在工作区写入 hello.txt，然后告诉我结果"
```

## 3. resume：断点续传

```bash
bash examples/resume/run.sh
```

这是三个示例里最接近生产客户端的一个。它明确处理一个事实：

> `/events` 只做实时推送，**没有历史回放，也不支持 `Last-Event-ID`**。

因此“断点”不是 SSE event id，而是**已落盘消息的 `seq`**。示例用两个进程模拟客户端
崩溃和重启：

```text
process A (start)
  create session
  open /events
  submit turn
  read 1 event
  close connection          ← 模拟网络断开
  save checkpoint {session_id, turn_id, after_seq}

process B (resume)
  load checkpoint
  GET /messages?after_seq=<seq>     ← 补齐断线期间落盘的消息
  if turn still running:
      open /events again            ← 只收新事件
      read until turn.finished
  GET /messages?after_seq=<seq>     ← 补齐最终 assistant 消息
  save checkpoint
```

重复执行 `-mode resume` 时只会恢复 0 条新消息，说明 checkpoint 幂等。

### 为什么这样设计

- SSE 订阅者有 32 条事件缓冲，慢客户端会**丢事件**而不是阻塞 turn；
- 断线期间的事件不会被保存，重连后只能看到新事件；
- `message.delta` 是增量，assistant 消息在 turn 结束时才整体落库；
- 所以可靠客户端要记录消息 `seq`，用 `messages?after_seq=` 补齐，把 SSE 当作低延迟
  展示通道而不是唯一数据源。

如果断线期间 turn 已经结束，resume 会直接走 messages 路径，不等待不会出现的 SSE
终态事件。这也是服务端 API 的设计预期。

## 4. 指向真实模型

三个示例的 `run.sh` 都启动本地 mock。要对接真实 OpenAI 兼容服务，直接启动
`serve`，再把客户端参数指过去：

```bash
export OPENAI_API_KEY=sk-...
cp config.example.json config.json
# 修改 config.json 的 provider.base_url / model
go run ./cmd/agent-runtime serve --config ./config.json

TOKEN=$(cat "$HOME/.agent-runtime/api-token")
go run ./examples/sse-client -base http://127.0.0.1:7419 \
  -token "$TOKEN" -workspace /tmp/ar-real -model gpt-4o-mini
```

curl 和 resume 示例同理，把 `BASE`/`TOKEN` 指向真实服务即可。配置字段见
[`docs/config.md`](config.md)，错误码和重试语义见 [`docs/API.md`](API.md) §6。

## 5. 端口、临时目录与排障

| 变量 | 默认 | 说明 |
|---|---|---|
| `STACK_AGENT_PORT` | `7519` | 示例内 agent-runtime 端口 |
| `STACK_MOCK_PORT` | `7520` | 示例内 mock provider 端口 |
| `STACK_KEEP` | `0` | 设为 `1` 保留临时目录、SQLite、日志 |
| `STACK_MOCK_ARGS` | 空 | 透传给 mock provider，例如 `-delay 1s` |

常见问题：

- **端口占用**：换 `STACK_AGENT_PORT` / `STACK_MOCK_PORT`。
- **`replacement directory ../tracekit does not exist`**：把 `tracekit` 放到
  `agent-runtime` 的同级目录。
- **看不到事件**：先确认 `/v1/healthz` 返回 200，再看保留目录里的 `server.log`。
- **工具没有写文件**：session 的 `workspace` 必须是存在的目录；`write_file` 只允许
  在 workspace 内写。
- **resume 第一次就显示 turn 已结束**：mock 太快，断线窗口内 turn 已完成。这是正常
  路径；`messages?after_seq=` 仍会补齐完整结果。想观察重连，可调大
  `STACK_MOCK_ARGS="-delay 2s"`。

## 6. 相关文档

- HTTP API 契约：[`docs/API.md`](API.md)
- 流式响应与取消：[`docs/streaming.md`](streaming.md)
- 会话恢复：[`docs/recovery.md`](recovery.md)
- 配置与 CLI：[`docs/config.md`](config.md)
- 端到端 demo：[`examples/demo/README.md`](../examples/demo/README.md)
- 生命周期 demo：[`examples/lifecycle/README.md`](../examples/lifecycle/README.md)
