# 快速开始

这份教程分三层：

1. 不需要 API key 的确定性 demo；
2. 用 curl 走一遍真实 HTTP API；
3. 用可运行的 Go 客户端处理 SSE、错误与断线补齐。

完整字段与语义见 [`docs/API.md`](API.md)，配置见 [`docs/config.md`](config.md)。

## 0. 准备

```bash
git clone <repo> agent-runtime
cd agent-runtime

go build ./cmd/agent-runtime
go test ./...
```

> tracekit 已固定到带 tag 的 GitHub 模块（`v0.2.0`），不需要同级 checkout；
> 单独 clone 本仓库即可构建。

## 1. 五分钟 demo（无需 API key）

```bash
bash examples/demo/run.sh
```

脚本会：

1. 构建 `agent-runtime` 与 mock provider；
2. 在 `127.0.0.1:7420` 启动一个确定性的 OpenAI 兼容 provider；
3. 在 `127.0.0.1:7419` 启动真实 `serve`（SQLite、session manager、engine、工具、审计、SSE）；
4. 创建会话、订阅 SSE、提交 turn、消费 `message.delta` / `tool.*` / `turn.finished`；
5. 打印持久化消息、审计链和工作区里的 `hello.txt`。

常用开关：

```bash
DEMO_KEEP=1 bash examples/demo/run.sh            # 保留临时目录和日志
DEMO_AGENT_PORT=8419 DEMO_MOCK_PORT=8420 bash examples/demo/run.sh
DEMO_SANDBOX=1 bash examples/demo/run.sh         # 演示 run_command 允许/拒绝
DEMO_FAIL_FIRST=1 bash examples/demo/run.sh      # 演示 provider 重试
```

细节见 [`examples/demo/README.md`](../examples/demo/README.md)。

再看跨进程的生命周期（取消 + 崩溃恢复）：

```bash
bash examples/lifecycle/run.sh
```

它用真实 HTTP API + SQLite + engine 跑 4 个阶段：正常工具调用、运行中取消、`kill -9`
后重启恢复、以及复用会话继续执行；约 10 秒完成。见
[`examples/lifecycle/README.md`](../examples/lifecycle/README.md)。

## 2. 启动真实服务

也可以用仓库自带的 [`config.example.json`](../config.example.json)：

```bash
export OPENAI_API_KEY=sk-...
cp config.example.json config.json     # 按需修改 base_url / model / sandbox
go run ./cmd/agent-runtime serve --config ./config.json
```

等价的最小配置：

```json
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "provider": {
    "type": "openai",
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-4o-mini",
    "api_key": { "source": "env", "env": "OPENAI_API_KEY" },
    "timeout": "120s",
    "max_retries": 4,
    "retry_backoff": "500ms",
    "retry_max_backoff": "8s"
  }
}
```

```bash
go run ./cmd/agent-runtime serve --config ./config.json
```

首次启动会在 `~/.agent-runtime/api-token` 生成 token。另一个终端：

```bash
export TOKEN=$(cat "$HOME/.agent-runtime/api-token")
export BASE=http://127.0.0.1:7419

curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz"
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/version"
```

预期：

```json
{"status":"ok"}
```

```json
{"version":"0.8.0-dev","commit":"unknown","build_date":"unknown","schema_version":3}
```

> `healthz` 和 `version` 也要求 Bearer token。缺少 token 会得到
> `401 {"error":{"code":"unauthorized",...}}`。

如果只想要一次性任务，不必起 `serve`：

```bash
go run ./cmd/agent-runtime run --config ./config.json --workspace ./scratch \
  "在 hello.txt 里写入一句话"

go run ./cmd/agent-runtime replay                 # 列出已落盘会话
go run ./cmd/agent-runtime replay -session ses_... # 查看转录
```

`run` 会创建会话、等待 turn 结束并打印最终回复；它需要可用的 provider。`serve` 在未配置
provider 时仍可启动为“仅恢复模式”。CLI 细节见 [`docs/config.md`](config.md)。

