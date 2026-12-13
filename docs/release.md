# 发布工程（P6/P7）

本文说明 agent-runtime 的版本号、构建元数据、发布产物与验收流程。逐步发版
清单见根目录 [`RELEASE.md`](../RELEASE.md)，v0.8.0 的发布说明见
[`RELEASE_NOTES.md`](../RELEASE_NOTES.md)，升级与回滚步骤见
[`docs/upgrade.md`](./upgrade.md)。平台安装矩阵见
[`docs/PLATFORMS.md`](./PLATFORMS.md)。

## 1. 版本与元数据

| 位置 | 作用 |
|---|---|
| [`VERSION`](../VERSION) | 当前发布版本（语义化版本），本版本为 `0.8.0` |
| [`CHANGELOG.md`](../CHANGELOG.md) | 按 Keep a Changelog 维护的变更记录 |
| [`internal/buildinfo`](../internal/buildinfo/buildinfo.go) | 版本、commit、构建时间变量；由 `-ldflags -X` 注入 |

`go build ./cmd/agent-runtime` 的默认版本是 `0.8.0-dev`，便于本地开发。
发布构建通过 `Makefile` / `scripts/release.sh` 注入真实值：

```bash
make build
./bin/agent-runtime version
# 0.8.0 (abc1234) built 2026-12-12T01:23:45Z
```

`serve` 的 `GET /v1/version` 返回同一组元数据：

```json
{
  "version": "0.8.0",
  "commit": "abc1234",
  "build_date": "2026-12-12T01:23:45Z",
  "schema_version": 3
}
```

## 2. 构建

```bash
make build          # bin/agent-runtime，注入 VERSION/commit/BUILD_DATE
make test           # go test ./... -count=1
make contract       # AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./... -count=1
make check          # gofmt + go vet + test
make cross          # Windows amd64/arm64、Android arm64、Linux arm64 交叉编译
make release-gate   # 发布门禁：质量 + 契约 + 模块 + 验收 + demo + 归档校验
make release-gate-fast  # 快速门禁：跳过 acceptance / demo / release
```

`make release-gate` 的阶段、报告字段与 tracekit 模块校验方式见
[`docs/release-gate.md`](./release-gate.md)。

## 3. 发布产物

```bash
make release
# 或只构建部分目标：
RELEASE_TARGETS="linux/amd64 darwin/arm64" make release
```

默认目标：`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、
`windows/amd64`、`windows/arm64`。产物写入 `dist/`（已 gitignore）：

```text
dist/
  agent-runtime_0.8.0_linux_amd64.tar.gz
  agent-runtime_0.8.0_linux_arm64.tar.gz
  agent-runtime_0.8.0_windows_amd64.tar.gz   # 内含 agent-runtime.exe
  agent-runtime_0.8.0_windows_arm64.tar.gz   # 内含 agent-runtime.exe
  ...
  SHA256SUMS
  release.json
