# agent-runtime

**个人 Agent 执行引擎（Go 单二进制）。**

把"运行一个可靠的 AI agent"所需的一切打包成一个跨平台二进制：工具沙箱、凭据代理、
会话持久化、审计日志。可跑在任意设备上，被 nexus 网络编排（`nexus publish` 直接发布）。

## 设计目标

1. **单二进制**：无 Python/Node 依赖，scp 过去就能跑
2. **工具沙箱**：工具调用跑在受控环境（工作区白名单、命令过滤、资源限额）
3. **凭据代理（规划）**：目标是由本地 vault 按授权发放短期租约，agent 不直接持有明文密钥；
   当前 provider key 仍通过环境变量注入，工具侧租约/egress 尚未接入（见 docs/DESIGN.md §4.6）。
4. **会话持久化**：会话/工具调用历史落盘，可续跑、可回放（借鉴 platoon 的录制回放思想）
5. **审计**：每次工具调用、凭据取用都有结构化日志
6. **编排**：暴露 HTTP API，接受上层（nexus/人）派发的任务

## 技术选型（W-01 复核）

- Go 1.22+，依赖最小化
- 模型调用层抽象 LLMProvider 接口（OpenAI 兼容协议起步）
- 本地存储 SQLite（modernc.org/sqlite 纯 Go 驱动，免 cgo）

## 五分钟上手（无需 API key）

```bash
# 1. 构建（发布构建用 make build，会注入 VERSION/commit/build_date）
go build -o agent-runtime ./cmd/agent-runtime
./agent-runtime version

# 2. 检查环境：配置、SQLite schema、API token、工作区、provider、沙箱
./agent-runtime doctor

# 3. 一键验收：serve -> API -> SSE（含断线重连）-> audit，生成验收报告
bash examples/acceptance/run.sh

# 4. v0.8.0 发布演示：多客户端 token、热轮换、每客户端配额、端到端 turn
bash examples/release-demo/run.sh --check

# 5. 跑一遍完整生命周期：session -> tool call -> cancel -> 崩溃恢复 -> 续跑
bash examples/lifecycle/run.sh

# 6. 看一次简单 demo（SSE 流式 + write_file + 审计）
bash examples/demo/run.sh
```

`scripts/quickstart.sh`（或 `make quickstart`）会用临时 data_dir 重复上面第 1–2 步，
确保 README 的安装路径在干净环境里可用。`examples/acceptance/run.sh` 用真实二进制、
HTTP/SSE 和 SQLite 跑 `serve → API → SSE → audit`，并在流中途断开连接后用
`Last-Event-ID` 重连，默认把 JSON/Markdown 验收报告写到
`out/acceptance/`（见 [`examples/acceptance/README.md`](examples/acceptance/README.md)）。
`examples/release-demo/run.sh` 聚焦 v0.8.0 发布能力，并把输出与
[`expected-output.txt`](examples/release-demo/expected-output.txt) 对比（见
[`examples/release-demo/README.md`](examples/release-demo/README.md)）。
`examples/lifecycle/run.sh` 演示取消与崩溃恢复，10 秒左右跑完（见
[`examples/lifecycle/README.md`](examples/lifecycle/README.md)）；
`examples/demo/run.sh` 演示流式与工具调用（见
[`examples/demo/README.md`](examples/demo/README.md)）。这些示例都在本地启动确定性的
OpenAI 兼容 mock provider，不需要联网或密钥。

## 接入真实模型

```bash
export OPENAI_API_KEY=sk-...
cp config.example.json config.json      # 按需修改 base_url / model / sandbox
./agent-runtime serve --config config.json

TOKEN=$(cat ~/.agent-runtime/api-token)
curl -sS -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7419/v1/healthz
```

也可以不起 HTTP 服务，直接跑一次性任务：

```bash
./agent-runtime run --workspace ./scratch "在 hello.txt 里写入一句话"
./agent-runtime replay                 # 列出已落盘会话
./agent-runtime replay -session ses_... # 查看转录
```

