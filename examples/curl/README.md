# 示例 1：用 curl 走完一次完整调用

这个示例只使用 `curl` + `jq`，演示一个 API 客户端最常用的 8 步：

1. `GET /v1/healthz`、`GET /v1/version`
2. `POST /v1/sessions`（带 `Idempotency-Key`）
3. 先订阅 `GET /v1/sessions/{id}/events`（SSE，`curl -N`）
4. `POST /v1/sessions/{id}/turns`
5. 从 SSE 里等待 `turn.finished`
6. `GET /v1/sessions/{id}/messages?after_seq=0` 读取持久化消息
7. `GET /v1/sessions/{id}` 查看状态与 usage
8. `GET /v1/audit/verify` 校验审计哈希链

## 一键运行（无需 API key）

```bash
bash examples/curl/run.sh
```

脚本会构建并启动一个确定性的 mock provider 和真实的 `agent-runtime serve`
（临时 SQLite + 真实 engine + 真实工具），用完自动清理。依赖：`go`、`curl`、`jq`。

输出片段：

```text
=== 1. health / version ===
{ "status": "ok" }
...
=== 5. SSE transcript (curl -N) ===
event: turn.started
data: {"turn_id":"turn_...","status":"queued","at":"..."}

event: message.delta
data: {"turn_id":"turn_...","text":"已写入","at":"..."}

event: tool.finished
data: {"turn_id":"turn_...","name":"write_file","status":"succeeded",...}

event: turn.finished
data: {"turn_id":"turn_...","status":"completed","finish_reason":"stop","error_code":"","at":"..."}

=== 6. persisted messages (GET /messages?after_seq=0) ===
1	user	-	请调用 write_file ...
2	assistant	-	(empty)
3	tool	call_demo_1	{"bytes":30,"path":"hello.txt"}
4	assistant	-	已写入 hello.txt ...
```

保留临时目录（SQLite、日志、生成的文件）便于排障：

```bash
STACK_KEEP=1 bash examples/curl/run.sh
```

## 对已经运行的服务手动执行

先启动服务并取得 token：

```bash
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419
WS=$(mktemp -d)
mkdir -p "$WS"
```

创建会话：

```bash
curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-session-1' \
  -d "{\"title\":\"demo\",\"provider\":\"openai\",\"model\":\"gpt-4o-mini\",\"workspace\":\"$WS\"}"
```

把返回的 `id` 存到 `SID`，然后先订阅 SSE（另开终端，或像 `run.sh` 一样放到后台）：

```bash
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  -H 'Accept: text/event-stream' \
  "$BASE/v1/sessions/$SID/events"
```

提交 turn：

```bash
curl -sS -X POST "$BASE/v1/sessions/$SID/turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-turn-1' \
  -d '{"input":"在工作区写入 hello.txt，然后告诉我结果"}'
```

结束后补齐消息：

```bash
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/$SID/messages?after_seq=0"
```

## 关键点

- **先订阅再提交**：不带游标时 `/events` 只推送订阅之后的实时事件；断线重连可带
  `Last-Event-ID` 回放最近 256 个事件（见 [`docs/API.md`](../../docs/API.md) §2.9）。
- **超出窗口后用 messages 补齐**：记录已拿到的消息 `seq`，用
  `GET /messages?after_seq=<seq>` 补齐回放窗口之外或进程重启后丢失的事件。
- **POST 重试要带幂等键**：`Idempotency-Key` 只对创建会话和提交 turn 生效；
  相同 key + 相同请求体会直接重放首次响应。
- **错误体统一**：失败响应是
  `{"error":{"code":"...","message":"...","retryable":false}}`，程序应判断 `code`
  和 `retryable`，不要解析 `message` 做分支。
- SSE 中 `:` 开头的是心跳注释（`keepalive`），应忽略。
