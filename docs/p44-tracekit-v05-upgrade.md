# P44 · tracekit v0.5.0 升级评估

> 基线：`origin/main` @ `2fa59ce`（独立 worktree 验证）
> 评估时依赖：`medivhc/tracekit v0.2.0`
> 评估目标：`github.com/medivhc/tracekit v0.5.0`（tag 已存在）
> 当前状态：P45 已升级到 `v0.5.0`（仅 `require`/`replace`/`go.sum` 与文档）

## 1. 结论

**可以直接升级，改动面只有依赖声明。** 在独立 worktree 中把 `go.mod` 的
`require` 和 `replace` 同时指向 `v0.5.0`、刷新 `go.sum` 后，`go build ./...`
与 `go test ./... -count=1` 全绿，无需修改 agent-runtime 源码。

```diff
-	medivhc/tracekit v0.2.0
+	medivhc/tracekit v0.5.0

-replace medivhc/tracekit => github.com/medivhc/tracekit v0.2.0
+replace medivhc/tracekit => github.com/medivhc/tracekit v0.5.0
```

```text
-github.com/medivhc/tracekit v0.2.0 h1:FoQDdWQSE0OgvjIODqG7N7oC+ClXriEJtgamWjmDS2g=
-github.com/medivhc/tracekit v0.2.0/go.mod h1:kkNoCyC6s+8jd0xOfHbzmPC9YwE8psdJWcsWnoqeI2w=
+github.com/medivhc/tracekit v0.5.0 h1:kXKeMhy+c5tH+7QTRyZKnkTOGKmajMwhJZLvnk63Y5c=
+github.com/medivhc/tracekit v0.5.0/go.mod h1:kkNoCyC6s+8jd0xOfHbzmPC9YwE8psdJWcsWnoqeI2w=
```

P44 分支只保留评估结果；升级已在 P45 作为独立依赖变更落地
（`require`/`replace`/`go.sum`），便于回滚。

## 2. 兼容性分析

agent-runtime 只使用 root package（`medivhc/tracekit`），未使用
`sdk/go/tracekitx`、`cmd/tracekit`、`bridge`、`index` 或 `export`。

| 变更 | 影响 | 判断 |
| --- | --- | --- |
| `Version` → `0.5.0` | 仅上报版本 | 无影响 |
| 事件 wire `Event.Version` 仍为 `1` | NDJSON 字段/编码不变 | 无影响 |
| `Config` 新增 `Backend` 字段 | 纯增量；agent-runtime 不设置 | 无影响 |
| `Init` 错误文本更具体，带字段/路径 | `internal/tracing.Init` 只做 `%w` 包装 | 无影响（错误文本可能变化） |
| `ParseLevel` 别名增加、大小写敏感 | facade 已先 `strings.ToLower` | 无影响 |
| `Flush` 在 `Close` 后返回 `ErrClosed` | facade 用 `active` 守卫，不会在关闭后调用 | 无影响 |
| `query`/`scan`/`index`/`export` 扩展 | agent-runtime 不调用 | 无影响 |
| `sink.go` 重构、默认 NDJSON 后端 | 继续使用 `Dir` + 默认后端 | 无影响 |

风险点只有两个，均已有防护：

1. `internal/tracing.Close()` 先 `active.Store(false)` 再调用
   `tracekit.Close()`，因此 `Flush`/`Event` 不会命中 v0.5 的
   `ErrClosed`/关闭后语义。
2. `FromEnv` 对 `AGENT_TRACE_LEVEL` 先转小写再 `ParseLevel`，不受
   v0.5 大小写敏感影响。

## 3. 验证记录

独立 worktree（`2fa59ce`，不污染工作分支）：

```bash
git worktree add /tmp/opencode/ar-v05 HEAD
cd /tmp/opencode/ar-v05
go mod edit -require=medivhc/tracekit@v0.5.0
go mod edit -replace=medivhc/tracekit=github.com/medivhc/tracekit@v0.5.0
GOFLAGS=-mod=mod go mod tidy
go build ./...
go test ./... -count=1
```

结果：

- `go build ./...`：通过
- `go test ./... -count=1`：全部包通过（含 `internal/api`、`internal/engine`、
  `internal/store`、`cmd/agent-runtime`）

## 4. 建议

- 升级放到单独的依赖 PR：只改 `go.mod` / `go.sum` 与 CHANGELOG，不掺功能改动。
- 升级后跑一次真实 `serve` 烟测，确认 `process.start` / `process.stop`、请求
  trace 与 `X-Trace-Id` 仍正常；本次 v0.5 评估已覆盖编译和全量测试。
- 若需要 v0.5 的 `tracekitx` 便利 API（`InitFromEnv`、`Middleware`、`EmitRoot`），
  应另开重构，不建议与版本升级混在一起。

## 5. tracekit 仓文档漂移清单

`docs/adoption/agent-runtime.md` 在 tracekit 仓，本分支无法直接修改。以下描述
在 P44 合入后需要同步：

| 位置 | 当前描述 | 应改为 |
| --- | --- | --- |
| 文件头 `状态` | “还缺 `process.stop`” | 已接线 `process.start` / `process.stop` |
| §1 接入点 | “写 `process.start`” | 写 `process.start` + `process.stop`（defer，Close 前） |
| §4 落点表 `rt.Close()` 行 | “项目当前只写 `process.start`，`process.stop` 尚未接线” | `Close()` 前写 `process.stop` |
| §6 事件表 `进程` 行 | `process.start`（`process.stop` 尚未接线） | `process.start`、`process.stop` |
| §9 常见坑 4 | “项目当前没有 `process.stop`，不要照抄” | 关闭顺序：先写 `process.stop` 再 `Close()` |
| §10 状态与后续 | “`process.stop` 仍是缺口” | 已补齐；剩余项为依赖升级 |

同一结论也出现在 tracekit 仓的 `docs/integration-guide-v2.md`（agent-runtime
小节与 P1 表）、`docs/integration-audit-followup.md`、`docs/adoption/README.md`
和 `docs/p48-v05-final.md`，需要按上表一并回访。