配置字段、环境变量覆盖与 CLI 用法见 [`docs/config.md`](docs/config.md)；完整的可复制
样例是 [`config.example.json`](config.example.json)。Provider 超时、重试次数和指数退避
均可通过配置文件或 `AGENT_RUNTIME_PROVIDER_*` 环境变量调整；流式中断、取消和工具调用
补全的语义见 [`docs/streaming.md`](docs/streaming.md)。

版本号记录在 [`VERSION`](VERSION)，变更见 [`CHANGELOG.md`](CHANGELOG.md)。发布构建与
跨平台归档（含 `SHA256SUMS` / `release.json`）使用 `make release`。发布前可用
`make release-gate` 一次执行质量、契约、模块、产品验收、发布演示和归档校验，
报告写入 `out/release-gate/`；快速模式为 `make release-gate-fast`。v0.8.0 发布说明见
[`RELEASE_NOTES.md`](RELEASE_NOTES.md)，平台支持矩阵见
[`docs/PLATFORMS.md`](docs/PLATFORMS.md)，发布流程与验收清单见
[`docs/release.md`](docs/release.md)，GA 准入门槛见
[`docs/ga-checklist.md`](docs/ga-checklist.md)，升级/回滚见
[`docs/upgrade.md`](docs/upgrade.md)。

## HTTP API 速览

`agent-runtime serve` 默认监听 `127.0.0.1:7419`。所有 `/v1/*` 端点（包括
`healthz`/`version`）都要求 `Authorization: Bearer <api-token>`；token 首次启动时
写入 `<data_dir>/api-token`（`0600`）。运维指标端点是 `/metrics`，不在 `/v1` 下，
默认不需要 token，便于本机 Prometheus 抓取。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/v1/healthz` | 存活检查，不查询 DB |
| `GET` | `/v1/version` | `version` / `commit` / `build_date` / `schema_version` |
| `GET` | `/metrics` | Prometheus 文本指标：请求数、延迟直方图、错误码与构建信息 |
| `POST` | `/v1/sessions` | 创建会话（`provider`/`model`/`workspace` 必填） |
| `GET` | `/v1/sessions` | 会话列表（`status`/`limit`/`after`） |
| `GET` | `/v1/sessions/{id}` | 会话详情 + token/cost `usage` |
| `POST` | `/v1/sessions/{id}/turns` | 提交 turn，`202` 入队（支持 `Idempotency-Key`） |
| `GET` | `/v1/sessions/{id}/turns` | turn 列表（`after_seq`/`limit`） |
| `GET` | `/v1/sessions/{id}/messages` | 消息列表，用于断线补齐 |
| `GET` | `/v1/sessions/{id}/events` | SSE 实时事件，支持 `Last-Event-ID` 续传 |
| `POST` | `/v1/sessions/{id}/cancel` | 取消 running + queued turn |
| `POST` | `/v1/sessions/{id}/complete` | 标记会话完成 |
| `GET` | `/v1/sessions/{id}/audit` | 审计事件分页 |
| `GET` | `/v1/audit/verify` | 校验审计哈希链 |

```bash
TOKEN=$(cat ~/.agent-runtime/api-token)
BASE=http://127.0.0.1:7419
curl -sS -X POST "$BASE/v1/sessions" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"provider":"openai","model":"gpt-5.6-terra","workspace":"/tmp/ws"}'
curl -sS -N -H "Authorization: Bearer $TOKEN" \
  "$BASE/v1/sessions/ses_.../events"
