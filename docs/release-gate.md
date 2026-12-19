# 发布门禁（release gate）

> 一条命令按顺序执行发布前的代码质量、契约、依赖、产品验收、发布演示和归档
> 校验，并把阶段结果写成 Markdown + JSON 报告。
>
> 脚本：[`scripts/release-gate.sh`](../scripts/release-gate.sh)；
> 报告：`out/release-gate/release-gate-report.{md,json}`（`out/` 已忽略）。

## 1. 为什么需要

[`ga-checklist.md`](ga-checklist.md) 把发布前检查拆成代码、鉴权、并发、SSE、
恢复、产物等多组人工项。逐条手敲容易漏项，也不方便把“同一次候选 commit”的
证据放在一起。`release-gate.sh` 覆盖其中可自动化的主路径：

- 代码质量：`gofmt`、`go build`、`go vet`、`go test`；
- 严格契约：`AGENT_RUNTIME_CONTRACT_STRICT=1`；
- 依赖一致性：`go mod download`、模块校验、`go mod tidy` 无 diff；
- 安装路径：`make quickstart`；
- 产品验收：`make acceptance`（HTTP + SSE 断线重连 + 工具 + 审计）；
- 发布演示：`make release-demo`（多客户端、配额、令牌轮换，18 项检查）；
- 发布产物：构建所有归档，校验 `SHA256SUMS` / `release.json`，解包每个归档，
  并对本机 `linux/amd64` 产物执行 `version` 和 `doctor`。

人工签字项（如真实模型、真实网络、目标机器安装、升级回滚演练）仍按
[`ga-checklist.md`](ga-checklist.md) 执行。本脚本不替代签字。

## 2. 运行

```bash
# 完整门禁（默认）
make release-gate

# 快速门禁：跳过 acceptance / demo / release 三个阶段
make release-gate-fast
```

等价的手动命令：

```bash
bash scripts/release-gate.sh
RELEASE_GATE_FAST=1 bash scripts/release-gate.sh
```

完整门禁会启动真实二进制、真实 SQLite、真实 HTTP/SSE 和确定性 mock provider，
不需要 API key 或外网（首次构建需要 Go 模块代理）。默认使用
`18619/18620`（acceptance）和 `18629/18630`（release-demo）端口，避免与
常用开发端口冲突；可用环境变量覆盖。

## 3. 阶段与判定

| 阶段 | 实际命令 | 通过条件 |
|---|---|---|
| fmt | `gofmt -l`（跟踪的 `.go` 文件） | 无输出 |
| build | `go build ./...` | 退出 0 |
| vet | `go vet ./...` | 退出 0 |
| test | `go test ./... -count=1` | 全部通过 |
| contract | `AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract\|Fail' -count=1` | 退出 0 |
| modules | `go mod download all`、模块校验、`go mod tidy` | 模块校验通过且 `go.mod`/`go.sum` 无 diff |
| quickstart | `make quickstart` | 打印 `quickstart: PASS` |
| acceptance | `make acceptance` | 验收报告无 FAIL 项 |
| demo | `make release-demo` | `RESULT: PASS (18 checks)` 且 `expected output: MATCH` |
| release | `scripts/release.sh` + 归档校验 | 校验和、manifest、解包、`version`、`doctor` 全过 |

任一阶段失败后，后续阶段标记为 `skipped`（`earlier stage failed`），报告仍会
生成，便于定位。`RELEASE_GATE_FAST=1` 会主动跳过 acceptance / demo / release，
并在报告中标记原因。

## 4. tracekit 与 `go mod verify`

`go.mod` 当前把 tracekit 固定到 `v0.5.0`，并通过
`replace medivhc/tracekit => github.com/medivhc/tracekit v0.5.0` 解析。由于
`medivhc/tracekit` 的模块路径没有域名，`go mod verify` 会对这个重定向模块报
`missing ziphash`，这是 Go 工具链的路径限制，不代表校验和错误。

`modules` 阶段从 `go.mod` 动态读取 `require` / `replace` 的固定版本（并要求两者
一致），因此升级 tracekit 时不需要改脚本。该阶段分两步：

1. 临时复制 `go.mod`/`go.sum`，移除 tracekit 后执行 `go mod verify`，验证其余
   所有模块；
2. 用 `go mod download -json github.com/medivhc/tracekit@<version>` 取回 `Sum` 和
   `GoModSum`，逐行比对仓库 `go.sum`。

只有“其余模块校验通过 + tracekit 固定版本校验和匹配”才算通过。升级 tracekit
时同时更新 `go.mod` 的 `require`/`replace` 版本、`go.sum`、依赖说明，以及本文
提到的当前版本号；`internal/docs` 的 `TestTracekitVersionConsistent` 会校验
`go.mod` 与用户文档中的固定版本一致。

## 5. 报告字段

