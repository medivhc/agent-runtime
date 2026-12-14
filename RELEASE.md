# 发布手册（Release Runbook）

> 面向发版执行者的逐步清单。工程细节见 [`docs/release.md`](docs/release.md)，
> 一键门禁见 [`docs/release-gate.md`](docs/release-gate.md)，逐版本说明见
> [`RELEASE_NOTES.md`](RELEASE_NOTES.md)，升级与回滚见
> [`docs/upgrade.md`](docs/upgrade.md)，常见问题见 [`docs/faq.md`](docs/faq.md)，
> 故障处理见 [`docs/troubleshooting.md`](docs/troubleshooting.md)。
>
> 当前发布版本：`0.8.0`（以 [`VERSION`](VERSION) 为准）。`go build` 的默认
> 版本是 `0.8.0-dev`；发布构建由 `-ldflags` 注入真实版本、commit 与构建时间。
>
> 本文件由 `internal/docs` 的 `TestReleaseRunbookConsistent` 校验：版本号必须
> 与 `VERSION` 一致，出现的每个 `make` 目标必须存在于 [`Makefile`](Makefile)，
> 链接必须可达。改动发布流程时请同步更新本文件，否则 CI 会失败。

---

## 1. 发布前校验（pre-flight）

在 `main` 的最新提交上、工作区干净时执行：

| 检查 | 命令 | 通过条件 |
|---|---|---|
| 分支与工作区 | `git status --porcelain` | 无输出，且已基于最新 `origin/main` |
| 版本一致性 | `cat VERSION` 并对照本文件与 `RELEASE_NOTES.md` | 三处版本相同 |
| 变更记录 | 检查 `CHANGELOG.md` 的 `Unreleased` | 已整理为目标版本条目 |
| 代码质量 | `make check` | `gofmt` 无输出，`go vet`/`go test` 退出 0 |
| 严格契约 | `make contract` | 退出 0 |
| 快速门禁 | `make release-gate-fast` | 报告无 FAIL |

快速门禁覆盖 fmt/build/vet/test/contract/modules/quickstart，适合提 tag 前反复运行。
完整门禁（见第 3 节）会额外构建并解包全部归档，耗时更长，在候选 commit 冻结后运行一次。

## 2. 版本号与变更记录

1. 按语义化版本确定新版本号，写入 [`VERSION`](VERSION)。
2. 在 [`CHANGELOG.md`](CHANGELOG.md) 中把 `Unreleased` 下的条目整理到
   `## [x.y.z] - YYYY-MM-DD`，并保留空的 `Unreleased` 段。
3. 更新 [`RELEASE_NOTES.md`](RELEASE_NOTES.md)：标题、发布日期、tag、schema
   version、亮点、兼容性与破坏性变更。SQLite schema 有新增迁移时必须写明。
4. 如涉及配置、平台或升级路径，同步更新 [`docs/config.md`](docs/config.md)、
   [`docs/PLATFORMS.md`](docs/PLATFORMS.md) 与 [`docs/upgrade.md`](docs/upgrade.md)。

版本号只来自 `VERSION`；`Makefile` 与 `scripts/release.sh` 都读取它，不要手工
在多处硬编码版本。

## 3. 完整发布门禁

```bash
make release-gate
```

门禁按顺序执行 fmt、build、vet、test、contract、modules、quickstart、
acceptance、release-demo 和归档校验，并把结果写入
`out/release-gate/release-gate-report.md` 与 `.json`。任一阶段失败都会停止，
先修复再重跑；不要跳过失败阶段直接发版。

只改文档或准备提 tag 时可用：

```bash
make release-gate-fast
```

人工签字项（真实模型、真实网络、目标机器安装、升级回滚演练）仍按
[`docs/ga-checklist.md`](docs/ga-checklist.md) 执行，脚本不替代签字。

## 4. 构建与检查产物

```bash
make release
```

默认目标为 `linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、
`windows/amd64`、`windows/arm64`，产物写入 `dist/`（已 gitignore）：

```text
dist/
  agent-runtime_0.8.0_linux_amd64.tar.gz
  ...
  SHA256SUMS
  release.json
