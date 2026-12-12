# agent-runtime

**个人 Agent 执行引擎（Go 单二进制）。**

把运行一个可靠的 AI agent 所需的核心能力打包进一个二进制：OpenAI 兼容的模型流式调用、
工具调用循环、进程级工具沙箱、会话/消息/usage 持久化、哈希链审计，以及 loopback HTTP +
SSE API。可跑在任意设备上，供人、脚本或上层编排器（例如 nexus）驱动。

- 第一次使用：看 [`docs/quickstart.md`](docs/quickstart.md)（含可运行示例与错误处理）。
- 想接真实模型：看 [`docs/config.md`](docs/config.md) 的完整配置参考。
- 想调 API：看 [`docs/API.md`](docs/API.md) 的端点、错误码与 SSE 契约。

## 当前实现状态

| 能力 | 状态 |
|---|---|
| `serve`：loopback HTTP API + SSE + SQLite | ✅ 可用 |
| 会话创建/列表/详情，turn 提交/排队/串行执行 | ✅ 可用 |
| OpenAI 兼容 Chat Completions（流式 + 工具调用） | ✅ 可用 |
| 内置工具 `read_file` / `write_file` / `list_dir` | ✅ 可用 |
| 可选 `run_command`（argv allowlist + 进程级沙箱） | ✅ 可用，默认关闭 |
| 崩溃恢复（running → interrupted，队列继续执行） | ✅ 可用 |
| provider_calls usage 记账、会话 usage 聚合 | ✅ 可用 |
| 哈希链审计 + `GET /v1/audit/verify` | ✅ 可用 |
| 多会话并发与全局背压 | ✅ 可用 |
| `run`：不起 HTTP 服务，一次性执行任务 | ✅ 可用 |
| `replay`：列出/导出已落盘会话转录 | ✅ 可用 |
| `doctor`：配置/目录/沙箱/vault 能力自检 | ✅ 可用 |
| 凭据代理 / nexus vault、HTTP 工具 | ⛔ 包已存在但 `serve` 尚未接线 |
| `Last-Event-ID` SSE 断点续传 | ⛔ 不实现；用 `messages?after_seq=` 补齐 |
| TLS、远程多租户 | ⛔ 默认仅 loopback，建议外层隧道/反代 |

> 配置中部分字段会被解析和校验，但运行期作用有限：
> `workspace_root` 只用于 `doctor` 展示；`provider.model` 只作为 `run` 的默认模型，
> `serve` 使用创建会话时传入的 `model`；`credentials.*` / `vault.*` 尚未接入工具；
> `limits.max_turns_per_session` 尚未强制执行（传入 engine 但不参与判断）。
> 每个字段的实际运行期行为见 [`docs/config.md`](docs/config.md)。

## 环境要求

- Go 1.22+（`go.mod` 声明 `go 1.22`）
- 本仓库通过 `replace medivhc/tracekit => ../tracekit` 引用同级目录的 `tracekit`。
  若单独 clone，本仓库需要与 `tracekit` 位于同一父目录。
- SQLite 使用纯 Go 驱动 `modernc.org/sqlite`，无需 cgo。

```bash
go build -o agent-runtime ./cmd/agent-runtime
./agent-runtime version

# 2) 环境自检：配置、SQLite schema、token、工作区、provider、沙箱
./agent-runtime doctor


## 接入真实模型

仓库自带一份可复制的 [`config.example.json`](config.example.json)，`cp` 后按需修改
`base_url` / `model` / `sandbox` 即可。等价的最小配置：

```bash
export OPENAI_API_KEY=sk-...
cat > config.json <<'JSON'
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "workspace_root": "~/.agent-runtime/workspaces",
  "provider": {
    "type": "openai",
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-4o-mini",
    "api_key": { "source": "env", "env": "OPENAI_API_KEY" },
    "timeout": "120s",
    "max_retries": 4,
    "retry_backoff": "500ms",
    "retry_max_backoff": "8s"
  },
  "limits": {
    "max_concurrent_sessions": 8,
    "max_context_bytes": 1048576,
    "max_tool_result_bytes": 65536,
    "max_request_body_bytes": 1048576
  }
}
JSON

go run ./cmd/agent-runtime serve --config ./config.json
```

首次启动会在 `data_dir/api-token` 生成 0600 的 Bearer token。随后：

```bash
TOKEN=$(cat ~/.agent-runtime/api-token)
curl -sS -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7419/v1/healthz
curl -sS -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7419/v1/version
```

> `provider.base_url` 为空时，`serve` 仍会启动并执行崩溃恢复，但不会拉起 turn worker；
> 提交的 turn 会留在队列中。这是“未配置模型时不误调用”的安全默认。


```bash
TOKEN=$(cat ~/.agent-runtime/api-token)
BASE=http://127.0.0.1:7419
WS=/tmp/ar-quickstart
mkdir -p "$WS"