## 3. curl 走一遍完整调用

下面脚本创建会话、订阅 SSE、提交 turn、等待完成并补齐消息。需要 `curl`；
示例用 `python3` 只做 JSON 字段提取，也可以用 `jq` 替换。

```bash
set -eu
TOKEN=$(cat "$HOME/.agent-runtime/api-token")
BASE=http://127.0.0.1:7419
WS=$(mktemp -d)
mkdir -p "$WS"

# 1) 创建会话
CREATE=$(curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: guide-session-1" \
  -d "{\"title\":\"quickstart\",\"provider\":\"openai\",\"model\":\"gpt-4o-mini\",\"workspace\":\"$WS\"}")

echo "$CREATE"
SID=$(printf '%s' "$CREATE" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')

# 2) 先订阅 SSE（另开终端也可以）
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  -H "Accept: text/event-stream" \
  "$BASE/v1/sessions/$SID/events" &
SSE_PID=$!

# 3) 提交 turn
curl -sS -X POST "$BASE/v1/sessions/$SID/turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: guide-turn-1" \
  -d '{"input":"在工作区写入 hello.txt，内容为 hello，然后告诉我结果"}'

# 4) 等事件流，或手动 Ctrl-C 结束
wait "$SSE_PID" || true

# 5) 读取持久化消息（断线后也这样补齐）
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/$SID/messages?after_seq=0"

# 6) usage 与审计
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID"
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/audit?limit=50"
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/audit/verify"
```

SSE 输出类似：

```text
event: turn.started
data: {"turn_id":"turn_x","status":"queued","at":"..."}

event: turn.started
data: {"turn_id":"turn_x","status":"running","at":"..."}

event: message.delta
data: {"turn_id":"turn_x","text":"正在写入","at":"..."}

event: tool.started
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"write_file","at":"..."}

event: tool.finished
data: {"turn_id":"turn_x","tool_call_id":"call_1","name":"write_file","status":"succeeded","duration_ms":2,"at":"..."}

event: turn.finished
data: {"turn_id":"turn_x","status":"completed","finish_reason":"stop","error_code":"","at":"..."}
```

## 4. 可运行 Go 客户端

`examples/quickstart` 把上面的流程封装成一个真实客户端，并演示错误体解析、可重试错误、
幂等键与断线补齐：

```bash
mkdir -p /tmp/ar-quickstart

go run ./examples/quickstart \
  -base http://127.0.0.1:7419 \
  -workspace /tmp/ar-quickstart \
  -input "在工作区写入 hello.txt，然后告诉我结果"
```

token 解析顺序：

1. `-token`；
2. `AGENT_RUNTIME_TOKEN`；
3. `~/.agent-runtime/api-token`。

其它参数：

```text
-base         默认 http://127.0.0.1:7419
-workspace    会话工作区，默认当前目录
-provider     默认 openai
-model        默认 gpt-4o-mini
-input        提交的输入
-timeout      总超时，默认 60s
-max-retries  可重试错误的最大重试次数，默认 3
```

输出包含：健康检查、会话 ID、SSE 增量与工具事件、最终状态、持久化消息、usage、审计校验。

## 5. 错误处理

### 5.1 统一错误体

所有失败响应都是：

```json
{
  "error": {
    "code": "session_not_found",
    "message": "session not found",
    "retryable": false
  }
}
```

Go 解析：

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

### 5.2 常见错误与处置

| HTTP / `code` | 原因 | 处置 |
|---|---|---|
| `401 unauthorized` | token 缺失/错误 | 读 `<data_dir>/api-token`，确认 `Authorization: Bearer` |
| `400 invalid_request` | JSON 非法、未知字段、必填缺失、空 `input` | 打印 `message`，修正请求体 |
| `404 session_not_found` | 会话 ID 错/游标失效 | 重新创建或重新列出会话 |
| `404 not_found` | 路径写错 | 核对 `docs/API.md` 的路径 |
| `405 method_not_allowed` | 方法写错 | 看响应 `Allow` 头 |
| `409 idempotency_conflict` | 同 key 不同 body/端点 | 换 key，或复用首次请求体 |
| `409 session_terminal` | 会话已 completed/cancelled/failed | 新建会话 |
| `409 queue_full` | 同会话已有 8 个 queued turn | 等待或 `POST /cancel` |
| `413 payload_too_large` | 请求体超过 1 MiB | 缩小 body 或调大 `limits.max_request_body_bytes` |
| `500 internal_error` | 未分类内部错误 | 查服务日志/审计；非幂等请求不要盲目重试 |
| `503 unavailable` | 请求 context 超时 | 指数退避重试；POST 带 `Idempotency-Key` |