```

检查项：

- `dist/SHA256SUMS` 覆盖每个归档，`release.json` 的版本/commit/构建时间与
  `VERSION`、`git rev-parse --short HEAD` 一致。
- 解包至少一个归档，运行 `./bin/agent-runtime version`，确认版本不是 `-dev`。
- 运行 `./bin/agent-runtime doctor`，确认 config、data_dir、SQLite schema、
  沙箱能力四项均为 `[ok]` 或预期的 `[warn]`。
- Windows 归档中的可执行文件名必须是 `agent-runtime.exe`。

## 5. 发布

```bash
git tag -a v0.8.0 -m "agent-runtime v0.8.0"
git push origin v0.8.0
```

在代码托管平台创建 release，附上 `RELEASE_NOTES.md` 内容并上传 `dist/` 下的
归档、`SHA256SUMS` 与 `release.json`。发布说明中的 tag、日期必须与
`RELEASE_NOTES.md` 一致。

## 6. 发布后验证

1. 从发布页重新下载一个归档，按 [`docs/quickstart.md`](docs/quickstart.md)
   在干净目录启动 `serve`。
2. `GET /v1/healthz` 返回 `ok`；`GET /v1/version` 的 `version`、`commit`、
   `build_date`、`schema_version` 与发布元数据一致。
3. 跑一遍 [`docs/upgrade.md`](docs/upgrade.md) 的升级冒烟：用上一版本的数据
   目录启动新版本，确认迁移成功、会话可查询、未完成 turn 可恢复。
4. 记录验证结果到发布 issue / [`docs/ga-checklist.md`](docs/ga-checklist.md)。

## 6a. tracekit 依赖与升级回滚

agent-runtime 依赖 `medivhc/tracekit v0.5.0`（`go.mod` 中 `require` 与
`replace` 都固定到该版本，`go.sum` 记录其哈希）。发布时请确认：

1. `go.mod` 的两处版本号一致：

   ```bash
   grep 'medivhc/tracekit' go.mod
   # require medivhc/tracekit v0.5.0
   # replace medivhc/tracekit => github.com/medivhc/tracekit v0.5.0
   ```

2. 独立 clone 可直接构建，不需要 sibling `../tracekit` checkout：

   ```bash
   git clone <repo> /tmp/agent-runtime-verify && cd /tmp/agent-runtime-verify
   go build ./... && go test ./internal/tracing -count=1
   ```

3. 从 v0.2.0 升级到 v0.5.0 是**依赖升级，无数据库/配置变更**，不需要额外迁移；
   回滚到上一版本二进制时，同时恢复 `go.mod`/`go.sum` 对应版本并重新构建，
   或直接部署上一版本归档。

4. 升级失败时的回滚步骤：

   - 停止当前进程；
   - 恢复发布前备份的数据目录与配置（见第 7 节）；
   - 部署上一版本归档并重新启动；
   - 验证 `agent-runtime version`、`GET /v1/version` 与 `agent-runtime doctor`。

tracekit 的事件 schema 仍为 v1，升级不影响已落盘的 NDJSON 分段；旧分段可继续被
`tracekit query` / `bridge` 读取。

## 7. 回滚

- 二进制回滚：重新部署上一版本归档即可；旧版本遇到更高 schema 会拒绝启动，
  因此回滚前需从备份恢复数据库（见 [`docs/upgrade.md`](docs/upgrade.md)）。
- 数据备份：发布前复制 `data_dir/agent.db`（连同 `-wal`/`-shm`）或在停机后
  做一次 SQLite 备份。
- tag 回滚：不要删除已发布的 tag；若必须撤回，发布一个新的补丁版本并在
  `RELEASE_NOTES.md` 中说明。

## 8. 自动化校验

以下检查把本文档与代码绑在一起，避免发版时才发现文档过期：

| 守卫 | 断言 |
|---|---|
| `TestReleaseRunbookConsistent` | 版本与 `VERSION` 一致、`make` 目标存在、FAQ ≥ 8 条、故障手册 ≥ 5 节 |
| `TestMarkdownLinksResolve` | `RELEASE.md`、`RELEASE_NOTES.md`、`README.md` 与 `docs/` 下所有相对链接可达 |
| `TestNoTOMLConfigReferences` | 文档只描述 JSON 配置，不出现 TOML |
| `TestAPIDocCoversRoutes` | `docs/API.md` 覆盖全部 13 条路由 |
| `TestDocumentedErrorCodesMatchCode` | `docs/API.md` 覆盖所有错误码 |

## 9. 遇到问题

- 先查 [`docs/troubleshooting.md`](docs/troubleshooting.md) 的症状-诊断-处理表。
- 常见使用问题见 [`docs/faq.md`](docs/faq.md)。
- 门禁阶段失败时，报告在 `out/release-gate/release-gate-report.md`，按阶段名定位。
