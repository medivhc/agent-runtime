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

```json
{
  "limits": {
    "max_concurrent_sessions": 8
  }
}
```

环境变量：`AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS`。必须大于 0。

### 取消与停机

- `POST /v1/sessions/{id}/cancel` → 仅取消该会话 running turn 与 queued turn。
- `engine.Close` / `Start` 的 ctx 取消 → 取消所有 worker 的 running turn，等待落盘后退出；
  下次启动由恢复事务把仍为 `running` 的 turn 标记为 `interrupted`。

## 3. 数据保留与离线 `gc`（P53）

会话删除不暴露为在线 API；需要回收本地数据时使用离线命令 `agent-runtime gc`。
**先停止 `serve`**：运行中的 `audit.LoggerImpl` 会缓存哈希链头，GC 进程追加审计事件后
旧进程继续写入会造成链分叉。

```bash
# 只预览（不删除、不写审计）
agent-runtime gc --config config.json --session-retention 720h --dry-run --json

# 清理 30 天前的非活动会话 + 过期幂等键
agent-runtime gc --config config.json --session-retention 720h

# 默认仅清理过期幂等键，不删除任何会话
agent-runtime gc --config config.json
```

### 3.1 删除资格与级联范围

`--session-retention <duration>` 只匹配同时满足以下条件的会话：

- 状态为 `idle`、`completed`、`failed` 或 `cancelled`；
- `updated_at <= now - duration`；
- 不存在 `queued` 或 `running` 状态的 turn。

`running` / `paused` 会话，以及仍有排队或运行 turn 的会话（即使状态为 `idle`）始终
受保护。每个会话在单个事务内重新检查资格后删除，并通过 SQLite 外键级联删除其
`turns`、`messages`、`tool_calls`、`sandbox_runs`、`provider_calls`。

**合规保留**：`audit_events` 与 `credential_leases` 没有 session 外键，`gc` 永不裁剪
它们。审计保留期定义为**永久保留**（哈希链保持从 genesis 起可验证）；每次实际删除
写一条 `session.delete` 审计（含 retention、cutoff 与各类子行计数），每次非 dry-run
运行写一条 `gc.run` 汇总审计（`audit_events_retained=true`、
`credential_leases_retained=true`）。`--dry-run` 只读，不删除任何行、不写审计事件。

`--idempotency`（默认 `true`）删除 `expires_at <= now` 的 `idempotency_keys`，包括
崩溃遗留的过期 `pending` 预留，使该 key 不再阻塞重试；`--idempotency=false` 可关闭。
`--json` 报告字段：`ran_at`、`dry_run`、`session_retention`、`sessions_cutoff`、
`sessions_removed`、`session_ids`、`turns_removed`、`messages_removed`、
`tool_calls_removed`、`sandbox_runs_removed`、`provider_calls_removed`、
`idempotency_keys_removed`（dry-run 下 removed 计数表示“将删除”）。

### 3.2 测试

| 测试 | 覆盖 |
|---|---|
| `TestListGCSessionsFiltersActiveAndRecent` | 仅老的非运行且无活动 turn 的会话入选；running/paused/recent/有 queued 或 running turn 的会话被排除 |
| `TestPurgeSessionCascadesAndRetainsComplianceRecords` | 单事务级联删除 5 类子表并返回计数；audit/lease 保留；重复删除为 no-op |
| `TestPurgeSessionRefusesActiveAndRecentSessions` | 资格复检拒绝 running/paused/recent/queued 会话 |
| `TestDeleteExpiredIdempotency` | 过期 complete/pending 与未过期键的计数和删除 |
| `TestGCRemovesRetainedSessionsAndExpiredIdempotency` | CLI 删除会话/过期幂等键，保留乐观会话与 lease，`session.delete`/`gc.run` 审计链校验 OK |
| `TestGCDryRunWritesNothing` | dry-run 报告计数但数据与审计均不变 |
| `TestGCHumanOutputAndIdempotencyToggle` | 人类可读输出与 `--idempotency=false` |

### 3.3 黑盒验收覆盖（P54）

[`examples/acceptance`](../examples/acceptance/README.md) 在线阶段结束后会优雅停止
`serve`，由 `examples/acceptance/gc-check` 对同一真实 SQLite 调用真实
`agent-runtime gc --config ...` CLI 并追加 5 项检查：

| 验收检查 | 覆盖 |
|---|---|
| `gc.dry_run` | `--dry-run --json` 报告待删会话/子表计数/过期幂等键，且数据库与审计零变更 |
| `gc.session_purge` | `--session-retention 24h --json` 删除过期会话并级联 5 类子表，受保护的新会话保留 |
| `gc.idempotency` | 过期 complete/pending 幂等键删除、未过期键保留 |
| `gc.compliance_retention` | `audit_events` 与 `credential_leases` 永久保留，追加 `session.delete`/`gc.run` 审计与保留标志 |
| `gc.audit_chain` | `gc` 写入后审计哈希链仍为 `ok=true` |

默认 `make acceptance` 共 24 项检查、沙箱 27 项、凭据代理 30 项。

---

## 4. 测试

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
