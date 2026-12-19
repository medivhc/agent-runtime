# bench/soak（P48 长稳压测）

`bench/soak` 用真实 `agent-runtime serve` 二进制做连续混合负载，持续创建会话
并驱动 SSE turn，同时周期采样进程 RSS、文件描述符和 SQLite 文件大小，用来补齐
[`docs/product-acceptance.md`](../../docs/product-acceptance.md) 中“尚未做 24h soak、
内存增长、SQLite 膨胀观测”的缺口。

它复用 [`bench/regression`](../regression) 的外部 HTTP 压测器（`-mode=soak`）与
本地确定性 OpenAI 兼容 SSE mock，不 import 运行时内部包，也不访问外网或真实模型。

## 快速冒烟

```bash
# 30 秒冒烟；适合每次改动压测器后自检，不作为长稳结论
bench/soak/run.sh

# 自定义输出目录、时长和告警阈值
OUT=/tmp/opencode/p48-soak DURATION=2m WORKERS=4 \
  MAX_RSS_GROWTH_MB=64 MAX_DB_GROWTH_MB=256 bench/soak/run.sh
```

输出（默认均被 `.gitignore` 忽略）：

```text
/tmp/opencode/p48-soak-results/
  soak.log           # 完整控制台输出
  soak.json          # 机器读结果：逐样本时间序列 + 汇总 + 判定
  soak-report.md     # 人读报告：延迟、资源、审计校验、失败原因
  bin/agent-runtime  # 被测二进制
  bin/bench-regression
```

退出码：`0` 表示无请求错误、审计链校验通过、且所有已启用的增长阈值未超限；
否则非零并打印失败原因。关闭阈值（默认 `0`）时只报告增长，不因增长判失败。

## 24h 发布长稳

在目标部署规格的空闲机器上运行（不要在期间并行跑其他重基准）：

```bash
OUT=/var/tmp/agent-runtime-soak-24h \
  DURATION=24h \
  WORKERS=2 \
  DELAY_MS=50 \
  CREATE_EVERY=50 \
  SAMPLE_INTERVAL=10s \
  MAX_RSS_GROWTH_MB=128 \
  MAX_DB_GROWTH_MB=4096 \
  bench/soak/run.sh
```

* `DURATION`：连续负载时长。24h 是产品验收建议值，脚本本身支持任意 Go duration。
* `WORKERS`：并发 worker 数；每个 worker 串行执行“打开 SSE → 提交 turn → 等
  `turn.finished`”。每个 worker 同时只占一个活跃会话/turn。
* `DELTAS` / `DELAY_MS` / `FIRST_DELAY_MS`：mock provider 的 token 数与间隔，
  决定单 turn 时长和总体写入速率（默认 20 deltas × 2ms ≈ 50ms/turn，4 worker 约
  35–45 turns/s；10 秒冒烟写入约 6–10 MiB DB 和约 16 MiB WAL，全天速率需按磁盘
  容量折算）。上面的 24h
  示例用 2 worker + `DELAY_MS=50` 把写入压到约 2 turns/s，避免 24h 写满磁盘；
  正式验收可按目标流量与磁盘预算调整。
* `CREATE_EVERY`：每个 worker 每完成 N 个 turn 新建一个会话（`1` = 每 turn 新建，
  `0` = 只建首个会话后一直复用）。默认 50 同时覆盖会话创建/审计写入与 turn 写入。
* `SOAK_IDEMPOTENCY=unique`：每次建会话带唯一 `Idempotency-Key`，额外观察幂等键表
  增长；默认 `none`。
* `MAX_RSS_GROWTH_MB` / `MAX_DB_GROWTH_MB`：按“结束值 - 开始值”判定。`0` 表示只
  报告不判定。`MAX_DB_GROWTH_MB` 统计 `agent.db + agent.db-wal + agent.db-shm`
  总增长（WAL 会随 checkpoint 波动，单看 `agent.db` 会低估）。
* `KEEP=1`：失败或排查时保留 harness 创建的临时 data dir（默认成功后删除）。
* 每个 worker 复用会话，但每轮都新建一条 SSE 连接并在 `turn.finished` 后关闭；
  同时测到创建、幂等、turn 执行、消息/审计持久化与 SSE 连接生命周期。

## 采样与字段

每 `SAMPLE_INTERVAL` 采样一次，并在负载前后各补一个基线/末尾样本：

| 字段 | 含义 |
|---|---|
| `rss_bytes` | `/proc/<pid>/status` 的 `VmRSS`（Linux；其他平台为 0） |
| `db_bytes` / `wal_bytes` / `shm_bytes` / `total_bytes` | `agent.db` 及 WAL/SHM 文件字节数 |
| `open_fds` | `/proc/<pid>/fd` 条目数（Linux） |
| `audit_checked` / `audit_ok` | 结束时 `GET /v1/audit/verify` 的校验结果 |
| `sessions_created` / `turns_completed` | 成功落库/完成的操作计数 |
| `create_ms` / `ttft_ms` / `turn_ms` | create、submit→首个 delta、submit→finished 分布 |

`summary.rss_growth_mib_per_hour` 与 `total_disk_growth_mib_per_hour` 是本次观测
窗口内线性外推的速率；短时间冒烟（几十秒）里的 MiB/h 会被首轮堆扩张或 WAL
checkpoint 放大，不能当成 24h 泄漏率，必须看完整时段样本曲线和 `soak.json` 原始
序列。

## 限制

* 单实例、单进程、本地 mock provider；不覆盖多实例共享 SQLite、反向代理/副本、
  真实模型的首包抖动和网络重试。
* 负载集中在创建 + 流式 turn + 审计写入，不包含沙箱工具、取消风暴或大规模
  历史查询；这些场景由现有契约 / `bench/idempotency` / `bench/regression` 覆盖。
* 进程退出后 `soak/run.sh` 会清理临时 data dir（除非保留）；`soak.json` 与
  `soak-report.md` 已经包含聚合与全部资源样本，可归档到发布记录。
