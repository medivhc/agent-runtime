# scripts

仓库里的运维/验收脚本。每个脚本都可以单独运行，不在运行时依赖别的脚本；
全部示例都以仓库根目录为当前目录。

| 脚本 | 用途 | 耗时 / 依赖 |
|---|---|---|
| [`process-stop-smoke.sh`](#process-stop-smokesh) | 端到端验收：CLI 与 `serve` SIGTERM 路径都落 `process.start`/`process.stop` | 秒级；需要 Go + `curl` |
| [`soak-smoke.sh`](#soak-smokesh) | 有界长稳：并发会话/工具/审计 + RSS/SQLite WAL 采样 + 优雅退出 | 秒级（默认 60 turns）；需要 Go |
| [`quickstart.sh`](#quickstartsh) | 验证 README 安装路径：构建 → `version` → `doctor` | 秒级；需要 Go 1.22+ |
| [`release-gate.sh`](#release-gatesh) | 一键发布门禁：格式/构建/vet/测试/契约/模块/验收/演示/归档 | 数分钟；需要 Go + `bash` + `tar` + `sha256sum` |
| [`release.sh`](#releasesh) | 构建跨平台发布归档 + `SHA256SUMS` + `release.json` | 分钟级；需要 Go + `tar` |
| [`install-windows-service.ps1`](#install-windows-serviceps1) | 用 `sc.exe` 把 agent-runtime 注册为 Windows 服务 | 秒级；需要 Windows + 管理员 PowerShell |

Makefile 里对应的快捷入口：

```bash
make quickstart        # bash scripts/quickstart.sh
make acceptance        # bash examples/acceptance/run.sh
make soak              # bash scripts/soak-smoke.sh
make release           # bash scripts/release.sh
make release-gate      # bash scripts/release-gate.sh
make release-gate-fast # RELEASE_GATE_FAST=1 bash scripts/release-gate.sh
```

## quickstart.sh

在 `mktemp -d` 创建的临时目录里构建二进制，用临时的 data_dir / workspace 跑
`version` 与 `doctor`，然后断言 `agent.db` 已创建、`api-token` 非空且权限为 `600`。
不会读写 `~/.agent-runtime`。

```bash
# 默认：成功后清理临时目录
bash scripts/quickstart.sh

# 保留临时目录，便于排查失败
QUICKSTART_KEEP=1 bash scripts/quickstart.sh
```

预期输出（末尾）：

```text
database:  /tmp/agent-runtime-quickstart.XXXXXX/data/agent.db
api token: /tmp/agent-runtime-quickstart.XXXXXX/data/api-token (mode 600)

quickstart: PASS
```

退出码 `0` 且打印 `quickstart: PASS` 才算通过；任一断言失败会打印 `FAIL: ...` 并以非零退出。
环境变量：`QUICKSTART_KEEP=1` 保留工作目录；`go` 需在 `PATH` 中（脚本不会自动找
`/usr/local/go/bin`）。

## release-gate.sh

顺序执行 11 个阶段，任一阶段失败后其余阶段标记 `skipped`，最后写报告：

```bash
# 完整门禁（默认）：fmt build vet test contract modules quickstart
#                       acceptance demo release report
bash scripts/release-gate.sh

# 快速门禁：跳过 acceptance / demo / release，适合提交前自检
RELEASE_GATE_FAST=1 bash scripts/release-gate.sh

# 只跳过归档阶段（例如不需要交叉构建）
RELEASE_GATE_SKIP_RELEASE=1 bash scripts/release-gate.sh
```

产物（均被 gitignore）：

```text
out/release-gate/release-gate-report.md     # 人能读的阶段汇总
out/release-gate/release-gate-report.json   # 机器读的阶段结果
out/release-gate/logs/<stage>.log           # 每个阶段的完整输出
```

预期：所有阶段 `pass` 时脚本退出 `0` 并在报告表末尾给出总耗时；失败时退出非零，
先看 `out/release-gate/logs/<stage>.log`。常用环境变量：

| 变量 | 默认 | 作用 |
|---|---|---|
| `RELEASE_GATE_FAST=1` | `0` | 跳过 acceptance / demo / release |
| `RELEASE_GATE_SKIP_RELEASE=1` | `0` | 只跳过 release 归档阶段 |
| `RELEASE_GATE_OUT` | `out/release-gate` | 报告与日志根目录 |
| `RELEASE_GATE_TARGETS` | `release.sh` 默认值 | 透传发布目标 |
| `RELEASE_GATE_ACCEPTANCE_AGENT_PORT` | `18619` | 验收 runtime 端口 |
| `RELEASE_GATE_ACCEPTANCE_MOCK_PORT` | `18620` | 验收 mock 端口 |
| `RELEASE_GATE_DEMO_AGENT_PORT` | `18629` | 发布演示 runtime 端口 |
| `RELEASE_GATE_DEMO_MOCK_PORT` | `18630` | 发布演示 mock 端口 |
| `RELEASE_GATE_KEEP` | `0` | 设为 `1` 保留解包后的产物 |

阶段定义与判定条件见 [`docs/release-gate.md`](../docs/release-gate.md) §3。

## release.sh

用 `-ldflags` 注入 `VERSION` / commit / build_date，交叉编译所有目标，打包成
`dist/agent-runtime_<version>_<os>_<arch>.tar.gz`，并生成 `dist/SHA256SUMS` 与
`dist/release.json` 清单。

```bash
# 默认目标：linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
bash scripts/release.sh

# 只构建部分目标，或改输出目录 / 版本
RELEASE_TARGETS="linux/amd64 darwin/arm64" bash scripts/release.sh
RELEASE_DIR=/tmp/agent-runtime-dist bash scripts/release.sh
RELEASE_VERSION=0.0.0-test bash scripts/release.sh
```

预期输出（末尾）：

```text
release artifacts:
total ... dist

SHA256SUMS:
<hash>  agent-runtime_<version>_linux_amd64.tar.gz
...
manifest: .../dist/release.json
```

校验并试用归档：

```bash
cd dist
sha256sum -c SHA256SUMS
tar -xzf agent-runtime_<version>_linux_amd64.tar.gz
./agent-runtime version      # 打印注入的 VERSION / commit / build_date
./agent-runtime doctor       # 在临时 data_dir 中验证安装
```

环境变量：`RELEASE_DIR`、`RELEASE_VERSION`、`RELEASE_COMMIT`、`RELEASE_BUILD_DATE`、
`RELEASE_TARGETS`。版本号只来自 [`VERSION`](../VERSION)，流程见
[`RELEASE.md`](../RELEASE.md)。

## install-windows-service.ps1

内置的 `agent-runtime service install` 直接调用 SCM，是推荐路径；本脚本给统一使用
`sc.exe` 的运维环境使用，参数校验、`binPath` 拼装与启动方式与内置命令一致。

```powershell
# 以管理员身份打开 PowerShell，在仓库根目录或任意位置执行
.\scripts\install-windows-service.ps1 -Config C:\agent-runtime\config.json

# 自定义服务名和二进制路径
.\scripts\install-windows-service.ps1 -Name agent-runtime `
  -Config C:\agent-runtime\config.json -ExePath C:\agent-runtime\agent-runtime.exe
```

参数：`-Config`（必填，配置文件绝对/相对路径）、`-Name`（默认 `agent-runtime`）、
`-ExePath`（默认仓库根目录下的 `agent-runtime.exe`）。

预期：`sc.exe query` 显示服务 `RUNNING`。

```powershell
sc.exe query agent-runtime
# STATE : 4 RUNNING
```

同名服务已存在时脚本会报错，先执行 `sc.exe delete agent-runtime`。卸载/更新与
systemd 服务方式见 [`docs/PLATFORMS.md`](../docs/PLATFORMS.md)。


## process-stop-smoke.sh

构建二进制后验证 P44 的进程生命周期事件：成功与失败的 CLI 子命令、以及
`serve` 收到 `SIGTERM` 时，NDJSON 中都能找到 `process.start` 与 `process.stop`
（字段 `command`/`version`/`commit`/`dur`），且 stop 在 start 之后。

```bash
bash scripts/process-stop-smoke.sh

# 保留临时目录
PROCESS_STOP_KEEP=1 bash scripts/process-stop-smoke.sh
```

退出码 `0` 且打印 `process-stop smoke: PASS` 才算通过。脚本在临时目录构建，
不读写 `~/.agent-runtime`；`PROCESS_STOP_PORT` 默认 `7499`，`PROCESS_STOP_KEEP=1`
保留临时目录便于排查。

## soak-smoke.sh

有界长稳冒烟：在临时目录构建二进制，用确定性本地 OpenAI SSE mock 启动真实
`agent-runtime serve`，通过公开 HTTP API 并发跑会话与 turn（默认带 `write_file`
工具），周期采样进程 RSS（`/proc/<pid>/statm`，Linux）、SQLite DB/WAL/SHM 大小与
`/v1/healthz`，结束后校验工具产物、I2 公开标准接口（`/healthz`、`/version`、
`/metrics?format=json`、`/api/trace/tail` 的成功字段、加固响应头、NDJSON 与
405 契约，对应 `standard_endpoints` 检查）、`GET /v1/audit/verify`、SIGTERM
优雅退出，并写出 JSON + Markdown 报告；JSON 在 `/proc/loadavg` 可读时记录
`load_avg_start`/`load_avg_end`。

```bash
# 默认：60 turns、2 workers，报告写到 out/soak/soak-report.{json,md}
make soak

# 保留临时目录并自定义报告位置
SOAK_KEEP=1 SOAK_OUT=/tmp/soak-run bash scripts/soak-smoke.sh

# 时长模式（24h 长稳的推荐入口）
SOAK_TURNS=0 SOAK_DURATION=24h SOAK_WORKERS=4 SOAK_SAMPLE_INTERVAL=1m \
SOAK_OUT=out/soak-24h bash scripts/soak-smoke.sh
```

常用环境变量：`SOAK_OUT`（默认 `out/soak`）、`SOAK_TURNS`（默认 `60`，`0` 表示用
`SOAK_DURATION`）、`SOAK_DURATION`（默认 `15s`）、`SOAK_WORKERS`（默认 `2`）、
`SOAK_TURNS_PER_SESSION`（默认 `5`）、`SOAK_DELAY`（默认 `5ms`）、
`SOAK_SAMPLE_INTERVAL`（默认 `500ms`）、`SOAK_WARMUP`（默认 `1s`）、
`SOAK_TOOLS`（默认 `1`）、`SOAK_TURN_TIMEOUT`（默认 `30s`）、
`SOAK_MAX_RSS_MB`（512）、`SOAK_MAX_RSS_GROWTH_MB`（128）、
`SOAK_MAX_WAL_MB`（64）、`SOAK_SHUTDOWN_TIMEOUT`（10s）、
`SOAK_KEEP`（默认 `0`）。完整参数与报告字段见
[`bench/soak/README.md`](../bench/soak/README.md)。另一个回归集成补充入口为
`bench/soak/run.sh`（`bench/regression -mode soak`，逐样本 RSS/fd/DB/WAL/SHM
序列与可选增长阈值），两者的分工与参数也见该 README。

退出码 `0` 且打印 `soak smoke: PASS` 才算通过；失败时看终端 `soak: FAIL ...` 与
报告的 `checks`/`failures`。报告默认写到 `out/soak/`（已忽略），不读写
`~/.agent-runtime`。
