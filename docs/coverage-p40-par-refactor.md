# 单测覆盖率报告：internal/tools 与 internal/store 重构（P40-par）

> 分支：`p40-par-refactor` · 日期：2026-12-14 · 范围：`internal/tools`、`internal/store`
>
> 目标：在不改变公开 API 与行为的前提下做一轮重构，清理两个包内的重复扫描/
> 参数解析逻辑，并为此前只被上层间接覆盖的读取接口补直接单测，最后把覆盖率
> 数字与剩余缺口记录成可复现的报告。

## 1. 结论

| 包 | 重构前 | 重构后 | 变化 |
|---|---:|---:|---:|
| `internal/tools` | 511/593 = **86.2%** | 539/591 = **91.2%** | +5.0pp |
| `internal/store` | 340/582 = **58.4%** | 457/550 = **83.1%** | +24.7pp |
| 两包合计 | 851/1175 = **72.4%** | 996/1141 = **87.3%** | +14.9pp |

- 覆盖率按语句统计，只计入两个包自身的 `go test` 单测（不依赖 `internal/api`
  或 `internal/engine` 的间接调用），因此数字反映“包内直接契约”。
- 语句总数从 1175 降到 1141（−34）：重构删掉了重复的扫描代码，同时新增的辅助
  函数很小；工具包 593 → 591（−2），存储包 582 → 550（−32）。
- 全量 `go test ./... -count=1` 通过；`gofmt`、`go vet ./...` 无输出。

## 2. 重构内容

两个包都没有改导出符号、SQL 语义或错误文案；下面的改动都是等价替换。

### 2.1 `internal/store`

| 改动 | 说明 | 净效果 |
|---|---|---|
| `sessionColumns` / `turnColumns` 常量 | `GetSession`、`ListSessions`、`ListTurns`、`getTurnTx` 共用同一份列清单 | 列顺序不再有四处漂移风险 |
| `scanSessionRow` | `GetSession` 与 `ListSessions` 共用行扫描与 `completed_at` 指针转换 | 删除约 20 行重复 |
| `scanTurnRow` 复用 | `getTurnTx` 改为 `scanTurnRow(tx.QueryRowContext(...))`，不再复制 40 行可空字段处理 | 删除约 40 行重复 |
| `optionalString` | 统一 `sql.NullString → *string` 转换 | 替换 6 处手写分支 |
| `queuedSessionQuery` + `queuedSessionIDs(rowQuerier)` | `ListQueuedSessionIDs` 与恢复事务里的排队会话查询共用一条 SQL 和一个读取循环 | 删除约 20 行重复 |
| `QueuePosition` 删除不可达分支 | `COUNT(*)` 永远返回一行，原 `sql.ErrNoRows` 分支不可达；未知 turn 的语义（返回 0）写进注释并由测试锁定 | 代码与文档一致 |

`repository.go` 从 699 行降到 669 行，`api_support.go` 从 372 行降到 354 行。

### 2.2 `internal/tools`

| 改动 | 说明 | 净效果 |
|---|---|---|
| `resolveInvokeLimits` | `invoke` 与 `toolLimit` 共用默认值计算 | 上报的 limit 与实际执行的 limit 不会分叉 |
| `decodeArguments` | 4 个内置工具共用 JSON 参数解码与 `invalid arguments:` 前缀 | 错误契约单点维护 |
| `dirLister` | 把 `ListDir.Call` 内的递归闭包提取为带状态的 `walk` 方法 | `Call` 只保留参数校验与结果整形 |

`files.go` 420 行（+11，主要来自类型与方法签名），`invoke.go` 366 行（+1），
但 `ListDir.Call` 的嵌套层级从 4 层降到 2 层。

## 3. 新增单测

新增 3 个测试文件、19 个测试函数：

| 文件 | 覆盖内容 |
|---|---|
| `internal/store/api_support_test.go` | `ListSessions` 分页/游标/可空字段；`ListTurns` 的 `after_seq`、limit 与完成字段；`QueuePosition` 只数 queued 前驱；审计账本 `Append/Last/List/All` 与会话过滤、空表 `ErrNotFound`；`ListQueuedSessionIDs` + `CancelQueued`；`RecoverInterrupted`；`DeleteIdempotency`；关闭数据库后 24 个 API 全部返回错误而不是 panic；claim 的 ID 生成器失败必须回滚可重试 |
| `internal/tools/workspace_test.go` | `cleanRelPath` 边界表（空/NUL/超长/绝对路径/`..`/根目录）；`workspaceRoot` 校验；`withinRoot`；`ensureDir` 拒绝符号链接与文件占位；`prepareWriteTarget` 的 `create_dirs`、父目录逃逸、已存在符号链接；`atomicWrite` 覆盖写与权限；`DeniedError` 文案；重复注册文件工具；4 个工具对非法 JSON 参数的统一报错 |
| `internal/tools/command_edge_test.go` | `commandResult` 的成功/非零退出/超时/被杀/截断映射；`envFromAllowlist` 的空白、`=`、未设置键过滤 |

其中存储包新增的关闭库错误矩阵把 `GetIdempotency`、`LastAuditEvent`、
`ListAuditEvents`、`AllAuditEvents`、`QueuePosition`、`RecoverInterrupted*` 等
从 0% 直接拉到 100%，同时锁定“关闭后返回 error，不 panic”的边界。

## 4. 剩余缺口

| 函数 | 覆盖率 | 未覆盖说明 |
|---|---:|---|
| `tools/workspace.go atomicWrite` | 60.0% | 临时文件创建/写入/`chmod`/`sync`/`rename` 的 OS 失败分支需要故障注入；成功、覆盖、权限、目标目录不存在已覆盖 |
| `store/repository.go getTurnTx` | 66.7% | `ErrNotFound` 分支在“刚 SELECT 到 id 再按 id 查询”的同一事务内不可达 |
| `store/store.go applyMigration` | 66.7% | rollback/commit 失败需要数据库故障注入；内嵌迁移均为合法 SQL |
| `store/repository.go recoverInterrupted` | 70.7% | 各 UPDATE 的事务失败分支 |
| `store/repository.go repairOrphanToolCallsTx` | 70.9% | 历史坏 JSON 的跳过分支与逐查询错误分支；修复与二次幂等已覆盖 |
| `tools/files.go classifyEntry` | 71.4% | `other` 类型需要 FIFO/设备节点；symlink/dir/file 已覆盖 |
| `store/store.go loadMigrations` | 73.9% | 重复版本号/坏版本号分支在内嵌 FS 下不可达 |
| `store/store.go Migrate` | 74.1% | `schema_migrations` 扫描/遍历错误需要故障注入 |

其余低于 100% 的函数都只剩单条错误包装分支（例如 `RowsAffected` 失败），
没有未验证的业务语义。

## 5. 复现

```bash
export PATH=/usr/local/go/bin:$PATH

# 包级单测覆盖率（本报告的数字）
go test ./internal/tools ./internal/store -count=1 \
  -coverprofile=/tmp/p40-coverage.out
go tool cover -func=/tmp/p40-coverage.out | tail -1
go tool cover -html=/tmp/p40-coverage.out -o /tmp/p40-coverage.html

# 质量门禁
gofmt -l ./cmd ./internal
go vet ./...
go test ./... -count=1
```
