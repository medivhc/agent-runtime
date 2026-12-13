# 重构记录：engine 单体文件拆分（P34）

> 分支：`p34-refactor-iter` · 日期：2026-12-13 · 范围：`internal/engine`
>
> 目标：把 `internal/engine` 中最大的非测试文件按职责拆分，**行为与公开 API
> 完全不变**，并保留全部既有测试作为回归证明。

---

## 1. 重构前后

重构前，`internal/engine/engine.go` 有 **1183 行**，同时包含构造/生命周期、
提交、取消、调度、turn 循环、工具执行、provider 记账、trace 传递和通用辅助函数。
这是 `internal/` 下最大的非测试文件。

拆分后为 8 个文件，最大文件 398 行：

| 文件 | 行数 | 职责 |
|---|---:|---|
| `engine.go` | 208 | 包文档、常量、`Deps`/`Config`/`EventSink`、`Engine` 结构、`New`、`SetEventSink`、`Start`、`Close` |
| `submit.go` | 57 | `SubmitOptions`/`SubmitResult`/`Submit`：入队、排队位置、`turn.queued` 审计与事件 |
| `worker.go` | 166 | 调度循环（`dispatch`/`scan`）、worker 生命周期（`startWorker`/`runSession`）、运行中 turn 注册表、`notify` |
| `turn.go` | 398 | 单个 turn 的执行：`runTurn`、`runLoop`、`runTool`、消息落库、取消补全、终态 `finish` |
| `cancel.go` | 232 | `Cancel`、取消/停止运行中 turn、worker 消失等待、generation 与 stale cancel 记账 |
| `provider_call.go` | 79 | provider 调用开始/结束记账、`providerErrorCode` 归一化 |
| `trace.go` | 39 | 提交请求 span 的跨异步 worker 传递（`carryTrace`/`takeTrace`） |
| `helpers.go` | 73 | `emit`/`audit`、配置上限读取、时钟与 `mustDetail` |

合计 1252 行，其中约 70 行是各文件重复的 `package`/`import` 头；**函数体净行数
与重构前一致**。

### 1.1 函数归属

| 原 `engine.go` 中的符号 | 新文件 |
|---|---|
| `Deps`、`Config`、`EventSink`、`Engine`、`New`、`SetEventSink`、`Start`、`Close` | `engine.go` |
| `SubmitOptions`、`SubmitResult`、`Submit` | `submit.go` |
| `carryTrace`、`takeTrace` | `trace.go` |
| `Cancel`、`cancelRunning`、`stopAll`、`waitTimeout`、`beginCancel`、`endCancel`、`workerBusy`、`waitWorkerGone`、`stale`、`noteStaleCancel`、`takeStaleCancels` | `cancel.go` |
| `dispatch`、`scan`、`startWorker`、`runSession`、`register`、`unregister`、`notify` | `worker.go` |
| `runTurn`、`runLoop`、`runTool`、`appendToolMessage`、`persistPartialAssistant`、`synthesizeCancelled`、`finish`、`auditOutcome` | `turn.go` |
| `beginProviderCall`、`finishProviderCall`、`providerErrorCode` | `provider_call.go` |
| `emit`、`audit`、`maxSteps`、`maxContextBytes`、`maxToolResultBytes`、`toolTimeout`、`now`、`mustDetail` | `helpers.go` |

---

## 2. 不变性证明

本次是**纯文件移动**，没有重命名导出符号、没有改变函数签名、没有调整逻辑。

- 除 `package` / `import` 头外，拆分前后所有非空代码行按多重集合比较：
  **原始 1083 行 = 拆分后 1083 行，缺失 0，新增 0**。
- 导出 API（`New`、`Start`、`Submit`、`Cancel`、`Close`、`SetEventSink`、
  `Deps`、`Config`、`EventSink`、`SubmitOptions`、`SubmitResult`）位置变化但
  签名与语义不变；`internal/api`、`cmd` 等调用方无需修改。
- 既有测试（`engine_test.go`、`cancel_test.go`、`recovery_test.go`、
  `reliability_test.go`、`timeout_recovery_test.go`、`ga_load_test.go`）全部原样
  通过，没有放宽断言或跳过。

### 2.1 验证命令

```bash
export PATH=/usr/local/go/bin:$PATH
gofmt -l ./cmd ./internal     # 无输出
go build ./...
go vet ./...
go test ./... -count=1        # 全绿
```

---

## 3. 后续候选

本轮只处理最大的 `engine.go`。按当前行数，下一批可考虑的拆分对象：

| 文件 | 行数 | 可能的拆分方向 |
|---|---:|---|
| `internal/config/config.go` | 718 | 加载/校验/环境变量覆盖 |
| `internal/session/manager.go` | 701 | 会话状态机 / turn 队列 / 恢复 |
| `internal/store/repository.go` | 689 | 按聚合（sessions/turns/messages/audit）拆分 |

这些文件本轮**未改动**，避免把行为变更风险混入纯结构重构。
