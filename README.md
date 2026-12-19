# agent-runtime

**个人 Agent 执行引擎（Go 单二进制）。**

把"运行一个可靠的 AI agent"所需的一切打包成一个跨平台二进制：工具沙箱、凭据代理、
会话持久化、审计日志。可跑在任意设备上，被 nexus 网络编排（`nexus publish` 直接发布）。

> 第一次使用？按 [安装](#安装) → [首次运行](#首次运行) → [核心场景](#核心场景) 的顺序走一遍；
> 遇到问题直接看 [故障排查](#故障排查)。设计与实现细节在文末。

## 目录

- [安装](#安装)
- [首次运行](#首次运行)
- [核心场景](#核心场景)
- [故障排查](#故障排查)
- [设计与实现](#设计与实现)
- [发布与版本](#发布与版本)
- [工作包](#工作包)
- [文档与契约](#文档与契约)

## 安装

agent-runtime 是单个静态链接的二进制：没有 Python/Node 运行时依赖，SQLite 使用纯 Go
驱动，`CGO_ENABLED=0` 即可构建。要求 Go 1.22+ 才能从源码构建；使用发布归档则不需要
Go 工具链。

### 从源码构建

```bash
# 开发构建（版本信息为开发值）
CGO_ENABLED=0 go build -o agent-runtime ./cmd/agent-runtime
./agent-runtime version

# 发布构建：注入 VERSION / commit / build_date
make build
```

### 使用发布归档

```bash
make release                          # 或 bash scripts/release.sh
cd dist
sha256sum -c SHA256SUMS --ignore-missing
tar -xzf agent-runtime_<version>_linux_amd64.tar.gz
./agent-runtime version
./agent-runtime doctor
```

归档覆盖 Linux（amd64/arm64）、Windows（amd64/arm64，解压为 `agent-runtime.exe`）、
macOS（构建支持）与 Android/Termux（复用 `linux_arm64` 归档）；安装矩阵与
systemd / SCM 服务方式见 [`docs/PLATFORMS.md`](docs/PLATFORMS.md)。

Windows 推荐使用内置 SCM 集成安装服务：

```powershell
.\agent-runtime.exe service install --config C:\agent-runtime\config.json
sc.exe query agent-runtime
```

如果团队统一用 `sc.exe`，可用 [`scripts/install-windows-service.ps1`](scripts/install-windows-service.ps1)，
调用示例见 [`scripts/README.md`](scripts/README.md)。

## 首次运行

### 1. 体检：`doctor`

`doctor` 会加载配置、创建数据目录、执行 SQLite 迁移、生成 `api-token`（`0600`），
并逐项检查 workspace、provider 与沙箱能力：

```bash
./agent-runtime doctor

# 指定配置文件或临时数据目录
./agent-runtime doctor --config ./config.json
AGENT_RUNTIME_DATA_DIR=/tmp/agent-runtime-data ./agent-runtime doctor
```

只要有一项 `[fail]`，先按 [故障排查](#故障排查) 处理，不要继续启动服务。

### 2. 启动服务并自检

```bash
# 不传 --config 时使用内置默认值；provider.base_url 为空时是“仅恢复模式”，
# 不调用模型，只提供 API/审计/恢复，适合先验证安装。
./agent-runtime serve --config ./config.json

# 另开一个终端：token 在首次启动时写入 data_dir
TOKEN=$(cat ~/.agent-runtime/api-token)
BASE=http://127.0.0.1:7419
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/healthz"
curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/version"
curl -sS "$BASE/metrics" | head        # Prometheus 指标，不需要 token
```

服务默认只监听回环地址 `127.0.0.1:7419`；对外监听必须显式加 `--allow-remote`，并自行
准备 token、防火墙与 TLS 终止层。

### 3. 用脚本验证安装路径

`scripts/quickstart.sh` 在临时 data_dir 中重跑“构建 → version → doctor”，不会碰
`~/.agent-runtime`：

```bash
bash scripts/quickstart.sh              # 或 make quickstart
QUICKSTART_KEEP=1 bash scripts/quickstart.sh   # 保留临时目录便于排查
```

成功时最后一行是 `quickstart: PASS`。其余脚本（发布门禁、发布归档、Windows 服务）
的运行示例见 [`scripts/README.md`](scripts/README.md)。

## 核心场景

### 场景 1：接入真实模型，跑一次性任务

```bash
export OPENAI_API_KEY=sk-...
cp config.example.json config.json      # 按需修改 base_url / model / sandbox
./agent-runtime doctor --config config.json
./agent-runtime serve --config config.json

# 不起 HTTP 服务，直接跑一次性任务
./agent-runtime run --workspace ./scratch "在 hello.txt 里写入一句话"
./agent-runtime replay                  # 列出已落盘会话
./agent-runtime replay -session ses_... # 查看转录

# 停服后离线回收：清理过期幂等键，可选清理超过保留期的非活动会话（先 --dry-run）
./agent-runtime gc --session-retention 720h --dry-run --json
```

配置字段、环境变量覆盖与 CLI 用法见 [`docs/config.md`](docs/config.md)；完整样例是
[`config.example.json`](config.example.json)。Provider 超时、重试次数和指数退避
均可通过配置文件、`AGENT_RUNTIME_PROVIDER_*` 或组合标准前缀 `PLTN_*` 环境变量调整
（如 `PLTN_PROVIDER_BASE_URL`、`PLTN_TRACE_DIR`，同时存在时 `PLTN_*` 优先）；
流式中断、取消和工具调用补全的语义见 [`docs/streaming.md`](docs/streaming.md)。

### 场景 2：通过 HTTP API 提交 turn 并订阅 SSE

`agent-runtime serve` 默认监听 `127.0.0.1:7419`。所有 `/v1/*` 端点（包括
`healthz`/`version`）都要求 `Authorization: Bearer <api-token>`；token 首次启动时
写入 `<data_dir>/api-token`（`0600`）。运维指标端点是 `/metrics`，不在 `/v1` 下，
默认不需要 token，便于本机 Prometheus 抓取。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/v1/healthz` | 存活检查，不查询 DB |
| `GET` | `/v1/version` | `version` / `commit` / `build_date` / `schema_version` |
| `GET` | `/metrics` | Prometheus 文本指标（`?format=json` 标准 JSON 汇总）：请求数、延迟直方图、错误码、`requests_total`/`errors_total`/`latency_ms_p99` 与构建信息 |
| `GET` | `/healthz` | I2 公开存活检查：`ok`/`status`/`uptime`/`version` |
| `GET` | `/version` | I2 公开版本发现：`{"version": "..."}` |
| `GET` | `/api/trace/tail?lines=200` | I2 公开 tracekit NDJSON 尾部（`text/plain`，跳过符号链接/损坏行/残缺尾行/超过 1 MiB 的行；未开启追踪时为空） |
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

`/metrics` 与上述 I2 公开端点（`/healthz`、`/version`、`/api/trace/tail`）的成功与
错误响应均带 `Cache-Control: no-store` 和 `X-Content-Type-Options: nosniff`；非 `GET`
方法对 `/healthz`/`/version`/`/api/trace/tail` 返回统一 JSON `405 method_not_allowed`
与 `Allow: GET`（`/metrics` 同样拒绝非 `GET`，但不计入请求指标）。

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

### 场景 3：启用工具沙箱与 `run_command`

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

检查本机能力并跑通允许/拒绝两条路径：

```bash
./agent-runtime doctor
DEMO_SANDBOX=1 bash examples/demo/run.sh
```

### 场景 3.1：接入 MCP stdio 工具

`mcp_servers` 配置会在 `serve` / `run` 启动时拉起外部 stdio MCP 服务器，完成
`initialize` 后把远端工具按 `mcp_<server>_<tool>` 注册进工具注册表；服务器声明
`resources` 能力时注册 `mcp_<server>_list_resources` / `read_resource`，声明
`prompts` 能力时注册 `mcp_<server>_list_prompts` / `get_prompt` 辅助工具：

```json
{
  "mcp_servers": {
    "fs": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp/ws"],
      "timeout": "30s"
    }
  }
}
```

服务器进程不经过 shell、不暴露给模型作为命令入口；连接/列表失败会阻止启动。
客户端监听 `list_changed` 通知并异步原子刷新该服务器的工具/辅助工具目录，刷新
失败时保留上一版并记录 stderr，退出时清理已注册条目；配置的 `workspace_root` 会
作为唯一 `file://` 根通过 `roots/list` 提供给服务器。每个工具的参数按远端
`inputSchema` 做统一校验，资源读取把文本直接回填、二进制 blob 保留 base64 并附
可读标记，prompt 渲染按 `role: content` 格式化并保留 structured 结果；所有结果复用
redaction 与结果截断规则。字段、命名与超时语义见
[`docs/config.md`](docs/config.md) §2.6。

### 场景 4：端到端验收与发布演示

以下脚本都会构建真实二进制、启动本地确定性 mock provider，不需要联网或密钥：

```bash
# serve -> API -> SSE（含断线重连）-> audit，报告写入 out/acceptance/
bash examples/acceptance/run.sh

# v0.8.0 发布能力：多客户端 token、热轮换、每客户端配额、端到端 turn
bash examples/release-demo/run.sh --check

# 10 秒级生命周期：session -> tool call -> cancel -> 崩溃恢复 -> 续跑
bash examples/lifecycle/run.sh

# 最小 demo：SSE 流式 + write_file + 审计
bash examples/demo/run.sh
```

发布前跑一次完整门禁（格式、构建、vet、测试、契约、模块、产品验收、发布演示、
归档校验），报告与逐阶段日志写入 `out/release-gate/`：

```bash
bash scripts/release-gate.sh
RELEASE_GATE_FAST=1 bash scripts/release-gate.sh   # 快速模式：跳过验收/演示/归档
```

验收脚本的端口、环境变量与产物位置见 [`scripts/README.md`](scripts/README.md)，
门禁的阶段定义见 [`docs/release-gate.md`](docs/release-gate.md)，
各示例细节见 [`examples/acceptance/README.md`](examples/acceptance/README.md)、
[`examples/release-demo/README.md`](examples/release-demo/README.md)、
[`examples/lifecycle/README.md`](examples/lifecycle/README.md) 与
[`examples/demo/README.md`](examples/demo/README.md)。

### 场景 5：发布归档与脚本门禁

构建跨平台归档（含 `SHA256SUMS` / `release.json`）、校验并试用：

```bash
bash scripts/release.sh                 # 或 make release
cd dist && sha256sum -c SHA256SUMS
```

每个 `scripts/` 脚本都有独立的可复制运行示例与预期输出：
[`scripts/README.md`](scripts/README.md)。

### 场景 6：追踪（tracekit）与审计关联

进程内置 tracekit：事件先写入内存 ring，再由后台协程落成 NDJSON，请求路径不阻塞在
I/O 上。默认开启，写到 `./out/tracekit-<start>-<seq>.ndjson`：

```bash
# 自定义目录 / 级别，或完全关闭（PLTN_* 组合前缀优先，历史 AGENT_TRACE* 仍可用）
AGENT_TRACE_DIR=/var/log/agent-runtime AGENT_TRACE_LEVEL=debug ./agent-runtime serve
PLTN_TRACE_DIR=/var/log/agent-runtime PLTN_TRACE_LEVEL=debug ./agent-runtime serve
AGENT_TRACE=off ./agent-runtime serve

# I2 标准接口：公开 healthz / version / metrics / trace 尾部
curl -sS http://127.0.0.1:7419/healthz
curl -sS http://127.0.0.1:7419/version
curl -sS 'http://127.0.0.1:7419/metrics?format=json'
curl -sS 'http://127.0.0.1:7419/api/trace/tail?lines=200' | tail -5

# 每个 /v1/* 响应都带 trace id（关闭追踪时省略）
TOKEN=$(cat ~/.agent-runtime/api-token)
curl -sS -D - -o /dev/null -H "Authorization: Bearer $TOKEN" \
  http://127.0.0.1:7419/v1/healthz | grep -i x-trace-id

# 用同一个 id 查 NDJSON；审计记录 detail.trace_id 与响应头一致
grep -h '0x<trace-id>' /var/log/agent-runtime/tracekit-*.ndjson
```

当前埋点覆盖的类别（端到端集成测试断言至少 3 类完整覆盖，实际覆盖 4 类）：

| 类别 | 关键事件 |
|---|---|
| HTTP API | `api.request`、`api.panic`、`api.sse.subscribe`/`disconnect`/`drop` |
| 会话 / turn | `session.create`、`session.status`、`session.cancel`、`turn.enqueue`、`turn.finish` |
| 引擎调度 / 恢复 | `engine.start`、`engine.worker.*`、`engine.turn.start`、`engine.cancel`、`engine.recover` |
| 工具 | `tool.call`、`tool.result`、`tool.error`/`denied`/`cancelled`、`tool.limit` |
| Provider / 存储 / 进程 | `provider.*`、`store.*`、`process.start`/`process.stop`（分别由各自包测试覆盖） |

进程优雅关闭（正常返回、命令失败、`serve` 收到 `SIGTERM`/`SIGINT`）都会在
`tracing.Close()` 前落一条 `process.stop`，带 `command`/`version`/`commit`/`dur`。
`Init` 建立的进程根 span（`agent-runtime`）把 `process.*` 与 API/session/engine/
tool/provider 业务事件串到同一个 trace id，`X-Trace-Id` 与审计 `detail.trace_id`
可直接关联整个进程的事件。
完整字段目录、级别约定与配置见 [`docs/tracing.md`](docs/tracing.md)，接入包说明见
[`docs/TRACEKIT.md`](docs/TRACEKIT.md)；Prometheus 指标见
[`docs/observability.md`](docs/observability.md)。

## 故障排查

先收集三项基线，再按症状定位：

```bash
./agent-runtime version
./agent-runtime doctor --config ./config.json
TOKEN=$(cat <data_dir>/api-token)   # 只确认能读取，不要把明文贴到日志
```

| 症状 | 先查 | 处理 | 详见 |
|---|---|---|---|
| `serve` 立即退出，stderr 有 `config:`；或 `doctor` 的 `[fail] config` | 配置文件 JSON、未知字段、明文 API key | 对照字段说明修正后重跑 `doctor`；确认没有残留 `AGENT_RUNTIME_*` 覆盖 | [`docs/config.md`](docs/config.md) §2 |
| 任意 `/v1/*` 返回 `401 unauthorized` | `Authorization: Bearer <token>` 与当前 `data_dir` | 从正确的 `data_dir` 取 token；`token rotate` 后调用方需换新 token | [`docs/troubleshooting.md`](docs/troubleshooting.md) §2 |
| `404 session_not_found` / `405 method_not_allowed` | 会话 id 前缀 `ses_`、路径是否带 `/v1`、响应 `Allow` 头 | 用 `GET /v1/sessions?limit=50` 找 id；按 `Allow` 改方法 | [`docs/troubleshooting.md`](docs/troubleshooting.md) §3 |
| `serve` 报端口占用或拒绝监听 | `listen`、`--allow-remote` | 换端口；对外监听需显式 `--allow-remote` 并配好 token/TLS | [`docs/faq.md`](docs/faq.md) Q3 |
| 模型请求超时 / 频繁重试 | `provider.timeout`、`max_retries`、`retry_backoff` | 按 `AGENT_RUNTIME_PROVIDER_*` 调整；流式中断语义见流式文档 | [`docs/streaming.md`](docs/streaming.md) |
| 工具调用被拒绝（`denied`） | `sandbox.command_allowlist`、路径是否在 workspace 内 | 补 allowlist；不要用符号链接逃逸工作区 | [`docs/sandbox.md`](docs/sandbox.md) |
| 响应缺少 `X-Trace-Id`，或 `AGENT_TRACE_DIR` 下没有 NDJSON | `AGENT_TRACE` 是否为 `off`/`false`/`0`/`no`；目录写权限 | 去掉关闭开关；给 trace 目录可写权限后重启 | [`docs/tracing.md`](docs/tracing.md) |
| 验收 / 发布门禁失败 | `out/acceptance/`、`out/release-gate/logs/<stage>.log` | 从失败阶段的日志与 JSON 报告定位 | [`docs/release-gate.md`](docs/release-gate.md) §4 |

数据与产物位置：SQLite 与 token 在 `<data_dir>`（默认 `~/.agent-runtime`）；tracekit
NDJSON 在 `AGENT_TRACE_DIR`（默认 `./out`）；验收报告在
`out/acceptance/`；门禁报告在 `out/release-gate/`；发布归档在 `dist/`（均被 gitignore）。
完整症状清单见 [`docs/troubleshooting.md`](docs/troubleshooting.md)，高频问题见
[`docs/faq.md`](docs/faq.md)。

## 设计与实现

### 设计目标

1. **单二进制**：无 Python/Node 依赖，scp 过去就能跑
2. **工具沙箱**：工具调用跑在受控环境（工作区白名单、命令过滤、资源限额）
3. **凭据代理**：由本地 nexus vault 按授权发放短期 lease，agent 不直接持有明文密钥；
   工具通过受 scope 限制的 `Grants` 代注入请求头，provider key 可从环境变量或 vault 读取
   （见 docs/DESIGN.md §4.6、§7）。
4. **会话持久化**：会话/工具调用历史落盘，可续跑、可回放（借鉴 platoon 的录制回放思想）
5. **审计**：每次工具调用、凭据取用都有结构化日志
6. **编排**：暴露 HTTP API，接受上层（nexus/人）派发的任务

### 技术选型（W-01 复核）

- Go 1.22+，依赖最小化
- 模型调用层抽象 LLMProvider 接口（OpenAI 兼容协议起步）
- 本地存储 SQLite（modernc.org/sqlite 纯 Go 驱动，免 cgo）

总体设计见 [`docs/DESIGN.md`](docs/DESIGN.md)。

## 发布与版本

版本号记录在 [`VERSION`](VERSION)，变更见 [`CHANGELOG.md`](CHANGELOG.md)。发布构建与
跨平台归档（含 `SHA256SUMS` / `release.json`）使用 `make release`。发布前可用
`make release-gate` 一次执行质量、契约、模块、产品验收、发布演示和归档校验，
报告写入 `out/release-gate/`；快速模式为 `make release-gate-fast`。v0.8.0 发布说明见
[`RELEASE_NOTES.md`](RELEASE_NOTES.md)，平台支持矩阵见
[`docs/PLATFORMS.md`](docs/PLATFORMS.md)，发布流程与验收清单见
[`docs/release.md`](docs/release.md)，GA 准入门槛见
[`docs/ga-checklist.md`](docs/ga-checklist.md)，升级/回滚见
[`docs/upgrade.md`](docs/upgrade.md)。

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
- 常用脚本运行示例：[`scripts/README.md`](scripts/README.md)
- 进程生命周期验收：[`scripts/process-stop-smoke.sh`](scripts/process-stop-smoke.sh)
- 常见问题（FAQ，12 条）：[`docs/faq.md`](docs/faq.md)
- 故障排查手册（症状/诊断/处理）：[`docs/troubleshooting.md`](docs/troubleshooting.md)
- 产品视角验收报告：[`docs/product-acceptance.md`](docs/product-acceptance.md)
- 性能基准（首 token / 并发）：[`docs/benchmarks.md`](docs/benchmarks.md)
- 长稳压测（soak，`make soak` / 回归集成模式）：[`bench/soak/README.md`](bench/soak/README.md)
- HTTP API：[`docs/API.md`](docs/API.md)
- API 请求/响应契约（P26/P27/P28）：[`docs/api-contract.md`](docs/api-contract.md)
- HTTP 错误码与边界快照：[`internal/api/testdata/error-contract.golden.json`](internal/api/testdata/error-contract.golden.json)
- HTTP 相邻边界快照（P43）：[`internal/api/testdata/error-boundaries.golden.json`](internal/api/testdata/error-boundaries.golden.json)
- CLI 退出码与 stderr 快照：[`cmd/agent-runtime/testdata/cli-exit-contract.golden.json`](cmd/agent-runtime/testdata/cli-exit-contract.golden.json)
- CLI 退出码边界快照（P43）：[`cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json`](cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json)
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

## MCP sampling（P59 补充）

当 `serve`/`run` 配置了模型 provider 时，stdio MCP 客户端会声明 `sampling`
能力，并把服务器发起的 `sampling/createMessage` 请求交给当前 provider 生成
回复（文本内容、temperature、maxTokens、stopSequences 与 systemPrompt 会透传，
`finish_reason=length` 映射为 `stopReason=maxTokens`）。未配置 provider 时不声明
该能力，服务器请求返回 `-32601`；非文本内容或非法参数返回 `-32602`，provider
失败返回 `-32000`。详见 [`docs/config.md`](docs/config.md) §6。