### 5.3 重试策略

- 只对 `retryable=true` 或 429/502/503/504 做重试。
- 重试 GET 总是安全。
- 重试 `POST /sessions` 与 `POST /turns` 时必须复用同一个 `Idempotency-Key`，并保证
  body 字节完全一致；否则会得到 `409 idempotency_conflict`。
- `POST /cancel` 与 `POST /complete` 不是幂等中间件覆盖的端点；客户端应避免自动盲重试。
- provider 的内部重试只发生在首个 delta 之前；流式开始后中断按失败/取消处理。

示例（指数退避）：

```go
backoff := 250 * time.Millisecond
for attempt := 0; ; attempt++ {
    err := call()
    if err == nil {
        break
    }
    var ae *apiError
    if !errors.As(err, &ae) || !ae.Retryable || attempt >= 4 {
        return err
    }
    time.Sleep(backoff)
    backoff *= 2
}
```

### 5.4 SSE 断线

SSE 支持 `Last-Event-ID`，会回放每会话最近 256 个事件；但回放窗口在内存中，
进程重启后清空，长期断线也可能滑出窗口。稳妥的姿势：

1. 消费事件时记录已落库消息的 `seq`（通常来自 `messages` 或自己的 turn 状态）；
2. 断线后调用 `GET /v1/sessions/{id}/messages?after_seq=<lastSeq>` 补齐持久消息；
3. 重新订阅 `/events`（可带 `Last-Event-ID` 回放窗口内事件），再提交新的 turn。

`examples/quickstart` 在事件流提前结束时会自动打印 `messages?after_seq=0` 的内容，便于
确认已持久化的部分输出。

## 6. 取消一个长任务

```bash
curl -sS -X POST -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/$SID/cancel"
```

返回：

```json
{"cancelled_turns": 1}
```

- 会取消 running turn 和所有 queued turn；
- running turn 的 provider 请求与命令进程组收到取消；
- 已流出的文本保留，未执行的 tool call 补 `{"error":"cancelled"}`；
- 会话回到 `idle`，之后仍可提交新 turn。

## 7. 观察运行状态

```bash
# 会话详情 + usage
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID"

# 轮次状态
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/turns"

# 审计（工具调用、turn、幂等重放等）
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/audit?limit=100"

# 校验哈希链
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/audit/verify"
```

## 8. 排障

- **启动报 tracekit 模块下载失败**：确认可访问 Go 模块代理；`go env GOPROXY`
  应包含可用的代理，然后 `go mod download`。
- **401**：token 文件权限被改宽会导致启动失败；先 `chmod 600`。客户端每次请求都要带 token。
- **turn 一直 queued**：检查是否配置了 `provider.base_url` 且环境变量中的 key 非空。
- **turn failed + `error_code=auth`**：provider key 错误或 base_url 指向了需要鉴权的网关。
- **turn failed + `error_code=rate_limit`**：降低并发或调大 `provider.max_retries`。
- **工具被拒绝**：`workspace` 必须是已存在目录；文件路径不能越界；`run_command` 需要非空
  `sandbox.command_allowlist`。
- **看不到事件**：先 `GET /v1/healthz`；确认订阅的是同一个 session；慢客户端会丢事件，
  用 `messages` 补齐。
- **端口占用**：改 `listen`，或 demo 用 `DEMO_AGENT_PORT` / `DEMO_MOCK_PORT`。
