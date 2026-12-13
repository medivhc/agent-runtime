# 示例 3：断点续传（SSE 断线 + messages 补齐）

这个示例演示 agent-runtime 推荐的“断点续传”方式。要点先说清楚：

> `/v1/sessions/{id}/events` 支持标准 `Last-Event-ID`，会回放每会话最近 256 个
> 事件；但这个窗口在内存里、进程重启后清空。真正持久的断点是已经落盘的消息
> `seq`。因此示例不依赖 SSE 游标：断线后重新订阅 `/events` 接收新事件，漏掉的
> 输出用 `GET /v1/sessions/{id}/messages?after_seq=<seq>` 补齐。

示例用两个进程模拟真实的客户端崩溃/重连：

1. **start**：创建会话、先订阅 SSE、提交 turn；收到 1 个事件后主动关闭连接并退出。
   turn 继续在服务端执行。客户端把 `session_id`、`turn_id`、`after_seq` 写进
   checkpoint JSON。
2. **resume**：新进程读取 checkpoint，先用 `messages?after_seq=` 拉取断线期间落盘的
   消息；如果 turn 还在跑，再重新订阅 `/events` 继续接收实时事件；结束时再补齐一次
   最终 assistant 消息，并推进 checkpoint。
3. **再次 resume**：checkpoint 已是最新，应该只恢复 0 条消息，证明续传是幂等的。

## 一键运行（无需 API key）

```bash
bash examples/resume/run.sh
```

脚本会启动确定性的 mock provider（每次 completion 延迟 2s，留出断线窗口）和真实的
`agent-runtime serve`。依赖：`go`、`curl`。

输出关键片段：

```text
=== phase 1: start, stream one event, then drop the connection ===
session: ses_...
workspace: /tmp/agent-runtime-example.xxxx/workspace
turn:    turn_...
--- live events (will drop early) ---

[turn.started] status=queued

connection dropped after 1 event(s); turn keeps running server-side
checkpoint: /tmp/.../resume-state.json (session=ses_... turn=turn_... after_seq=0 或 1)

=== phase 2: resume in a new process ===
loaded checkpoint: /tmp/.../resume-state.json
  session=ses_... turn=turn_... after_seq=0 或 1
SSE replay window is bounded; recovering durable messages first.
recovered 0 message(s) after seq=0 或 1
checkpoint after_seq=0 或 1
turn status: running
turn still running; reconnecting to /events for live events

[tool.started] write_file call_demo_1
[tool.finished] write_file succeeded
已写入 hello.txt（agent-runtime demo）...

[turn.finished] status=completed finish_reason=stop error_code=
recovered 4 message(s) after seq=0（若 phase 1 已保存 user 消息，则为 3 条）
  user      ...
  assistant ...
  tool      call_demo_1      {"bytes":30,"path":"hello.txt"}
  assistant 已写入 hello.txt ...
checkpoint after_seq=4
resume complete; final after_seq=4

=== phase 3: resume again; checkpoint should be stable (0 new messages) ===
recovered 0 message(s) after seq=4
turn finished during the gap; no live events remain. durable view is complete.
```

保留临时目录和 checkpoint 便于观察：

```bash
STACK_KEEP=1 bash examples/resume/run.sh
```

## 手动执行

先启动服务并准备一个状态文件：

```bash
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419
STATE=/tmp/ar-resume.json

# 阶段 1：断线
go run ./examples/resume \
  -mode start -state "$STATE" \
  -base "$BASE" -token "$TOKEN" \
  -workspace /tmp/ar-resume-ws -drop-after 1

# 阶段 2：新进程续传
go run ./examples/resume \
  -mode resume -state "$STATE" \
  -base "$BASE" -token "$TOKEN"
```

checkpoint 文件内容：

```json
{
  "session_id": "ses_...",
  "turn_id": "turn_...",
  "after_seq": 4,
  "updated_at": "2026-12-12T..."
}
```

它不包含 token 或消息正文，只保存续传所需的游标。

## 参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-mode` | `start` | `start` 或 `resume` |
| `-state` | `resume-state.json` | checkpoint 文件路径 |
| `-drop-after` | `1` | 收到目标 turn 的 N 个事件后模拟断线；`0` 表示不断线 |
| `-base` | `http://127.0.0.1:7419` | agent-runtime 地址 |
| `-token` | `AGENT_RUNTIME_TOKEN` 或 `~/.agent-runtime/api-token` | Bearer token |
| `-workspace` | `.` | `start` 模式的会话工作区 |
| `-timeout` | `60s` | 整体超时 |

## 为什么不能只靠 SSE 续传？

- SSE 的实时订阅缓冲和回放窗口都是每会话 256 条；慢客户端会**丢事件而不是阻塞
  turn**，带 `Last-Event-ID` 重连可以补回窗口内的事件。
- 回放窗口只在内存中，进程重启后清空；长时间断线也可能滑出窗口。此时响应头
  `X-SSE-Replay-Truncated: true` 会提示缺口。
- `message.delta` 是增量文本，assistant 消息在 turn 结束时才整体落盘。断线后
  `messages` 能拿到完整最终消息，但拿不到逐 token 的历史事件。
- 因此可靠客户端应同时做两件事：**记录消息 `seq` 作为持久 checkpoint**，并在
  重连后用 `messages?after_seq=` 补齐；SSE 只用于低延迟展示。

更多契约见 [`docs/API.md`](../../docs/API.md) §2.8 / §2.9 和
[`docs/streaming.md`](../../docs/streaming.md) §1。
