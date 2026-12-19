# 沙箱产品验收记录（P11）

> 日期：2026-12-12 · 分支 `p11-sandbox-bench` · 基线 `origin/main` `72176eb`（v0.7.0）
> 主机：Linux 5.15.0-139-generic，20 vCPU / 31 GiB，Go 1.23.1
> 工具：[`examples/acceptance`](../examples/acceptance)（真实二进制 + 真实 HTTP/SSE + 真实 SQLite）

## 0. 结论

| 验收路径 | 沙箱 | 检查数 | 结果 |
|---|---|---:|---|
| 默认 `make acceptance` | 关闭 | 12 | **PASS** |
| `ACCEPTANCE_SANDBOX=1 make acceptance` | 开启 | 15 | **PASS** |

沙箱路径证明了三件事：

1. allowlist 命中：`run_command ls` 以 exit 0 完成，stdout 为 `hello.txt`；
2. allowlist 拒绝：`run_command rm hello.txt` 在执行前返回 `denied`，
   `command "rm" is not allowed`，workspace 里的 `hello.txt` 仍然存在；
3. 审计可核对：`tool.finish` 同时记录 `run_command` 的 `ok` 与 `denied`，
   `GET /v1/audit/verify` 哈希链通过（22 events）。

SSE 首 delta、流中断线、`Last-Event-ID` 重连也在同一沙箱工具循环下通过。

## 1. 运行方式

```bash
# 默认验收（sandbox.enabled=false）
make acceptance

# 沙箱验收：mock 切到 sandbox 场景，运行时打开沙箱并只允许 ls
ACCEPTANCE_SANDBOX=1 make acceptance

# 端口冲突或并行运行时覆盖端口
ACCEPTANCE_SANDBOX=1 ACCEPTANCE_AGENT_PORT=17819 ACCEPTANCE_MOCK_PORT=17820 make acceptance
```

默认报告写到 `out/acceptance/acceptance-report.{json,md}`；
`ACCEPTANCE_OUT` 可改目录，`ACCEPTANCE_KEEP=1` 会保留临时 SQLite、日志和 workspace。

## 2. 沙箱配置

`ACCEPTANCE_SANDBOX=1` 时 `examples/acceptance/run.sh` 写入：

```json
{
  "enabled": true,
  "max_timeout": "10s",
  "max_output_bytes": 65536,
  "max_open_files": 128,
  "landlock": "auto",
  "command_allowlist": ["ls"],
  "env_allowlist": ["PATH"]
}
```

`agent-runtime doctor` 的对应输出：

```text
[info] sandbox: enabled; landlock=auto available=true timeout=10s
[info] sandbox.command_allowlist: ls
doctor: all required checks passed
```

本机内核提供 Landlock，`auto` 会实际安装规则；未安装 Landlock 的主机会退化为
allowlist + 进程组 + rlimit，并在 doctor 中给出 warn。若要求“没有 Landlock 就拒绝启动”，
应使用 `landlock=require`。

## 3. 场景与断言

mock provider 的 sandbox 场景固定发起三次工具调用：

| 步骤 | 工具调用 | 预期 | 验收断言 |
|---|---|---|---|
| 1 | `write_file hello.txt` | 成功 | 文件内容为 `hello from agent-runtime demo` |
| 2 | `run_command ["ls"]` | 成功 | exit 0，stdout 含 `hello.txt` |
| 3 | `run_command ["rm","hello.txt"]` | 拒绝 | tool 结果 `error=denied`，文件仍存在 |

`examples/acceptance/client` 在 `-sandbox` 模式下额外检查：

- `call_demo_2` 的 tool 消息是合法 JSON，`exit_code=0` 且 stdout 含 `hello.txt`；
- `call_demo_3` 的 tool 消息 `error=denied`；
- 审计中 `run_command` 至少各有一条 `ok` 与 `denied` 的 `tool.finish`；
- 工作区 `hello.txt` 未被删除。

## 4. 检查表（沙箱运行，15/15 PASS）

| Check | Result | Detail |
|---|---|---|
| healthz | PASS | GET /v1/healthz returned ok |
| version | PASS | 0.7.0 (72176eb) schema v2 |
| session.create | PASS | ses_839ffaa00205ed4661609992924e8ee9 |
| turn.submit | PASS | turn_07ff28ddd3d1df1cf233b8cb98881312 |
| sse.first_delta | PASS | id=9 text="hello.txt 已写入，`ls" |
| sse.break | PASS | dropped the live connection after the first delta |
| turn.completed | PASS | turn_07ff28ddd3d1df1cf233b8cb98881312 |
| sse.reconnect | PASS | Last-Event-ID=9 replayed 3 events, ids 10..12 |
| messages | PASS | 8 messages |
| sandbox.allowlist | PASS | ls exit=0 stdout="hello.txt" |
| sandbox.denied | PASS | rm rejected before execution |
| workspace | PASS | hello.txt: "hello from agent-runtime demo" |
| audit.list | PASS | 10 events include the full turn lifecycle |
| sandbox.audit | PASS | run_command audit records both ok and denied outcomes |
| audit.verify | PASS | hash chain ok, 22 events checked |

最终 assistant 文本：

```text
hello.txt 已写入，`ls` 显示它就在工作区；未授权的 `rm` 被沙箱拒绝，文件仍然存在。
```

默认（沙箱关闭）运行是同一套 SSE/审计路径的 12 项检查，额外断言只有沙箱三项不执行；
两次运行都返回 `Result: PASSED`。P51 为默认和沙箱验收各增加 4 项 I2 标准接口检查
（`standard.healthz`、`standard.version`、`standard.metrics`、
`standard.trace_tail`），P52 再增加 3 项加固契约检查（`standard.methods`、
`standard.metrics_aliases`、`standard.trace_validation`），P53 增加 6 项凭据代理检查，
P54 在停止 `serve` 后追加 5 项离线数据保留/`gc` 检查（`gc.dry_run`、
`gc.session_purge`、`gc.idempotency`、`gc.compliance_retention`、`gc.audit_chain`），
因此当前默认运行是 24 项、沙箱运行是 27 项（凭据代理模式 30 项、MCP 模式 27 项）；
本节 §4 的 15/15
是 P11 时的历史快照。

## 5. 覆盖边界

这次验收证明的是产品路径可用，不是完整的沙箱逃逸测试：

- 只验证一个 allowlist 命中（`ls`）和一个拒绝（`rm`）；没有枚举 rlimit、超时、
  输出截断、符号链接逃逸等边界，这些由 `internal/sandbox` 的单元测试覆盖
  （见 [`sandbox.md`](./sandbox.md) §8）。
- Landlock 是 `auto`；本机可用。CI/容器没有 Landlock 时，验收仍会通过 allowlist 路径，
  但不应把它当作内核文件隔离已验证。
- 没有网络 namespace；沙箱不隔离网络，见 [`sandbox.md`](./sandbox.md) §1、§9。
- mock 场景是固定的确定性脚本，不模拟模型自行构造任意命令。