```

平台与归档的对应关系、安装方式和差异见
[`docs/PLATFORMS.md`](./PLATFORMS.md)。Android/Termux 使用 `linux/arm64`
归档；`android/arm64` 只在 CI 中编译（供 NDK/gomobile 评估），不作为独立
发布归档。Windows 归档内的可执行文件名为 `agent-runtime.exe`。

`release.json` 记录版本、commit、构建时间以及每个目标的归档文件名和
SHA-256。归档内包含二进制、`README.md`、`CHANGELOG.md`、`RELEASE_NOTES.md`、
`VERSION`、`config.example.json` 和 `docs/`。

发布前检查可以一次跑完：

```bash
make release-gate
```

它依次执行 `make check` 的等价项、严格契约、模块校验、`make quickstart`、
`make acceptance`、`make release-demo`，再调用 `scripts/release.sh` 构建归档并
校验 `SHA256SUMS` / `release.json`、解包产物、运行 `version` 和 `doctor`。
报告写入 `out/release-gate/release-gate-report.{md,json}`，阶段与判定见
[`docs/release-gate.md`](./release-gate.md)。

也可以按需单独执行：

```bash
make check
make quickstart       # 用临时 data_dir 验证 README 安装路径
make acceptance       # serve → API → SSE（含断线重连）→ audit，生成报告
make release-demo     # v0.8.0 演示，并与 expected-output.txt 对比
```

## 4. 一键验收报告

`make acceptance` 调用 [`examples/acceptance/run.sh`](../examples/acceptance/run.sh)，
使用真实二进制、真实 SQLite、真实 HTTP/SSE 和确定性 mock provider，完成：

1. 构建并启动 mock provider 与 `agent-runtime serve`
2. 创建会话、提交 turn
3. 收到首个 `message.delta` 后主动断开 SSE 连接（故障注入）
4. 用 `Last-Event-ID` 重连，校验事件 id 连续、文本无缺口
5. 校验消息落盘、工作区文件、审计动作与哈希链
6. 输出 JSON + Markdown 验收报告

默认报告路径：

```text
out/acceptance/acceptance-report.json
out/acceptance/acceptance-report.md
```

可用 `ACCEPTANCE_OUT`、`ACCEPTANCE_AGENT_PORT`、`ACCEPTANCE_MOCK_PORT`、
`ACCEPTANCE_DELAY`、`ACCEPTANCE_KEEP=1` 调整。

最近一次产品视角验收记录（环境、逐项证据、未覆盖风险）见
[`docs/product-acceptance.md`](./product-acceptance.md)；性能基线见
[`docs/benchmarks.md`](./benchmarks.md)。

## 4.1 发布演示（v0.8.0）

`make release-demo` 调用
[`examples/release-demo/run.sh`](../examples/release-demo/run.sh)，在临时目录里
完成多客户端 token、热轮换、每客户端请求配额、真实 turn、SSE、SQLite、usage 与
审计链验证，并核对 `schema_version=3`，把 stdout 与
[`expected-output.txt`](../examples/release-demo/expected-output.txt) 逐行对比。
成功时最后一行固定为：

```text
RESULT: PASS (18 checks)
```

报告路径：

```text
out/release-demo/release-demo.json
out/release-demo/release-demo.md
```

## 5. 发布流程

1. 更新 `VERSION` 与 `CHANGELOG.md`，必要时补充 `RELEASE_NOTES.md`
2. `make release-gate`（全绿后保留 `out/release-gate/` 报告）
3. 必要时单独复跑 `make quickstart && make acceptance && make release-demo`
4. `make release`（`release-gate` 已在 `out/release-gate/artifacts/` 构建并校验过
   归档；正式发布仍写入 `dist/`）
5. 归档 `dist/*.tar.gz`、`SHA256SUMS`、`release.json`
6. 在目标机器上解压后运行 `agent-runtime version` 与 `agent-runtime doctor`
7. 在候选 commit 上打注释标签（本版本 v0.8.0）并推送：
   `git tag -a v0.8.0 -m "agent-runtime v0.8.0" && git push origin v0.8.0`
8. 按 [`docs/ga-checklist.md`](./ga-checklist.md) 完成签字，把候选 commit、
   验收报告、`release.json`、`SHA256SUMS` 与标签一起归档

升级与回滚步骤必须随发布说明一起提供，见 [`docs/upgrade.md`](./upgrade.md)。

## 6. GA 检查清单（P7）

正式 GA 发布前必须逐项执行 [`docs/ga-checklist.md`](./ga-checklist.md)；
可自动化的质量、契约、模块、验收和归档主路径由
[`make release-gate`](./release-gate.md) 一次执行并留证：

- 鉴权：多客户端 token、热轮换、失败关闭、审计脱敏
- 配额：全局 + 每客户端请求/会话并发，429 与排队行为
- SSE：`Last-Event-ID` 窗口内/外、未来 id、非法 id、重连无丢失
- 恢复：0.6 → 0.7 数据库升级、崩溃恢复幂等、备份演练
- 产物：`make check`、`make acceptance`、`make release`、解压后 `doctor`

清单中的签字表与候选 commit、验收报告、`release.json`、`SHA256SUMS` 一起归档。
