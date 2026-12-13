# 示例 2：独立 SSE 客户端（Go）

[`main.go`](main.go) 是一个零第三方依赖的参考客户端。它把 SSE 协议细节留在客户端，
不依赖任何 SDK：

- 先订阅 `GET /v1/sessions/{id}/events`，再提交 turn，避免错过 `turn.started`；
- 解析 `event:` / `data:` 字段，支持多行 `data`、CRLF 和 `:` 开头的 keepalive 注释；
- 只处理目标 `turn_id` 的事件，忽略其它 turn 和取消汇总事件；
- 打印 `message.delta` 的增量文本以及 `tool.started` / `tool.finished`；
- 收到 `turn.finished` 后退出，再用 `GET /messages?after_seq=0` 打印落盘消息；
- 流在终态前断开时返回明确错误，并提示用 messages 补齐。

## 一键运行（无需 API key）

```bash
bash examples/sse-client/run.sh
```

脚本会启动确定性的 mock provider 和真实的 `agent-runtime serve`，然后运行客户端。
依赖：`go`、`curl`。输出类似：

```text
health:  ok
version: dev (commit dev)
session: ses_... (idle)
workspace: /tmp/agent-runtime-example.xxxx/workspace
turn:    turn_... (queued)
--- events ---

[turn.started] status=queued

[turn.started] status=running

[tool.started] write_file call_demo_1
[tool.finished] write_file succeeded
已写入 hello.txt（agent-runtime demo），并已通过 write_file 工具落盘。

[turn.finished] status=completed finish_reason=stop error_code=

--- persisted messages ---
user      请调用 write_file ...
assistant
tool      call_demo_1      {"bytes":30,"path":"hello.txt"}
assistant 已写入 hello.txt ...
```

额外参数会透传给客户端，例如换输入或延长超时：

```bash
bash examples/sse-client/run.sh -input "列出工作区" -timeout 90s
STACK_KEEP=1 bash examples/sse-client/run.sh
```

## 对已经运行的服务手动执行

```bash
go run ./examples/sse-client \
  -base http://127.0.0.1:7419 \
  -token "$(cat "$HOME/.agent-runtime/api-token")" \
  -workspace /tmp/ar-sse \
  -input "在工作区写入 hello.txt，然后告诉我结果"
```

参数：

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-base` | `http://127.0.0.1:7419` | agent-runtime 地址 |
| `-token` | `AGENT_RUNTIME_TOKEN` 或 `~/.agent-runtime/api-token` | Bearer token |
| `-workspace` | `.` | 会话工作区（不存在会自动创建） |
| `-provider` / `-model` | `openai` / `gpt-4o-mini` | 写入会话的模型信息 |
| `-input` | 写入 hello.txt 的中文指令 | turn 输入 |
| `-timeout` | `60s` | 整体超时 |

## SSE 客户端必须处理的点

1. **先订阅再提交**：不带游标时 `/events` 只推送订阅之后的实时事件；断线重连可带
   `Last-Event-ID` 回放每会话最近 256 个事件。
2. **忽略 keepalive**：服务端每 15 秒发一行 `: keepalive`。
3. **按 turn 过滤**：一个会话可能连续提交多个 turn；事件里带 `turn_id`。
4. **终态以 `turn.finished` 为准**：`message.delta` 只是增量，不能据此判断完成。
5. **超窗后用 messages 补齐**：记录已收到的消息 `seq`，调用
   `GET /messages?after_seq=<seq>`；回放窗口只在内存中，进程重启或滑出窗口后
   仍需用消息补齐。
6. **错误体统一**：非 2xx 响应按
   `{"error":{"code","message","retryable"}}` 解析；`503` 可按退避重试，
   非幂等 POST 必须带 `Idempotency-Key` 才能安全重试。
