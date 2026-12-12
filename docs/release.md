# 发布工程（P6）

本文说明 agent-runtime 的版本号、构建元数据、发布产物与验收流程。

## 1. 版本与元数据

| 位置 | 作用 |
|---|---|
| [`VERSION`](../VERSION) | 当前发布版本（语义化版本），例如 `0.7.0` |
| [`CHANGELOG.md`](../CHANGELOG.md) | 按 Keep a Changelog 维护的变更记录 |
| [`internal/buildinfo`](../internal/buildinfo/buildinfo.go) | 版本、commit、构建时间变量；由 `-ldflags -X` 注入 |

`go build ./cmd/agent-runtime` 的默认版本是 `0.7.0-dev`，便于本地开发。
发布构建通过 `Makefile` / `scripts/release.sh` 注入真实值：

```bash
make build
./bin/agent-runtime version
# 0.7.0 (abc1234) built 2026-12-12T01:23:45Z
```

`serve` 的 `GET /v1/version` 返回同一组元数据：

```json
{
  "version": "0.7.0",
  "commit": "abc1234",
  "build_date": "2026-12-12T01:23:45Z",
  "schema_version": 2
}
```

## 2. 构建

```bash
make build          # bin/agent-runtime，注入 VERSION/commit/BUILD_DATE
make test           # go test ./... -count=1
make contract       # AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./... -count=1
make check          # gofmt + go vet + test
```

## 3. 发布产物

```bash
make release
# 或只构建部分目标：
RELEASE_TARGETS="linux/amd64 darwin/arm64" make release
```

默认目标：`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、
`windows/amd64`。产物写入 `dist/`（已 gitignore）：

```text
dist/
  agent-runtime_0.7.0_linux_amd64.tar.gz
  agent-runtime_0.7.0_linux_arm64.tar.gz
  ...
  SHA256SUMS
  release.json
```

`release.json` 记录版本、commit、构建时间以及每个目标的归档文件名和
SHA-256。归档内包含二进制、`README.md`、`CHANGELOG.md`、`VERSION`、
`config.example.json` 和 `docs/`。

发布前检查：

```bash
make check
make quickstart       # 用临时 data_dir 验证 README 安装路径
make acceptance       # serve → API → SSE（含断线重连）→ audit，生成报告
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

## 5. 发布流程

1. 更新 `VERSION` 与 `CHANGELOG.md`
2. `make check`
3. `make quickstart && make acceptance`
4. `make release`
5. 归档 `dist/*.tar.gz`、`SHA256SUMS`、`release.json`
6. 在目标机器上解压后运行 `agent-runtime version` 与 `agent-runtime doctor`

## 6. GA 检查清单（P7）

正式 GA 发布前必须逐项执行 [`docs/ga-checklist.md`](./ga-checklist.md)：

- 鉴权：多客户端 token、热轮换、失败关闭、审计脱敏
- 配额：全局 + 每客户端请求/会话并发，429 与排队行为
- SSE：`Last-Event-ID` 窗口内/外、未来 id、非法 id、重连无丢失
- 恢复：0.6 → 0.7 数据库升级、崩溃恢复幂等、备份演练
- 产物：`make check`、`make acceptance`、`make release`、解压后 `doctor`

清单中的签字表与候选 commit、验收报告、`release.json`、`SHA256SUMS` 一起归档。