`release-gate-report.json`：

| 字段 | 含义 |
|---|---|
| `version` / `commit` / `branch` / `git_dirty` | 本次运行对应的构建身份 |
| `started_at` / `mode` | UTC 开始时间与 `full`/`fast` 模式 |
| `host` | hostname、kernel、arch、Go 版本 |
| `overall` | `pass` / `fail` |
| `stages[]` | 阶段名、结果、耗时（ms）、日志路径或跳过原因 |
| `release` | `release.json` 内容（版本、commit、构建时间、归档与 SHA-256） |
| `reports` | acceptance / release-demo 报告路径 |

Markdown 报告是同一份数据的阅读版，可直接附到发布记录或 issue。

## 6. 环境变量

| 变量 | 默认 | 作用 |
|---|---|---|
| `RELEASE_GATE_OUT` | `out/release-gate` | 报告、日志、归档与解包目录 |
| `RELEASE_GATE_FAST` | `0` | 跳过 acceptance / demo / release |
| `RELEASE_GATE_SKIP_RELEASE` | `0` | 只跳过归档阶段 |
| `RELEASE_GATE_TARGETS` | `scripts/release.sh` 默认值 | 透传发布目标 |
| `RELEASE_GATE_ACCEPTANCE_AGENT_PORT` | `18619` | acceptance runtime 端口 |
| `RELEASE_GATE_ACCEPTANCE_MOCK_PORT` | `18620` | acceptance mock 端口 |
| `RELEASE_GATE_DEMO_AGENT_PORT` | `18629` | release-demo runtime 端口 |
| `RELEASE_GATE_DEMO_MOCK_PORT` | `18630` | release-demo mock 端口 |
| `RELEASE_GATE_KEEP` | `0` | 设为 `1` 保留解包目录，便于人工抽查 |

退出码只在所有启用阶段通过时为 0。

## 7. 本机实跑记录

下表是 `p25-release-gate-iter` 上的一次完整运行：从独立 clone 启动，使用空的
`GOMODCACHE`/`GOCACHE`，且不存在同级 `../tracekit`。候选 commit 为 `9f1dba8`
（本记录提交在其后，仅改文档）。原始报告和归档位于
`out/release-gate/`（已忽略，不提交）。

| 项目 | 值 |
|---|---|
| 分支 / 候选 commit | `p25-release-gate-iter` / `9f1dba8` |
| 版本 | `0.8.0` |
| 开始时间（UTC） | `2026-12-13T00:46:32Z` |
| 主机 | `xc-pc-linux` / `Linux 5.15.0-139-generic` / `x86_64` / `go1.23.1` |
| 结果 | **PASS** |

### 7.1 阶段

| 阶段 | 结果 | 耗时 | 证据 |
|---|---|---|---|
| fmt | pass | 62 ms | 无未格式化文件 |
| build | pass | 12.0 s | `go build ./...` |
| vet | pass | 2.9 s | `go vet ./...` |
| test | pass | 7.5 s | `go test ./... -count=1` |
| contract | pass | 2.4 s | 严格契约套件 |
| modules | pass | 3.2 s | 其余模块 `go mod verify`；tracekit `v0.2.0`（P25 当时版本，当前固定 `v0.5.0`）校验和匹配；tidy 无 diff |
| quickstart | pass | 501 ms | `quickstart: PASS` |
| acceptance | pass | 20.7 s | 12/12 checks，SSE 断线重连 3 条事件 |
| demo | pass | 4.1 s | `RESULT: PASS (18 checks)`，`expected output: MATCH` |
| release | pass | 46.0 s | 6 个归档、`SHA256SUMS`/`release.json`、解包 6/6、`version`/`doctor` |

### 7.2 发布归档

| 目标 | 文件 | SHA-256（前缀） |
|---|---|---|
| linux/amd64 | `agent-runtime_0.8.0_linux_amd64.tar.gz` | `45da2a658a88` |
| linux/arm64 | `agent-runtime_0.8.0_linux_arm64.tar.gz` | `08fbdc6847a3` |
| darwin/amd64 | `agent-runtime_0.8.0_darwin_amd64.tar.gz` | `377a81d05282` |
| darwin/arm64 | `agent-runtime_0.8.0_darwin_arm64.tar.gz` | `310747f1a660` |
| windows/amd64 | `agent-runtime_0.8.0_windows_amd64.tar.gz` | `f6817b3cec63` |
| windows/arm64 | `agent-runtime_0.8.0_windows_arm64.tar.gz` | `b046f03c797d` |

本机 `linux/amd64` 产物：

```text
0.8.0 (9f1dba8) built 2026-12-13T00:46:32Z
doctor: all required checks passed
```

复跑：在干净 clone 中执行 `make release-gate`，新报告会写到
`out/release-gate/release-gate-report.{md,json}`。