curl -sS "$BASE/metrics" | head
```

完整字段、错误码、分页与 SSE 语义见 [`docs/API.md`](docs/API.md)；P26/P27/P28 固定的
请求/响应形状、SSE 事件字段、幂等、分页与错误码边界见
[`docs/api-contract.md`](docs/api-contract.md)。指标目录、Prometheus 抓取配置与
PromQL 示例见 [`docs/observability.md`](docs/observability.md)。

## 工具沙箱与 `run_command`

`run_command` 默认关闭。配置非空 allowlist 后才会注册：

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

或使用环境变量：

```bash
export AGENT_RUNTIME_SANDBOX_ENABLED=true
export AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST="ls,/bin/cat"
```

命令以 argv 数组执行，不经过 shell；工作区外的路径、符号链接逃逸、未授权命令都会
被拒绝。Linux 上另有独立进程组、rlimit、清理后的环境变量和 Landlock 文件视图；
Windows 使用 Job Object（进程树/内存/CPU/进程数）和受限令牌替代 rlimit；
Android/Termux 继承 Linux 能力，内核不支持时自动降级。能力与限制见
[`docs/sandbox.md`](docs/sandbox.md)，平台安装矩阵见
[`docs/PLATFORMS.md`](docs/PLATFORMS.md)。

检查本机能力：

```bash
go run ./cmd/agent-runtime doctor
```

离线演示允许和拒绝两条路径：

```bash
DEMO_SANDBOX=1 bash examples/demo/run.sh
```

## 工作包

见 docs/coordinator/00-overview.md 与 issues。

## 文档与契约

- 总体设计：[`docs/DESIGN.md`](docs/DESIGN.md)
- 平台支持（Linux / Windows / Android）：[`docs/PLATFORMS.md`](docs/PLATFORMS.md)
- Android 与 gomobile 绑定评估：[`docs/android.md`](docs/android.md)
- 配置与 CLI：[`docs/config.md`](docs/config.md)
- v0.8.0 发布说明：[`RELEASE_NOTES.md`](RELEASE_NOTES.md)
- 升级与回滚：[`docs/upgrade.md`](docs/upgrade.md)
- 发布手册（逐步清单 + 自动化校验）：[`RELEASE.md`](RELEASE.md)
- 发布工程与验收：[`docs/release.md`](docs/release.md)
- 发布门禁（一键质量 + 验收 + 归档校验）：[`docs/release-gate.md`](docs/release-gate.md)
- 常见问题（FAQ，12 条）：[`docs/faq.md`](docs/faq.md)
- 故障排查手册（症状/诊断/处理）：[`docs/troubleshooting.md`](docs/troubleshooting.md)
- 一键验收 demo：[`examples/acceptance/README.md`](examples/acceptance/README.md)
- 发布演示（v0.8.0）：[`examples/release-demo/README.md`](examples/release-demo/README.md)
- 产品视角验收报告：[`docs/product-acceptance.md`](docs/product-acceptance.md)
- 性能基准（首 token / 并发）：[`docs/benchmarks.md`](docs/benchmarks.md)
- 会话生命周期 demo：[`examples/lifecycle/README.md`](examples/lifecycle/README.md)
- HTTP API：[`docs/API.md`](docs/API.md)
- API 请求/响应契约（P26/P27/P28）：[`docs/api-contract.md`](docs/api-contract.md)
- 流式响应与取消：[`docs/streaming.md`](docs/streaming.md)
- 工具沙箱：[`docs/sandbox.md`](docs/sandbox.md)
- 沙箱产品验收记录：[`docs/sandbox-acceptance.md`](docs/sandbox-acceptance.md)
- 会话恢复与并发：[`docs/recovery.md`](docs/recovery.md)
- 可观测性（tracekit）：[`docs/tracing.md`](docs/tracing.md)
- 可观测性（Prometheus 指标与查询）：[`docs/observability.md`](docs/observability.md)
- 端到端集成联调：[`docs/e2e.md`](docs/e2e.md)
- API 契约测试：[`internal/api/contract_test.go`](internal/api/contract_test.go)
- 契约与实现差距：[`docs/api-contract-gaps.md`](docs/api-contract-gaps.md)
- 重构记录（engine 文件拆分）：[`docs/refactor-notes.md`](docs/refactor-notes.md)
- 单测覆盖率报告（tools/store 重构）：[`docs/coverage-p40-par-refactor.md`](docs/coverage-p40-par-refactor.md)
