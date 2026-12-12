# 会话恢复与多会话并发（W-14）

本文说明 agent-runtime 在进程重启后的恢复语义，以及 engine 如何在多个会话之间调度
turn、如何做全局背压。设计依据见 [`docs/DESIGN.md`](./DESIGN.md) §9.3 / §10.2。

## 1. 启动恢复

`engine.Start` 在启动 dispatcher 之前先执行一次恢复事务
（`session.Manager.RecoverInterruptedReport` → `store.RecoverInterruptedReport`）：

| 对象 | 恢复动作 |
|---|---|
| `turns.status='running'` | → `interrupted`，写 `error_code=interrupted`、`finished_at` |
| `sessions.status='running'` | → `idle`，保留会话与历史消息 |
| `credential_leases.status='active'` | → `expired`（撤销上次进程的 lease） |
| `sandbox_runs.status='running'` | → `lost`（不按 pid 盲杀） |
| `tool_calls.status IN ('pending','running')` | → `interrupted` |
| 已声明但缺少结果的 tool call | 补一条 `role=tool` 的合成消息 `{"error":"interrupted"}` |

**恢复不会重新执行工具**：写文件、发请求、执行命令都可能产生副作用。用户可以提交新的
turn，让模型基于当前工作区和完整历史继续；已完成的消息与工具结果保持原样。

恢复事务在同一个 SQLite 事务内完成，重复执行是幂等的。

### 未完成队列的重放

`turns.status='queued'` 的 turn 不会被修改。`engine.Start` 先执行恢复，然后启动
dispatcher；dispatcher 立即扫描 `ListQueuedSessions`，因此进程重启前已持久化的排队 turn
会被**继续执行**（不是重新执行已 running 的 turn）。这就是“恢复活动会话并重放未完成
状态”的边界：队列重放，running 中断。

### 审计与 trace

恢复完成后 engine 写入：

- 每个被中断的 turn：审计 `turn.interrupted`（`outcome=error`、`detail.error_code=interrupted`）
- 每条补出的合成工具结果：审计 `tool.finish`（`outcome=error`，带 `tool_call_id`/工具名）
- 一条汇总审计：`session.recover`（中断 turn 数、合成工具结果数、排队会话数）
- tracekit 事件：`engine.recover`、`engine.start`，以及每个 worker 的
  `engine.worker.start` / `engine.worker.stop`、每个 turn 的 `engine.turn.start`

`session.Manager` 同时发出 `session.recover` trace 事件（含 `turns` /
`repaired_tools` / `queued_sessions`）。

## 2. 多会话并发

### 隔离模型

```text
dispatcher（单 goroutine，100ms tick + wake 通知）
  │
  ├─ session A worker ── 同一时刻只 claim 一个 turn，顺序执行 A 的队列
  ├─ session B worker ── 与 A 并发
  └─ session C worker ── 受全局 slot 限制，等待 A/B 释放
```

- **会话内串行**：每个会话最多一个 worker，`ClaimNextTurn` 保证 turn 顺序；消息 seq 与
  provider 上下文顺序一致。
- **会话间并发**：不同会话的 worker 可同时调用 provider / 工具；各自使用独立的
  turn context 与取消函数，`Cancel` 只影响目标会话。
- **全局背压**：`engine.Config.MaxConcurrentSessions`（默认 8）限制同时运行的 worker 数。
  超出上限的会话保持 `queued` 状态，dispatcher 在 slot 释放后（`notify` + tick）重试，
  不会为每个排队会话创建 goroutine。
- **队列背压**：每会话 queued turn 默认上限 8，超限返回 `409 queue_full`。

### 配置

```toml
[limits]
max_concurrent_sessions = 8   # 同时运行的会话 worker 上限
```

环境变量：`AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS`。必须大于 0。

### 取消与停机

- `POST /v1/sessions/{id}/cancel` → 仅取消该会话 running turn 与 queued turn。
- `engine.Close` / `Start` 的 ctx 取消 → 取消所有 worker 的 running turn，等待落盘后退出；
  下次启动由恢复事务把仍为 `running` 的 turn 标记为 `interrupted`。

## 3. 测试

| 测试 | 覆盖 |
|---|---|
| `TestStartupRecoveryInterruptsRunningTurnAndRepairsToolCalls` | running → interrupted、session→idle、合成工具结果、`turn.interrupted` 审计、provider 不被调用 |
| `TestRecoveryIsIdempotent` | 连续执行两次恢复：第二次 0 中断、0 修复，合成 tool 结果只出现一次 |
| `TestRecoveredSessionAcceptsNewTurn` | 恢复后原会话可提交新 turn；中断 turn 不重放；历史消息与新回复按顺序保留 |
| `TestStartupResumesQueuedTurns` | 重启前 queued 的 turn 在启动后继续执行并落消息 |
| `TestConcurrentSessionsRunInParallel` | 两个会话同时运行，最大并发 = 2 |
| `TestConcurrencyLimitAppliesBackpressure` | 上限 1 时第二个会话等待 slot，不会超发；释放后完成 |
| `TestConcurrencyCapHoldsAcrossManySessions` | 6 个会话、上限 2：并发峰值严格不超过 2，所有 turn 最终完成 |
| `TestSameSessionTurnsAreSerialized` | 同一会话两个 turn 顺序执行，最大并发 = 1，消息分组正确 |
| `TestEngineRecoveryAndWorkersEmitTrace` | tracekit 收到 `engine.recover` / worker / turn 事件且带 trace id |

运行：

```bash
go test ./internal/engine ./internal/session ./internal/store -run 'Recovery|Concurrent|Serialized|Resume|Trace' -v
go test -race ./internal/engine
```