# 1) 创建会话（Idempotency-Key 可安全重试）
curl -sS -X POST "$BASE/v1/sessions" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: demo-session-1" \
  -d "{\"title\":\"demo\",\"provider\":\"openai\",\"model\":\"gpt-4o-mini\",\"workspace\":\"$WS\"}"

# 2) 提交 turn
curl -sS -X POST "$BASE/v1/sessions/ses_.../turns" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: demo-turn-1" \
  -d '{"input":"在工作区写入 hello.txt，然后告诉我结果"}'

# 3) 实时事件（另开终端）
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  -H "Accept: text/event-stream" \
  "$BASE/v1/sessions/ses_.../events"

# 4) 断线后用消息补齐
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_.../messages?after_seq=0"
```

完整的错误处理（错误体解析、哪些错误可重试、幂等冲突、SSE 中断）见
[`docs/quickstart.md`](docs/quickstart.md) 与 [`docs/API.md`](docs/API.md)。

### 不起 HTTP 服务：`run` 与 `replay`

```bash
# 一次性任务：创建会话 → 执行 turn → 等待结束 → 打印最终回复
./agent-runtime run --config ./config.json --workspace ./scratch \
  "在工作区写入 hello.txt，然后告诉我结果"

# 列出已落盘会话
./agent-runtime replay

# 导出某个会话的转录
./agent-runtime replay -session ses_... -format json -out transcript.json
```

`run` 需要可用的 provider（`provider.base_url` 与密钥），否则会直接报错；`serve` 在未配置
provider 时仍可启动为“仅恢复模式”。完整 CLI 参数见 [`docs/config.md`](docs/config.md)。

## 工具与沙箱

默认注册三个文件工具：`read_file`、`write_file`、`list_dir`。它们只允许访问会话
`workspace` 内的路径，并拒绝 `..` 与符号链接逃逸。

`run_command` 默认关闭，只有同时满足以下条件才会注册给模型：

1. `sandbox.enabled=true`（默认就是 true）；
2. `sandbox.command_allowlist` 非空；
3. `agent-runtime serve` 成功构造沙箱 runner。

```json
{
  "sandbox": {
    "enabled": true,
    "max_timeout": "30s",
    "max_output_bytes": 1048576,
    "command_allowlist": ["ls", "/bin/cat"],
    "env_allowlist": ["PATH", "LANG"],
    "landlock": "auto"
  }
}
```

环境变量等价写法：

```bash
export AGENT_RUNTIME_SANDBOX_ENABLED=true
export AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST="ls,/bin/cat"
export AGENT_RUNTIME_SANDBOX_ENV_ALLOWLIST="PATH,LANG"
```

命令以 argv 数组执行，不经过 shell；未授权命令、workspace 外路径、符号链接逃逸都会在
启动进程前被拒绝。Linux 上另有独立进程组、rlimit、清理后的环境变量和 Landlock 文件视图。
能力与边界见 [`docs/sandbox.md`](docs/sandbox.md)。

检查本机能力：

```bash
go run ./cmd/agent-runtime doctor
```

演示允许与拒绝两条路径：

```bash
DEMO_SANDBOX=1 bash examples/demo/run.sh
```

## 目录结构

```text
cmd/agent-runtime/        CLI：serve / run / replay / doctor / version
internal/api/             HTTP 路由、鉴权、错误体、SSE、幂等
internal/engine/          单 turn 的模型/工具循环、调度、取消、恢复
internal/session/         会话/turn 状态机与 SQL 仓储
internal/store/           SQLite 迁移、查询、审计链、usage、幂等表
internal/provider/openai/ OpenAI 兼容 Chat Completions 客户端
internal/tools/           工具注册表、JSON Schema 校验、文件/命令工具
internal/sandbox/         进程级沙箱（argv、路径、rlimit、Landlock）
internal/audit/           哈希链审计与验证
internal/config/          JSON 配置、环境变量覆盖、校验、token 文件
internal/docs/            文档一致性测试（链接/路由/配置/错误码/JSON）
examples/demo/            无 API key 的确定性流式 demo
examples/lifecycle/       取消与崩溃恢复的跨进程生命周期 demo
examples/quickstart/      面向真实服务的可运行客户端示例
examples/curl/            只用 curl + jq 的完整调用示例
examples/sse-client/      零依赖 Go SSE 客户端示例
examples/resume/          断线 + 跨进程续传示例（messages?after_seq=）
config.example.json       可复制的完整配置样例
```

## 文档索引

- 快速开始与错误处理：[`docs/quickstart.md`](docs/quickstart.md)
- 配置与 CLI：[`docs/config.md`](docs/config.md)
- 上手示例集：[`docs/examples.md`](docs/examples.md)
- 流式响应与取消：[`docs/streaming.md`](docs/streaming.md)
- 工具沙箱：[`docs/sandbox.md`](docs/sandbox.md)
- 会话恢复与并发：[`docs/recovery.md`](docs/recovery.md)
- 会话生命周期 demo：[`examples/lifecycle/README.md`](examples/lifecycle/README.md)
- 可观测性（tracekit）：[`docs/tracing.md`](docs/tracing.md)
- 端到端集成联调：[`docs/e2e.md`](docs/e2e.md)
- 总体设计（含未来规划）：[`docs/DESIGN.md`](docs/DESIGN.md)
- 历史契约差距记录：[`docs/api-contract-gaps.md`](docs/api-contract-gaps.md)

## 测试与验收

```bash
go build ./...
go vet ./...
go test ./...

# 严格契约门禁（API 行为 + 错误码）
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail' -v

# 并发/取消相关 race 检查
go test -race ./internal/api ./internal/engine ./internal/session ./internal/tools

# 跨进程生命周期（cancel + crash/recover）
bash examples/lifecycle/run.sh
```

文档一致性由 `internal/docs` 的测试守护：Markdown 相对链接、API 文档与实际路由表、
配置文档与 `internal/config` 的 JSON key/环境变量、文档中的 JSON 示例、错误码表都会在
`go test ./...` 中校验。

## 已知限制

- 仅监听 loopback；没有内置 TLS/鉴权服务器。远程使用请套隧道或反向代理。
- 凭据代理与 nexus vault 适配器尚未接入 `serve`/`run`，`provider.api_key.source=vault`
  会在启动时报 “not wired yet”；`credentials.*` / `vault.*` 仅被 `doctor` 检查。
- `limits.max_turns_per_session` 尚未强制执行；`workspace_root` 仅用于 `doctor`，
  `provider.model` 仅作为 `run` 的默认模型（`serve` 使用会话创建时的 `model`）。
- SSE 不做历史回放，也不支持 `Last-Event-ID`；断线后必须以 `messages?after_seq=` 补齐。
- 审计哈希链能发现链内篡改，不能发现整个尾部被截断。
- 沙箱是进程级隔离，不是容器/VM；同 UID 的恶意代码仍不应被信任。
go build ./cmd/agent-runtime
go test ./...
go vet ./...
```

## 快速开始（无需 API key）

```bash
# 1. 构建（发布构建用 make build，会注入 VERSION/commit/build_date）
# 3. 一键验收：serve -> API -> SSE（含断线重连）-> audit，生成验收报告
bash examples/acceptance/run.sh

# 4. 跑一遍完整生命周期：session -> tool call -> cancel -> 崩溃恢复 -> 续跑
bash examples/lifecycle/run.sh

# 5. 看一次简单 demo（SSE 流式 + write_file + 审计）
bash examples/demo/run.sh
```

`scripts/quickstart.sh`（或 `make quickstart`）会用临时 data_dir 重复上面第 1–2 步，
确保 README 的安装路径在干净环境里可用。`examples/acceptance/run.sh` 用真实二进制、
HTTP/SSE 和 SQLite 跑 `serve → API → SSE → audit`，并在流中途断开连接后用
`Last-Event-ID` 重连，默认把 JSON/Markdown 验收报告写到
`out/acceptance/`（见 [`examples/acceptance/README.md`](examples/acceptance/README.md)）。
`examples/lifecycle/run.sh` 演示取消与崩溃恢复，10 秒左右跑完（见
[`examples/lifecycle/README.md`](examples/lifecycle/README.md)）；
`examples/demo/run.sh` 演示流式与工具调用（见
[`examples/demo/README.md`](examples/demo/README.md)）。三者都在本地启动确定性的
OpenAI 兼容 mock provider，不需要联网或密钥。
另一个更接近生产调用的可运行示例是 [`examples/quickstart`](examples/quickstart/main.go)：

```bash
go run ./examples/quickstart \
  -base http://127.0.0.1:7419 \
  -workspace /tmp/ar-quickstart \
  -input "在工作区写入 hello.txt，然后告诉我结果"
```

它会展示：Bearer 鉴权、幂等键、SSE 消费、断线后的 `messages` 补齐、统一错误体解析，
以及 usage/审计校验。

三个客户端上手示例见 [`examples/README.md`](examples/README.md) 与
[`docs/examples.md`](docs/examples.md)。每个 `run.sh` 都会在临时目录启动确定性的
mock provider 和真实 `agent-runtime serve`，不需要 API key 或联网：

```bash
bash examples/curl/run.sh        # curl + jq：创建会话、SSE、turn、messages、usage、审计
bash examples/sse-client/run.sh  # Go SSE 客户端：keepalive、多行 data、工具事件
bash examples/resume/run.sh      # 断线续传：checkpoint + messages?after_seq= 补齐
```

### 一次完整调用
> 版本号记录在 [`VERSION`](VERSION)，变更见 [`CHANGELOG.md`](CHANGELOG.md)。发布构建与
> 跨平台归档（含 `SHA256SUMS` / `release.json`）使用 `make release`；发布流程与验收清单
> 见 [`docs/release.md`](docs/release.md)。

- 发布工程与验收：[`docs/release.md`](docs/release.md)
- 一键验收 demo：[`examples/acceptance/README.md`](examples/acceptance/README.md)
- HTTP API：[`docs/API.md`](docs/API.md)
