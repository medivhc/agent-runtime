# 会话生命周期 demo（cancel + recover）

这个 demo 用**真实 HTTP API、真实 SQLite、真实 engine**走完一个会话的完整生命周期，
全程本地、无需 API key、无需联网：

1. **session → tool call**：创建会话，提交 turn；确定性 mock provider 返回
   `write_file` 调用，engine 执行工具并回填结果，最终完成。
2. **cancel**：再提交一个 turn，趁 provider 还没返回时取消会话；断言 turn 变为
   `cancelled`，且工具**没有**产生副作用。
3. **crash → recover**：再提交一个 turn，在它运行中 `kill -9` 进程；用同一份数据目录
   重启后，启动恢复把 running turn 标成 `interrupted`，会话回到 `idle`。
4. **resume**：在原会话上提交新 turn，成功完成并落盘。

## 一键运行

```bash
bash examples/lifecycle/run.sh
```

需要 `go`、`curl`、`jq`。输出类似：

```text
== 1/4 session -> tool call -> completed ==
turn:    turn_... completed; hello.txt written
== 2/4 cancel an in-flight turn ==
turn:    turn_... cancelled; no tool side effect
== 3/4 crash mid-turn, restart, observe recovery ==
turn:    turn_... interrupted (error_code=interrupted)
session: ses_... idle
== 4/4 resume on the recovered session ==
turn:    turn_... completed; same session reused (1 session)
== done in 10s ==
```

## 可配置项

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LIFECYCLE_AGENT_PORT` | `7419` | agent-runtime HTTP 端口 |
| `LIFECYCLE_MOCK_PORT` | `7420` | mock provider 端口 |
| `LIFECYCLE_DELAY` | `3s` | 每次模型响应的延迟；留出取消/崩溃的时间窗 |

## 它验证了什么

- **取消**：`POST /v1/sessions/{id}/cancel` 中止运行中的 turn，且不会重放已声明工具。
- **恢复**：进程崩溃后重启，`running` turn → `interrupted`、`sessions.status` → `idle`，
  已完成消息与工具结果保持不变（见 [`docs/recovery.md`](../../docs/recovery.md)）。
- **续跑**：恢复后可以在同一会话继续提交 turn，而不是新建会话。
- **审计**：`GET /v1/sessions/{id}/audit` 能看到 `turn.interrupted`、`session.cancel`、
  `tool.finish` 等事件。

## 手动复盘

demo 结束会打印一条命令，例如：

```bash
AGENT_RUNTIME_DATA_DIR=/tmp/agent-runtime-lifecycle.xxxx/data \
  agent-runtime replay -session ses_...
```

即可查看完整转录（turns + messages），其中能看到被中断的 turn 和最终成功的一轮。
