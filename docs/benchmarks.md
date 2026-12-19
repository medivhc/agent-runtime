# agent-runtime 性能回归基准（P8 / P11 / P17 / P13 / P18 / P23 / P28 / P29 / P29b / P32 / P37 / P41 / P48 / P49 / P50 / P51 / P52 / P53 / P54 / P55 / P56 / P57 / P58）

> 日期：2026-12-12（P8–P18）· 2026-12-13（P23 / P28 / P29 / P29b / P32 / P37）·
> 2026-12-14（P41）· 2026-12-19（P48 / P49 / P50 / P51 / P52 / P53 / P54 / P55 / P56 / P57）·
> 2026-12-20（P58）· 分支：P8 `p8-bench-regression`，
> P11 `p11-sandbox-bench`，P13 `p13-perf-profile`，P18 `p18-obs-bench-iter`，
> P23 `p23-perf-profile-iter`，P28 `p16-parallel`，P29 `p29-perf-bench`，
> P29b `p29-bench-iter`，P32 `p32-bench-refresh`，P37 `p37-bench-refresh`，
> P41 `p41-perf-bench`，P48 `p48-par-stability` / `p48-soak-hardening`，
> P49 `p49-par-soak-docs`，P50 `p50-par-bench-context`，P51 `p51-par-docs-acceptance`，
> P52 `p52-par-bench-soak` / `p52-par-acceptance`，P53 `p53-par-acceptance`，
> P54 `p54-par-acceptance`，P55 `p55-par-acceptance`，P56 `p56-par-acceptance`，
> P57 `p57-par-acceptance`，P58 `p58-par-acceptance`
> 基线：`origin/main` `92a7a17`（P8）/ `72176eb`（P11）/ `51a4435`（P13），均为 v0.7.0；
> P18 被测版本为 v0.8.0 `4e02fb6`；P23 基线为 `83a66b6`；P28 基线为 `74b4226`；
> P29 基线为 `cd5745f`；P29b 基线为 `02eae14`；P32 基线为 `4eed4c4`（P30 合入点）；
> P37 被测 `52aa5b3`（P36 合入点），对照仍为 `4eed4c4`；
> P41 被测 `828cac2`（P40 合入点），对照为 P37 分支 `0d1cf50` 构建的二进制；
> P52 被测 `6f2202d`（P51 合入点）；P52 验收/文档对 `1e15b63`（P51 加固 + P52 二轮合入点）；
> P53 凭据代理验收对 `81b27bd`；P54 数据保留/`gc` 验收对 `051c2fc`（P53 合入点）；
> P55 MCP 适配器验收对 `c8a8f46`（P54 合入点）；P56 MCP resources 验收对 `915065c`
> （P55 合入点）；P57 MCP prompts 验收对 `37119e1`（P56 合入点）；P58 MCP
> list_changed 验收对 `f36f3f8`（P57 合入点）
> 对照：baseline `d1559c0`（v0.4.0，首个带流式 turn loop 的版本）
> 目标：首 token 延迟（TTFT）、并发吞吐与会话创建成本；P11 另测并发幂等，
> P13 剖析 create 路径并做一处微优化，P18 在 v0.8.0 发布后复测同一组场景，
> P23 补全启动延迟与取消延迟并做一处 WAL 调优，P28 在 P24–P27 合入后做健康
> 磁盘复测，P29 在 P27/P28 合入后做 3×5 复测，P29b 补 store/tools 包内微基准，
> P32 以 P30 二进制为基线、用对称 GA 配额 profile 复跑并发/配额 3×5，P37 以
> 20 个单次样本刷新冷启动、任务派发与上下文装配延迟，P41 在 P40 之后用
> 40 个样本 + 同一窗口 A/B 复测同样三项。
> **P8/P11 只做测量；P13 的唯一代码改动是 `internal/audit` 缓存哈希链头（见 §9）；
> P23 的唯一运行时改动是 `wal_autocheckpoint`（见 §11）；P28/P29/P29b/P32/P37/P41
> 只做测量（见 §12/§13/§14/§15/§16/§17）。**
> P11 的数据见 §7；P8 的 TTFT 数据保持不变；P18 的 5 轮复测见 §10；
> P23 的启动/吞吐/取消完整 profile 见 §11；P28 的对照见 §12；P29 的最新 HTTP
> 对照见 §13；P29b 的 store/tools 微基准见 §14；P32 的 P30 基线复测见 §15；
> P37 的冷启动/派发/上下文刷新见 §16；P41 的复测见 §17；P48 长稳压测工具与
> 冒烟见 §18；P49 两套 soak 入口对齐与复测见 §19；P50 共享主机负载上下文与
> 基准刷新见 §20；P51 I2 标准接口验收/soak 与基准上下文对齐见 §21；P52 基准与
> soak 二轮复测见 §22；P52 I2 加固验收、P53 凭据代理验收、P54 数据保留/`gc`
> 验收、P55 MCP 适配器验收、P56 MCP resources 验收、P57 MCP prompts 验收、P58 MCP
> list_changed 验收与各轮基准刷新见 §23/§24/§25/§26/§27/§28/§29。

可复现工具：[`bench/regression`](../bench/regression)（外部 HTTP 压测器 + 本地 OpenAI 兼容 SSE mock）。
旧版 `bench/loadtest`（P5 分支）直接 import 运行时内部包，只能绑定一个 revision；
P8 的对照需要同一份压测器驱动两个不同版本的二进制，因此新增了只依赖标准库、
通过公开 HTTP API 交互的 `bench/regression`。

---

## 0. 结论摘要

| 场景 | 指标 | baseline v0.4.0 | current main | 变化 |
|---|---|---:|---:|---:|
| 单会话流式 | TTFT P50 | 11.87 ms | 12.20 ms | **+2.8%** |
| 8 并发流式 | TTFT P50 | 19.13 ms | 20.01 ms | **+4.6%** |
| 8 并发流式 | 吞吐 P50 | 125.0 turns/s | 121.5 turns/s | **-2.8%** |
| 32 并发流式 | TTFT P50 | 52.48 ms | 88.02 ms | **+67.7%** |
| 32 并发流式 | 吞吐 P50 | 202.2 turns/s | 171.5 turns/s | **-15.1%** |
| 会话创建（64 个 / 16 并发） | 吞吐 P50 | 4561.7 creates/s | 1055.8 creates/s | **-76.9%** |
| 会话创建（64 个 / 16 并发） | 延迟 P95 | 4.90 ms | 48.65 ms | **+893%** |

一句话结论：

- **单会话 / 8 并发的首 token 延迟没有实质回归**（约 3–5%，在共享主机噪声内）。
- **32 并发时 current 的 P50 TTFT 明显变高（+68%）、吞吐下降约 15%**；但 current 的
  P95 反而更低（95.7 ms vs 112.4 ms），说明新调度器把长尾压平、把延迟摊到了中位数。
- **会话创建吞吐相对 v0.4.0 下降约 77%**：current 的 `POST /v1/sessions` 现在每次都会写
  一条 `session.create` 哈希链审计；baseline 的 create handler 不写审计。SQLite 只有
  1 个写连接，16 并发下审计写把 P95 从约 5 ms 推到约 49 ms。
- 把基线换成 **v0.2.0**（最早可运行的 HTTP API）时，创建吞吐约 1079 creates/s，与 current
  的 1056 creates/s 基本持平；即 current 的创建吞吐是“回到 0.2 水平”，相对 v0.4.0 则是回退。

> 数字是单机、共享开发机上的回归信号，不是 SLA。P8 每个场景 5 轮，P11 的 create/幂等
> 场景 10 轮；baseline/current 交替运行，表格取“每轮先算分位数、再对轮次取中位数”，
> 并在正文给出轮间范围。

> **P11 追加（10 轮交替）**：同一 v0.4.0 对照下 create 吞吐为 1014.7 vs 562.2 creates/s
> （-44.6%），P95 20.82 vs 65.76 ms；并发同 key 重试在响应上幂等，但会在库里落多个
> session（32 请求最坏 32 个、64 请求最坏 55 个）。详见 §7。
> **P12 修复（2026-12-12）**：并发同 key 已用进程内 key gate 串行化，10 轮复测
> `duplicate_sessions` 全为 0，见 §8。
>
> **P28 对照（2026-12-13，main `74b4226`）**：本节的 current 列是 P8 时代
> （v0.7.0）数字。P23 的 WAL 调优已把 create P95 从约 49 ms 降到约 12 ms；
> P24–P27 未改运行时，复测见 §12。
>
> **P29 最新对照（2026-12-13，main `cd5745f`）**：3 轮 × 5 trials；create P95
> 6.98 ms、stream-8 TTFT P95 21.65 ms、stream-32 turn P95 130.12 ms。默认配额块
> 的完整-run 漂移经受控 A/B 确认不是代码回归。引用结论时请以 §13 为准。

---

## 1. 基线选择：为什么不是字面意义的 `v0.1.0`

仓库没有 `v0.1`/`v0.1.0` 的 git tag 或 GitHub release（`git ls-remote --tags` 为空）。
`CHANGELOG.md` 里的 `0.1.0` 是“initial Go skeleton”，对应 `6ae13df`：

- `cmd/agent-runtime/main.go` 的 `serve` 直接 `return errs.ErrNotImplemented`；
- `internal/engine/engine.go` 的 `Start` 也返回 `ErrNotImplemented`。

因此字面意义的 v0.1.0 **没有 HTTP 服务、没有 turn loop、没有首 token**，无法放进本基准。
按“最早能测到目标指标”的原则，本文采用：

| 版本 | commit | 能力 | 用途 |
|---|---|---|---|
| v0.1.0 | `6ae13df` | 只有 skeleton，`serve`/`engine` 未实现 | 不可测 |
| v0.2.0 | `35fa359` | 最早可运行的 HTTP API（create/list/turns/audit） | 仅 create 对照 |
| v0.4.0 | `d1559c0` | W-13 合入：SSE 流式、取消传播、并发 session worker | **主 baseline**（TTFT + 并发） |
| current | `92a7a17` | 0.7.0 release；运行时同 `b61e568`（仅 buildinfo 版本号不同） | 被测对象 |

`bench/regression/run.sh` 默认 `BASELINE_REF=d1559c0`。v0.2.0 没有流式 turn loop，
对 `stream` 模式会一直等不到 `message.delta`，所以只用于 create 对照（见 §4.2）。

---

## 2. 环境

| 项 | 值 |
|---|---|
| 主机 | `xc-pc-linux`，**共享开发机（非独占）** |
| CPU | 12th Gen Intel Core i7-12700，20 逻辑 CPU（`nproc=20`） |
| 内存 | 31 GiB；压测时 swap 8 GiB 已基本用满 |
| OS / 内核 | Linux `5.15.0-139-generic` x86_64 |
| 文件系统 | `/` 与 `/tmp` 在 `/dev/nvme0n1p2`（压测时已用 100%，可用空间紧张） |
| Go | `go1.23.1 linux/amd64`（模块声明 `go 1.22`） |
| SQLite | `modernc.org/sqlite v1.34.5`（纯 Go），WAL + `synchronous=NORMAL` + `busy_timeout=5000`，`SetMaxOpenConns(1)` |
| Provider | 本地 mock `POST /v1/chat/completions`，SSE 文本增量，无工具调用 |
| 采集期间负载 | `load average` ≈ 3.5–5.3；期间有其他 worker 的编译/测试突发 |
| 采集方式 | 5 轮，baseline/current **逐轮交替**；每轮全新进程 + 全新 SQLite + 全新 mock |

> **噪声说明**：共享主机上不同分钟的吞吐会差 20–50%。因此 runner 不做
> “先跑完 baseline、再跑完 current”，而是每轮交替，降低时间漂移带来的系统性偏差。
> 表中给的是 5 轮中位数，正文给出轮间 min–max。

---

## 3. 方法

### 3.1 压测器

[`bench/regression`](../bench/regression) 是只依赖 Go 标准库的外部客户端：

1. 为每个 trial 创建全新临时目录、SQLite 和 mock provider；
2. 用 `-config` 启动被测二进制 `agent-runtime serve`；
3. 从 `<data_dir>/api-token` 读取 bearer token，等待 `/v1/healthz`；
4. 通过公开 HTTP API 驱动压测；
5. 结束后 `SIGTERM` 服务并清理临时目录。

同一份压测器可以驱动任意 revision 的二进制，因为它不 import 运行时内部包。

### 3.2 工作负载

| 模式 | 行为 | 指标 |
|---|---|---|
| `create` | `concurrency` 个 worker 并发 `POST /v1/sessions`，共 `sessions` 个 | 单请求延迟、creates/s |
| `stream` | 先为 `sessions` 个会话各建一条 SSE 连接，barrier 后同时 `POST .../turns` | `submit → 首个 message.delta`（TTFT）、`submit → turn.finished`、turns/s |

mock provider 固定：首 token 前 `first_delay_ms=10`，之后 `deltas=20` 个 token、
每 token `delay_ms=2`，即每个 turn 约 50 ms 的“模型时间”。两个 revision 使用完全相同的
mock 时序，因此差值来自运行时开销，而不是 mock 抖动。

### 3.3 配额配置

- baseline（v0.4.0）没有全局/每客户端配额字段，使用 legacy 配置；
- current 使用 `cap-mode=ga`，并**关闭每客户端配额**（`max_concurrent_sessions_per_client=0`、
  `max_concurrent_requests_per_client=0`），以便测运行时本身；
- 1/8 并发时 current 全局 `max_concurrent_sessions=8`（生产默认），32 并发时显式抬到 32；
- 另跑一组 **shipped default**（全局 8、每客户端 4 sessions / 16 requests），代表 P7 默认策略下单客户端的体验。

> 两个 revision 的 config 解码都启用了 `DisallowUnknownFields`，所以压测器按
> `-cap-mode legacy|ga` 生成不同的配置字段集合；不能把 P7 字段塞给 v0.4.0。

### 3.4 统计

- 每轮先对 1/8/32 个样本算 P50/P90/P95/P99；
- 5 轮之间对“每轮的同一个分位数”取中位数；
- 吞吐 = 完成的操作数 / 该轮 measured wall time（create 为第一请求到最后一个 create 完成；
  stream 为 barrier 释放到最后一个 `turn.finished`）。

---

## 4. 结果

### 4.1 首 token 延迟（TTFT）

| 场景 | 轮数 | baseline P50 / P95 | current P50 / P95 | P50 变化 |
|---|---:|---:|---:|---:|
| stream-1 | 5 | 11.87 / 11.87 ms | 12.20 / 12.20 ms | +2.8% |
| stream-8 | 5 | 19.13 / 19.95 ms | 20.01 / 21.44 ms | +4.6% |
| stream-32 | 5 | 52.48 / 112.42 ms | 88.02 / 95.68 ms | +67.7% |

轮间范围（每轮 P50 的 min–max）：

- stream-1 baseline 11.87–11.87 ms；current 12.20–12.20 ms（单会话，几乎无抖动）。
- stream-8 baseline 18.46–19.95 ms；current 18.12–21.85 ms。
- stream-32 baseline 52.09–114.74 ms；current 79.69–95.85 ms。

**解读**：1 和 8 并发没有实质回归；32 并发时 current 的 P50 变高，但 P95 从 112 ms
降到 96 ms。baseline 的 32 并发分布很宽（部分会话早、部分会话晚），current 更均匀。
如果只看 P50，会得出“current 慢 68%”；如果看 P95/长尾，current 反而更稳。

### 4.2 并发吞吐

| 场景 | baseline 吞吐 P50（轮间 min–max） | current 吞吐 P50（轮间 min–max） | 变化 |
|---|---:|---:|---:|
| stream-1 | 18.9（18.7–19.0） turns/s | 18.6（18.4–18.8） turns/s | -1.7% |
| stream-8 | 125.0（120.1–128.0） turns/s | 121.5（117.9–124.2） turns/s | -2.8% |
| stream-32 | 202.2（194.4–240.4） turns/s | 171.5（167.6–173.8） turns/s | **-15.1%** |
| create-64 | 4561.7（3822.4–5005.8） creates/s | 1055.8（990.4–1066.2） creates/s | **-76.9%** |

#### 会话创建（v0.2 / v0.4 / current 三点对照）

同样的 64 个会话、16 并发：

| 版本 | commit | create P50 | create P95 | 吞吐 P50 |
|---|---|---:|---:|---:|
| v0.2.0（最早可运行 API） | `35fa359` | 14.45 ms | 20.05 ms | 1079.4 creates/s |
| v0.4.0（主 baseline） | `d1559c0` | 3.15 ms | 4.90 ms | 4561.7 creates/s |
| current main | `92a7a17`（实测 `b61e568`） | 3.92 ms | 48.65 ms | 1055.8 creates/s |

**解读**：current 的 create P50 仍接近 v0.4.0，但 P95 从 4.9 ms 涨到 48.7 ms，吞吐掉到
v0.2.0 的水平。current 的 `handleCreateSession` 在创建成功后新增了一条
`session.create` 审计事件（哈希链插入）；v0.4.0 的 handler 不写这条审计。SQLite 只有
1 个写连接，16 并发 create 时审计写与 session insert 串行化，直接抬高尾部延迟和总墙钟。
这是“可审计性换吞吐”的明确成本，不是存储层退化。

### 4.3 P7 默认配额（单客户端）

current 的 shipped default：全局 8、每客户端 4 sessions / 16 requests。

| 指标 | 值 |
|---|---:|
| TTFT P50 / P95 | 45.94 / 75.43 ms |
| turn P50 / P95 | 88.67 / 118.02 ms |
| 吞吐 P50 | 67.7 turns/s |
| 错误 | 0 |

对比“关闭每客户端配额”的 stream-8（121.5 turns/s），默认策略下单客户端吞吐约为一半，
因为每客户端 session 配额只允许 4 个 turn 同时跑。这是 P7 的**策略选择**，不是 P8 的
运行时回归；但它会直接影响单客户端用户的体感，故单独列出。

---

## 5. 复现

### 5.1 主对照（v0.4.0 vs current）

```bash
# 在 p8-bench-regression 分支根目录
TRIALS=5 bench/regression/run.sh

# 自定义输出目录 / 轮数 / 基线
OUT=/tmp/opencode/p8-final TRIALS=5 BASELINE_REF=d1559c0 bench/regression/run.sh

# 3 轮 × 每轮 5 trials（P29 起支持 TRIALS_PER_ROUND）
OUT=/tmp/opencode/p29-final TRIALS=3 TRIALS_PER_ROUND=5 bench/regression/run.sh

# 复用已经构建好的二进制（不重新 go build）
SKIP_BUILD=1 OUT=/tmp/opencode/p8-final bench/regression/run.sh
```

脚本会：

1. 从当前工作树构建 `agent-runtime-current`；
2. 用 `git worktree add --detach` 把 `BASELINE_REF` 检出到 `$OUT/build/agent-runtime`，
   构建 `agent-runtime-baseline`，然后移除 worktree；
3. 逐轮交替跑 `create-64`、`stream-1`、`stream-8`、`stream-32`，以及 current 的
   `stream-8-shipped-default`；`TRIALS` 是轮数，`TRIALS_PER_ROUND` 是每轮 trial
   数（默认 1，P29 的 3×5 复测使用 5）；
4. 用 `bench/regression/merge.py` 合并每轮的 trial JSON；
5. 用 `bench/regression/summarize.py` 生成 `$OUT/summary.md`。

> 当前 `go.mod` 将 tracekit 固定到 `v0.5.0`，不需要同级 checkout。只有构建
> p24 之前、仍使用 `replace medivhc/tracekit => ../tracekit` 的 baseline 时，
> 脚本才会在 `$OUT/build/tracekit` 准备 tracekit 源码：默认取仓库父目录的
> `tracekit`，也可以设置 `TRACEKIT_DIR=/path/to/tracekit`，或让脚本从
> `v0.2.0` tag 浅克隆。

### 5.2 v0.2.0 create-only 对照

v0.2.0 没有流式 turn loop，只跑 create：

```bash
# 在 v0.2.0 worktree 中构建
git worktree add --detach /tmp/ar-v020 35fa359
(cd /tmp/ar-v020 && go build -o /tmp/ar-v020-bin ./cmd/agent-runtime)

# 用主对照产出的压测器
/tmp/opencode/p8-final/bench-regression \
  -bin /tmp/ar-v020-bin \
  -mode create -sessions 64 -concurrency 16 -trials 5 \
  -json-out /tmp/opencode/p8-final/baseline/create-64-v020.json
```

### 5.3 单次手工运行

```bash
# 先构建压测器
go build -o /tmp/bench-regression ./bench/regression

# 直接驱动任意二进制
/tmp/bench-regression \
  -bin /path/to/agent-runtime \
  -mode stream -sessions 32 -deltas 20 -delay-ms 2 -first-delay-ms 10 \
  -trials 5 -cap-mode ga -max-concurrent-sessions 32 \
  -per-client-sessions 0 -per-client-requests 0 \
  -json-out /tmp/stream32.json
```

### 5.4 输出结构

```text
$OUT/
  baseline/
    create-64.json            # merge.py 合并后的 5 轮聚合
    create-64-r1.json ...      # 每轮单 trial 原始结果
    stream-1.json
    stream-8.json
    stream-32.json
  current/
    create-64.json
    stream-1.json
    stream-8.json
    stream-32.json
    stream-8-shipped-default.json
  summary.md                   # 对照表
```

每个 JSON 含 `metadata`、`config`、`trials[]`（每轮的 P50/P90/P95/P99）、
`metrics_median`（轮间中位数）和 `throughput_per_s`。`metadata` 记录 `tool`、
`host`、`go`、`go_maxprocs`、`num_cpu`、`binary`、`started_at`、`finished_at`；
Linux 上 `/proc/loadavg` 可读时还记录 `load_avg_start` / `load_avg_end`
（`[1m, 5m, 15m]` 负载，P50 起），便于跨时间判断共享主机噪声（见 §20）。

---

## 6. 限制

- **共享主机**：负载 3.5–5.3，swap 用满，其他 worker 会突发占用 CPU；绝对数字不能当 SLA。
  已用 5 轮交替 + 中位数降低漂移，但跨天比较仍应重跑。P50 起 JSON `metadata`
  自动记录 `load_avg_start` / `load_avg_end`，让每次结果自带负载上下文（§20）。
- **合成 provider**：mock 的 10 ms 首 token + 20×2 ms 增量是固定的，不模拟真实网络、
  首包排队、tokenizer 或工具调用；它测的是运行时在同等上游时序下的开销。
- **未做 CPU 绑核**：为了让 HTTP server、mock、SQLite 和 GC 的调度保持真实，没有用
  `taskset`；代价是噪声更大。
- **create 对照的差异包含功能差异**：current 每 create 多一条审计事件，这是有意的产品行为；
  本基准把它作为“端点成本”记录，而不是把它当作纯实现退化。
- **工具循环未覆盖**：P8 只回答首 token 与并发吞吐；工具调用延迟见 P5 的
  `bench/loadtest` 结果。

---

## 7. P11：create 成本与并发幂等（2026-12-12）

P8 只测了基线/当前的 TTFT 与吞吐，没有单独量化 create 端点，也没有并发幂等数据。
P11 在 `72176eb` 上补这两组数字，并给出沙箱验收记录（见
[`sandbox-acceptance.md`](./sandbox-acceptance.md)）。

### 7.1 方法

- 同一台共享主机、同一个 `bench/regression` 压测器；每轮全新 data dir、SQLite、进程；
- create 对照：v0.4.0（`d1559c0`）与 current（`72176eb`）逐轮交替，10 轮；
- 64 个会话、16 并发；current 使用 p7 profile（global cap 8，关闭每客户端配额）；
- “无 key vs 唯一 `Idempotency-Key`”也逐轮交替 10 轮，消除“谁后跑谁吃亏”；
- 幂等压测：`mode=idem`，N 个请求共享同一个 `Idempotency-Key`，10 轮；
  `same` 表示 body 相同，`diff` 表示 body 不同。报告每轮
  `GET /v1/sessions` 的落库总数——响应体不能证明副作用次数。

### 7.2 create 吞吐与延迟

| 版本 | creates/s P50（轮间 min–max） | create P50 | create P95 |
|---|---:|---:|---:|
| v0.4.0 baseline `d1559c0` | 1014.7（946.2–1810.1） | 14.84 ms | 20.82 ms |
| current `72176eb` | 562.2（42.7–740.3） | 13.43 ms | **65.76 ms** |
| 变化 | **-44.6%** | -9.5% | **+215.9%** |

吞吐约为 baseline 的 55%，**成本主要落在长尾**：P95 从约 21 ms 升到 66 ms，而 P50 在
10 轮里没有稳定方向（本次为 -9.5%，早先 5 轮为 +29.8%）。原因是 current 每次 create 都
写一条 `session.create` 审计；SQLite 只有一个写连接，16 并发下 session、审计、幂等记录
串行排队。并发越高，P50 越不可靠，吞吐与 P95 才是可复现的信号（代码路径见
`internal/api/handlers.go` 的 `handleCreateSession`）。

> 绝对吞吐对主机 I/O 很敏感：P8 在不同时段曾测得 baseline 4561.7 / current 1055.8
> creates/s。P11 的同轮交替数据（1014.7 vs 562.2）更适合判断相对成本。10 轮中
> current 有一轮遇到主机停顿（42.7 creates/s），baseline 有一轮偏高（1810.1）；
> 中位数不受单轮影响。

current 自身加唯一 `Idempotency-Key` 的额外成本（同轮交替，10 轮）：

| 配置 | creates/s P50（min–max） | create P50 | create P95 |
|---|---:|---:|---:|
| 无 Idempotency-Key | 560.2（43.5–994.7） | 17.90 ms | 63.31 ms |
| 唯一 Idempotency-Key | 387.6（47.9–921.1） | 29.61 ms | 78.10 ms |
| 变化 | **-30.8%** | **+65.4%** | +23.4% |

两条路径各有一轮主机停顿；其余轮次分别在 365–995 / 413–921 creates/s。唯一 key 多一次
`idempotency_keys` 查询和插入，在 SQLite 单写连接下把吞吐进一步压低约三成、P50 抬高约
六成。调用方如果对每个 create 都带 key，这是固定开销。

### 7.3 并发幂等：同一 key 会创建多个会话

| 场景 | 请求数 | 201 | 409 | 不同响应 session id | DB 中 session 数（中位，范围） | 重复 session 数（中位，范围） | 请求 P50 |
|---|---:|---:|---:|---:|---:|---:|---:|
| same key / same body，8 并发 | 8 | 8 | 0 | 1 | 8（2–8） | **7（1–7）** | 17.13 ms |
| same key / same body，32 并发 | 32 | 32 | 0 | 1 | 28（1–32） | **27（0–31）** | 38.96 ms |
| same key / same body，64 并发 | 64 | 64 | 0 | 1 | 2（1–55） | **1（0–54）** | 30.95 ms |
| same key / different body，32 并发 | 32 | 1 | 31 | 1 | 9（1–31） | **8（0–30）** | 13.04 ms |

10 轮逐轮落库数（可直接看出不确定性）：

```text
same 8  concurrency: 8  8  8  8  5  8  6  8  8  2
same 32 concurrency: 30 28 28 32 4  27 2  32 1  32
same 64 concurrency: 55 21 27 1  1  32 3  1  1  1
diff 32 concurrency: 4  25 31 4  3  17 1  1  21 14
```

结论：

- **响应看起来是幂等的，副作用不是。** same body 时所有请求都拿到同一个 session id
  和 201，但数据库里可能落了 1–55 个会话；diff body 时正确返回 1×201 + 31×409，
  但输家中已经执行 handler 的请求仍会把会话留在库里（10 轮中位 9 个，最坏 31 个）。
- 这是**正确性缺陷**，不是单纯的性能问题。重试风暴、双发客户端或代理重放会放大
  重复会话、审计记录与用量统计；而调用方从响应上完全看不出来。
- 根因是 `internal/api/idempotency.go` 的 check-then-act 不是原子操作：请求先 `Get`，
  未命中就执行 handler，最后才 `Put`。并发请求都可能在 `Get` 时未命中，各自创建
  session 并写审计；`Put` 只有一个赢家，输家回放/返回 409，但已发生的副作用不会回滚。
- 结果取决于调度：32 并发中位落 28 个，64 并发中位只落 2 个（10 轮中有 6 轮只落 1 个），
  但最坏一轮 64 请求落 55 个。不能用“通常只落一个”来掩盖竞态。
- **P12 已修复**：按 key 做进程内互斥（`internal/api/idempotency.go` 的 `keyGate`），
  取得 key 的独占权后再 `Get` → 执行 handler → `Put`；另加确定性复现测试和 32 并发
  真实 create 测试。P12 复测所有幂等场景的 `duplicate_sessions` 均为 0，见 §8。
  多进程部署仍需要数据库级预留或唯一约束。
- **P17 已替换 P12 的 keyGate**：进程内单飞 + `idempotency_keys` pending 预留，
  多进程共享 SQLite 时也只执行一次 handler；同 key 并发 P50 进一步下降，见 §8.1。

### 7.4 复现

```bash
# 单独跑 create / idempotency 套件（含 10 轮交替的 no-key vs unique-key）
TRIALS=10 OUT=/tmp/opencode/p11-bench-results bench/idempotency/run.sh

# 手工跑一个并发幂等场景
bench-regression -bin ./agent-runtime -mode idem -sessions 32 -concurrency 32 \
  -idem-mode same -cap-mode ga -max-concurrent-sessions 64 \
  -per-client-sessions 0 -per-client-requests 0 -trials 10 \
  -json-out /tmp/idem-same-32.json
```

---

## 8. P12：并发幂等修复（2026-12-12）

修复点在 `internal/api/idempotency.go`：

- `Server.idemGates`（`keyGate`）按 `Idempotency-Key` 串行化 in-flight 请求；
- 第一个请求完成 `Get` → handler → `Put` 后才释放 key，后续请求再 `Get` 时直接回放
  第一个响应（或按不同 body 返回 409）；
- gate 用引用计数，最后一个等待者离开时删除 key，避免 map 随历史 key 无限增长；
- 等待期间响应 `ctx` 取消，不把已断开的请求继续排进 handler。

测试：

- `internal/api/idempotency_concurrency_test.go`：用阻塞式 fake store 让两个请求都
  在 `Get` 处观察到 miss。修复前 handler 执行 2 次、只剩 1 条响应记录；修复后
  handler 执行 1 次，第二个请求回放同一 body。
- `internal/api/idempotency_integration_test.go`：32 个并发真实
  `POST /v1/sessions` 共享一个 key，断言 201、同一个 session id，且按 title 统计
  只有 1 个 session。

复测（`TRIALS=10 bench/idempotency/run.sh`，同一套 harness）：

| 场景 | 请求数 | 201 | 409 | 不同响应 id | DB 中 session 数 | 重复 session 数 | 请求 P50 |
|---|---:|---:|---:|---:|---:|---:|---:|
| same key / same body，8 并发 | 8 | 8 | 0 | 1 | 1（1–1） | **0（0–0）** | 1.58 ms |
| same key / same body，32 并发 | 32 | 32 | 0 | 1 | 1（1–1） | **0（0–0）** | 4.92 ms |
| same key / same body，64 并发 | 64 | 64 | 0 | 1 | 1（1–1） | **0（0–0）** | 10.08 ms |
| same key / different body，32 并发 | 32 | 1 | 31 | 1 | 1（1–1） | **0（0–0）** | 5.14 ms |

10 轮中每个场景的 `sessions_in_db` 和 `duplicate_sessions` 的 min/max 都是 1/0。
同 key 请求现在被串行化，P50 随并发数增长（1.58 → 4.92 → 10.08 ms），这是正确性
要求的代价；不同 key 的 create 不受这把锁影响。

已知边界：`keyGate` 只覆盖单个 server 进程。多个 `agent-runtime serve` 进程共享同一
SQLite 文件时，仍需要数据库级占位（例如先 `INSERT` 一个 pending key）或唯一约束。
当前支持的部署是每个 data dir 一个 serve 进程，因此本修复覆盖产品路径。

### 8.1 P17：单飞 + 数据库预留（2026-12-12）

P17 删除 `keyGate`，把并发幂等拆成两层：

1. **进程内单飞**：`Server.idemFlights` 以 `Idempotency-Key + method + path + body
   hash` 为 flight key。完全相同的 in-flight 请求只执行一次 handler，其余请求等待
   并复用同一个结果；不同 body 不合并，直接进入下一层。
2. **数据库预留**：`idempotency_keys` 新增 `state`（`pending` / `complete`）。
   `ReserveIdempotency` 用主键唯一约束原子插入 pending 行；冲突者轮询读取，赢家
   执行 handler 后 `CompleteIdempotency` 填入首个响应。过期行由同一条
   `INSERT ... ON CONFLICT DO UPDATE ... WHERE expires_at <= now` 原子替换，避免两个
   进程同时删除过期行后互相覆盖。handler 返回 5xx 时 `ReleaseIdempotency` 只删除
   自己的 pending 预留，让重试可以重新执行。

因此多进程共享同一 SQLite 文件时，也只有一个 handler 能拿到 pending 预留；其他
进程等待后回放同一响应。不同 body 的请求读到 pending/complete 的 request hash
不一致时立即返回 409 `idempotency_conflict`，不会执行第二个 handler。

测试：

- `internal/api/idempotency_concurrency_test.go`：同 key 同 body 16 并发只执行一次
  handler；同 key 不同 body 16 并发得到 1×201 + 15×409；两个独立 `store.Open`
  连接（模拟两个 server 进程）共享同一 DB，32 并发仍只执行一次 handler。
- `internal/api/idempotency_integration_test.go`：新增 32 并发、同 key 不同 body 的
  真实 `POST /v1/sessions`，断言 1×201 + 31×409，且按 title 前缀统计只落 1 个 session。
- `internal/store/idempotency_test.go`：覆盖 pending → complete、过期行替换、以及
  release 只能删除自己的预留。

10 轮 `TRIALS=10 bench/idempotency/run.sh` 复测（同一套 harness）：

| 场景 | 请求数 | 201 | 409 | 不同响应 id | DB 中 session 数 | 重复 session 数 | 请求 P50（P12 → P17） | 变化 |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| same key / same body，8 并发 | 8 | 8 | 0 | 1 | 1（1–1） | **0（0–0）** | 1.58 → **1.05 ms** | -34% |
| same key / same body，32 并发 | 32 | 32 | 0 | 1 | 1（1–1） | **0（0–0）** | 4.92 → **3.39 ms** | -31% |
| same key / same body，64 并发 | 64 | 64 | 0 | 1 | 1（1–1） | **0（0–0）** | 10.08 → **5.51 ms** | -45% |
| same key / different body，32 并发 | 32 | 1 | 31 | 1 | 1（1–1） | **0（0–0）** | 5.14 → **4.47 ms** | -13% |

所有 10 轮中每个场景的 `sessions_in_db` 和 `duplicate_sessions` 的 min/max 都是 1/0。
直接用 `bench-regression -mode=idem` 复跑 32 并发，same body P50=3.58 ms、diff body
P50=4.05 ms，与上表一致。

P50 仍随并发数缓慢上升，但不再是 P12 的按 key 串行等待：handler 和 session 创建只
发生一次，单飞 follower 也不再逐条写 `idempotency.replay` 审计；剩余增长主要来自
每个请求仍会同步写一条 `api.request` 审计（SQLite 单写连接）。换句话说，曲线反映
的是审计吞吐，而不是幂等串行化。多进程部署的正确性由 pending 预留保证，进程内单飞
只是把同进程的重复等待收敛成一次。

---

## 9. P13：create 路径 CPU/内存剖析（2026-12-12）

> 分支 `p13-perf-profile` · 分析基线 `origin/main` `51a4435`（v0.7.0），
> 已 rebase 到 `93bb465`（差异只在幂等实现与文档，未触及审计代码）
> **只做剖析与一处低风险微优化；不改 HTTP 语义、不改数据库 schema。**

### 9.1 方法

引入三个 Go benchmark，直接复用生产代码栈（真实 `store` + `session.Manager` +
`audit.Logger`，API 层走 `httptest`）：

| benchmark | 覆盖路径 |
|---|---|
| `BenchmarkManagerCreate` | `id.New` → metadata marshal → `sessions` INSERT |
| `BenchmarkLoggerEmit` | 规范化 JSON + redaction → 链头读取 → `audit_events` INSERT |
| `BenchmarkAPICreateSession` | HTTP 解码 → 鉴权 → middleware → manager → 2 条审计 → 响应编码 |
| `BenchmarkAPICreateSessionIdempotent` | 同上，另加唯一 `Idempotency-Key` 的 Get/Put |
| `BenchmarkAPICreateSessionParallel` | 并发调用方下的同一路径（暴露 SQLite 单连接排队） |

```bash
export PATH=/usr/local/go/bin:$PATH
go test -run '^$' -bench . -benchmem ./internal/audit ./internal/session ./internal/api
go test -run '^$' -bench '^BenchmarkAPICreateSession$' -benchtime=2s \
  -cpuprofile=/tmp/p13-api-cpu.out -memprofile=/tmp/p13-api-mem.out ./internal/api
go tool pprof -top -nodecount=25 /tmp/p13-api-cpu.out
```

环境同 §2（共享开发机、`go1.23.1`、`modernc.org/sqlite`、单写连接）。所有数字都是
**同一份代码、同一台主机、同一天**的前后对照；基线/优化版本各跑 3 次取中位数，
另用逐轮交替（stash / pop）消除时间漂移。

### 9.2 CPU 热点

`BenchmarkAPICreateSession` 的 CPU profile（3.57 s 采样）：

| flat% | cum% | 节点 |
|---:|---:|---|
| 19.6% | 19.6% | `internal/runtime/syscall.Syscall6` |
| 3.9% | 3.9% | `sync.(*Mutex).Lock` |
| 2.8% | — | `modernc.org/sqlite/lib._walChecksumBytes` |
| 3.4% | **27.2%** | `modernc.org/sqlite/lib._sqlite3VdbeExec` |
| 2.5% | — | `modernc.org/libc.Xmemcpy` |

结论与 P11 §7.2 一致：**create 的时间几乎全在 SQLite 写入**（纯 Go 实现把 WAL
校验、页拷贝、文件 syscall 都算在进程内），HTTP/JSON 层不是瓶颈。

单次 create 的写事务序列（`cap-mode=ga`、无幂等 key）是：

1. `sessions` 1 条 INSERT；
2. `api.request` 审计：**1 次 `LastAuditEvent` SELECT + 1 条 INSERT**；
3. `session.create` 审计：**1 次 `LastAuditEvent` SELECT + 1 条 INSERT**。

在 `SetMaxOpenConns(1)` 下，每个 SELECT 都和 INSERT 一样占用唯一的写连接。哈希链的
头信息本质上只取决于本进程最后一次 `Emit`，所以每次 `Emit` 都回查数据库是冗余的。

### 9.3 改动

`internal/audit/audit.go`：`LoggerImpl` 缓存链头。

- 首次 `Emit` 仍从 `LastAuditEvent` 读取链头（覆盖进程重启、已有审计库）；
- 成功追加后把新 hash 写入缓存；
- 追加失败时丢弃缓存，下次重新读取，避免在“可能已提交”的模糊状态下继续接链。

```go
prev := l.lastHash
if !l.lastLoaded { prev = /* LastAuditEvent, 首次加载 */ }
...
if err := l.store.AppendAuditEvent(...); err != nil {
    l.lastLoaded = false
    return err
}
l.lastHash = hash
```

**不变量**：每个 SQLite 数据库只有一个审计写入者（一个进程、一个 `LoggerImpl`）。
这本来就是既有约束——原来的 `LastAuditEvent` → `AppendAuditEvent` 也不是原子的，
两个进程同时写同一库同样会把链写岔。当前部署模型（每个 data dir 一个
`agent-runtime serve`）满足该约束。

### 9.4 微基准（前后对照）

`internal/audit`，`-benchtime=10000x -count=3`，括号内为 3 次范围：

| benchmark | before（`51a4435`） | after | 变化 |
|---|---:|---:|---:|
| `BenchmarkLoggerEmit` | 445 µs/op（446–807） | 422 µs/op（418–593） | 延迟在噪声内 |
|  | 5,136 B/op · 141 allocs/op | **2,613 B/op · 50 allocs/op** | **-49% 字节 · -64% 分配** |

`internal/api`，`-benchtime=800x`，逐轮交替各 2 次：

| benchmark | before | after | 变化 |
|---|---:|---:|---:|
| `BenchmarkAPICreateSession` | 1.37 / 3.63 ms | 1.22 / 1.23 ms | 延迟噪声大，方向向下 |
|  | 27.3 KB · 495 allocs | **21.1–21.9 KB · 308 allocs** | **-21% 字节 · -38% 分配** |
| `BenchmarkAPICreateSessionParallel` | 1.27–1.31 ms · 31.7 KB · 503 allocs | 1.22–2.32 ms · 25.2–27.5 KB · **315 allocs** | 延迟受 WAL checkpoint 影响呈双峰 |

分配下降是稳定可复现的信号（去掉两次 SELECT 的结果集扫描与 `AuditEventRow`
构造）；延迟提升在这台共享主机上无法与噪声区分。

### 9.5 端到端（HTTP）对照

同一 `bench/regression/run.sh`、`TRIALS=3`、改动前后各跑一次（create-64，16 并发）：

| 指标 | before | after |
|---|---:|---:|
| create P50 | 3.69 ms | 3.78 ms |
| create P95 | 51.22 ms | 50.99 ms |
| throughput P50 | 986.9 creates/s | 957.8 creates/s |

**端到端没有可测变化**（±3%，在 §2 的噪声范围内）。这与 §7.2 的结论一致：create
的长尾由“每请求 1 次 session INSERT + 2 次审计 INSERT 在单连接上串行”决定，链头
SELECT 只占其中很小一部分。stream-1/8/32 的数字同样落在 P8/P11 的历史区间内，
本次改动不触及流式路径。

因此本项**不宣称修复了 P11 记录的 create 回归**。要把 create 拉回 v0.4.0 水平，
需要减少写事务数量（例如审计批量提交/异步落盘）或把审计放到独立连接，两者都会
改变一致性语义，应作为独立工作项评估。

### 9.6 复现

```bash
export PATH=/usr/local/go/bin:$PATH
go test -run '^$' -bench . -benchmem ./internal/audit ./internal/session ./internal/api
TRIALS=3 OUT=/tmp/opencode/p13-bench bench/regression/run.sh
```

benchmark 文件：`internal/audit/bench_test.go`、`internal/session/bench_test.go`、
`internal/api/bench_test.go`。

---

## 10. P18：v0.8.0 发布后 5 轮复测（2026-12-12）

> 分支 `p18-obs-bench-iter`（从 `origin/main` `4e02fb6` 新建）· 被测代码为 v0.8.0
> `4e02fb6` 加上 P18 的 trace 关联改动 · 对照 baseline 仍为 v0.4.0 `d1559c0` ·
> `TRIALS=5`，baseline/current 逐轮交替。
> 压测中 tracing 未启用；新增的 trace 关联逻辑在 `tracing.Enabled()==false` 时直接
> 返回，不改变热路径行为。

### 10.1 结果

同一份 `bench/regression/run.sh`，5 轮中位数：

| 场景 | 指标 | baseline v0.4.0 | current v0.8.0 | 变化 |
|---|---|---:|---:|---:|
| create-64 | create P50 | 14.26 ms | 17.97 ms | +26.0% |
| create-64 | create P95 | 20.51 ms | 61.41 ms | +199.5% |
| create-64 | 吞吐 P50 | 1106.1 creates/s | 564.8 creates/s | -48.9% |
| stream-1 | TTFT P50 / P95 | 18.24 / 18.24 ms | 19.65 / 19.65 ms | +7.7% |
| stream-1 | turn P50 / P95 | 63.36 / 63.36 ms | 66.39 / 66.39 ms | +4.8% |
| stream-1 | 吞吐 P50 | 15.8 turns/s | 15.0 turns/s | -4.6% |
| stream-8 | TTFT P50 / P95 | 43.50 / 48.90 ms | 52.02 / 54.46 ms | +19.6% / +11.4% |
| stream-8 | turn P50 / P95 | 97.67 / 101.46 ms | 107.99 / 112.29 ms | +10.6% / +10.7% |
| stream-8 | 吞吐 P50 | 78.5 turns/s | 70.7 turns/s | -9.8% |
| stream-32 | TTFT P50 / P95 | 182.81 / 205.70 ms | 146.96 / 182.08 ms | -19.6% / -11.5% |
| stream-32 | turn P50 / P95 | 231.02 / 258.53 ms | 241.34 / 271.48 ms | +4.5% / +5.0% |
| stream-32 | 吞吐 P50 | 123.1 turns/s | 116.7 turns/s | -5.1% |

P7 shipped default（单客户端、全局 8、每客户端 4 sessions / 16 requests），current 5 轮中位数：

| 指标 | 值 |
|---|---:|
| TTFT P50 / P95 | 79.89 / 121.53 ms |
| turn P50 / P95 | 132.00 / 172.71 ms |
| 吞吐 P50 | 46.2 turns/s |
| errors | 0 |

轮间范围（每轮先算分位数，再对 5 轮取中位数）：

| 场景 | 指标 | baseline 5 轮范围 | current 5 轮范围 |
|---|---|---:|---:|
| create-64 | create P50 | 3.74–16.01 ms | 16.04–19.20 ms |
| create-64 | create P95 | 4.91–21.09 ms | 55.10–62.25 ms |
| create-64 | 吞吐 P50 | 1080.5–3923.8 creates/s | 533.0–618.8 creates/s |
| stream-1 | TTFT P50 | 12.13–18.93 ms | 18.52–20.06 ms |
| stream-8 | TTFT P50 | 41.74–46.49 ms | 42.23–56.07 ms |
| stream-8 | 吞吐 P50 | 75.1–81.3 turns/s | 66.8–77.2 turns/s |
| stream-32 | TTFT P50 | 51.45–200.39 ms | 106.10–177.41 ms |
| stream-32 | 吞吐 P50 | 117.3–152.3 turns/s | 99.8–155.5 turns/s |

### 10.2 结论

- **create 相对 v0.4.0 的回归仍在**：current 每次 create 都写 `api.request` 与
  `session.create` 两条哈希链审计，而 v0.4.0 的 create handler 不写审计；SQLite 单写
  连接下 P95 被推到约 61 ms，吞吐约为 baseline 的一半。相对 P8/P11/P13 的历史区间
  （P95 约 50–66 ms、吞吐约 560–1060 creates/s）没有新的恶化。
- **stream-1 与 stream-32 在噪声内**：stream-1 TTFT +7.7%（约 1.4 ms），stream-32
  TTFT 反而下降约 20%、吞吐 -5.1%；与 §2 所述共享主机 20–50% 的分钟级波动相比，
  不能判定为发布引入的回归。
- **stream-8 的 TTFT 中位数偏高约 8.5 ms（+19.6%）**，但 P95 只 +11.4%，且 baseline/current
  的轮间范围有重叠（baseline 41.7–46.5 ms，current 42.2–56.1 ms）。这与此前 P13 的
  判断一致：8 并发处于调度与 SQLite 写入的混合区间，单次复测不足以区分噪声与真实变化。
- 本轮**不宣称修复 create 回归**；若要拉回 v0.4.0 水平，需要减少写事务或异步审计，
  属于独立工作项（同 §9.5）。

### 10.3 复现

```bash
export PATH=/usr/local/go/bin:$PATH
TRIALS=5 OUT=/tmp/opencode/p18-bench bench/regression/run.sh
```

原始每轮 JSON/log 与 `summary.md` 位于 `OUT`；文档表格由 `summary.md` 与各轮
`metrics_median` 交叉核对得出。

---

## 11. P23：启动 / 吞吐 / 取消完整 profile（2026-12-13）

> 分支 `p23-perf-profile-iter`（从 `origin/main` `83a66b6` 新建）· 被测代码为
> `83a66b6` 加上本轮唯一的运行时改动（WAL autocheckpoint，见 §11.4）。
> 主机：12th Gen Intel i7-12700，Linux，ext4；测量期间根分区 **100% 使用、
> 剩余不足 1 GiB**，`fsync` 实测 40–976 ms，系统负载 5–9。共享主机因此呈明显的
> 快/慢双相；绝对数字不能与正常磁盘直接比较。本轮所有结论都来自同一轮内
> baseline/optimized **配对交替**测量，报告轮间中位数与配对比值。

### 11.1 方法

`bench/regression` 新增两种模式（仍是只依赖标准库的外部 HTTP 压测器）：

- `-mode startup`：从 `exec` 到 `/v1/healthz` 返回 200 记为 `startup_ms`；
  `SIGTERM` 到进程退出记为 `shutdown_ms`。默认每次新 data dir（fresh DB），
  `-reuse-dir` 复用同一 data dir（warm DB）。
- `-mode cancel`：mock provider 每 10 ms 输出一个 delta、共 120 个；等 session
  进入 `running` 后 `POST /v1/sessions/{id}/cancel`。`cancel_ms` 是请求本身耗时，
  `cancel_to_idle_ms` 是从发起 cancel 到 session 不再处于 `running` 的耗时
  （2 ms 轮询）。
- `-reuse-dir` 同时用于 startup 的 warm 场景。

其余场景沿用既有方法：create-64（64 个会话 / 16 并发，5 trials）、create-2000
（2000 个会话 / 16 并发，2 trials）、stream-1/8/32（每会话一个 turn，mock
provider 20 delta × 2 ms、首 delta 前 10 ms）。TTFT = submit → 第一个
`message.delta`，turn = submit → `turn.finished`。

轮次：startup 3 轮 × 10 trials；create-64 8 轮 × 5；create-2000 4 轮 × 2；
stream-1 3 轮 × 5；stream-8 8 轮 × 5；stream-32 4 轮 × 3；cancel 8 轮 × 10。
每轮内 baseline/optimized 相邻运行并交换先后顺序；表中数字是“每轮先对本轮
各 trial 取指标中位数，再对轮次取中位数”。

### 11.2 基线 profile 与最差 3 项

| 排名 | 场景 | 基线指标 |
|---:|---|---|
| 1 | create-2000 / create-64 | P95 54.9 / 49.7 ms；吞吐 766 / 1041 creates/s |
| 2 | stream-32 | TTFT P50 194.4 ms、turn P50 300.2 ms、吞吐 99.4 turns/s |
| 3 | fresh startup | P50 61.6 ms（warm 18.9 ms）；shutdown 21.9 ms |

作为对照，取消延迟是全场最好的一项：`cancel_ms` P50 0.68 ms，
`cancel_to_idle` P50 0.94 ms。

完整基线（轮间中位数）：

| 场景 | 指标 | baseline `83a66b6` |
|---|---|---:|
| startup fresh | startup P50 / shutdown P50 | 61.6 / 21.9 ms |
| startup warm | startup P50 / shutdown P50 | 18.9 / 11.6 ms |
| create-64 | create P50 / P95 | 3.74 / 49.71 ms |
| create-64 | 吞吐 P50 | 1041 creates/s |
| create-2000 | create P50 / P95 | 3.50 / 54.91 ms |
| create-2000 | 吞吐 P50 | 766 creates/s |
| stream-1 | TTFT / turn P50 | 19.78 / 66.98 ms |
| stream-8 | TTFT / turn P50 | 18.94 / 62.86 ms |
| stream-8 | 吞吐 P50 | 124.1 turns/s |
| stream-32 | TTFT / turn P50 | 194.41 / 300.22 ms |
| stream-32 | 吞吐 P50 | 99.4 turns/s |
| cancel | cancel / cancel_to_idle P50 | 0.68 / 0.94 ms |

> stream-1 的 TTFT/turn 包含 mock provider 固定的 10 ms 首延迟与 38 ms delta
> 间隔，服务端开销约 3 / 19 ms。stream-32 的退化不是 provider 变慢，而是
> 32 个 worker 的 claim/审计/消息写共享一个 SQLite 写连接。

### 11.3 根因

1. **WAL 自动 checkpoint 落在唯一的写连接上。** SQLite 默认
   `wal_autocheckpoint=1000` 页（约 4 MiB）。每写满 1000 页，SQLite 在**当前写
   连接**上执行 checkpoint：fsync WAL、把页拷回主库、再 fsync。create 每次请求
   有 3 个写事务（session INSERT + `api.request` 审计 + `session.create` 审计），
   stream 每个 turn 还有更多审计/消息写，所以突发流量会很快触发 checkpoint。
   在正常磁盘上这一停顿很小；本机根分区写满后单次 fsync 可达数百 ms，表现为
   P50/P95 双峰和偶发秒级尖刺。
2. **同一份代码在 tmpfs 上的对照**（create-64，16 并发，5 trials）：ext4
   P95 98.0 ms / 580 creates/s，tmpfs P95 4.95 ms / 4422 creates/s。HTTP/JSON
   与 Go 侧没有变化，差异全部来自落盘。
3. **fresh startup 的耗时拆解**（临时插桩，代表性一轮）：`config` 0.3 ms、
   `store.Open` 22–45 ms、`Migrate` 9.5 ms、token 0.06 ms、engine/API 0.3 ms、
   `listen` 0.08 ms；再叠加进程启动与 health 轮询。`store.Open` 在 fresh data dir
   上要创建主库、WAL/SHM 并完成 WAL 转换，`Migrate` 要执行 10 张表/索引的 DDL；
   两者都是文件系统与 DDL 解析成本，没有 HTTP 层热点。

### 11.4 改动

`internal/store/store.go`：把 `wal_autocheckpoint` 从默认 1000 页提高到 4096 页
（约 16 MiB）。不改 `journal_mode=WAL` / `synchronous=NORMAL` / 单写连接模型，
公开 API 与一致性语义不变；只改变 checkpoint 的频率。

取舍：checkpoint 次数约降为 1/4，交互式突发（几十到几百次写）通常完全不再触发
checkpoint；持续大量写入时仍会 checkpoint，但单次更大，因此**持续 create 的 P95
会变高**（见 §11.5）。WAL 上限从约 4 MiB 提到约 16 MiB，恢复时间仍远小于一次
正常启动。

### 11.5 前后对照

| 场景 | 指标 | baseline | optimized | 配对比值（轮间中位数） |
|---|---|---:|---:|---:|
| startup fresh | startup P50 | 61.63 ms | 62.41 ms | 0.98（噪声） |
| startup warm | startup P50 | 18.94 ms | 23.07 ms | 1.10（噪声，轮间 0.41–1.22） |
| create-64 | create P50 | 3.74 ms | 3.34 ms | **0.89** |
| create-64 | create P95 | 49.71 ms | 5.09 ms | **0.10** |
| create-64 | 吞吐 P50 | 1041 creates/s | 4597 creates/s | **4.45×** |
| create-2000 | create P50 | 3.50 ms | 3.07 ms | **0.88** |
| create-2000 | create P95 | 54.91 ms | 117.87 ms | **2.14×（变差）** |
| create-2000 | 吞吐 P50 | 766 creates/s | 1188 creates/s | **1.56×** |
| stream-1 | TTFT / turn P50 | 19.78 / 66.98 ms | 19.44 / 65.93 ms | 0.98 / 0.98 |
| stream-8 | TTFT / turn P50 | 18.94 / 62.86 ms | 18.66 / 62.31 ms | 0.99 / 1.00 |
| stream-8 | 吞吐 P50 | 124.1 turns/s | 125.5 turns/s | 1.01 |
| stream-32 | TTFT P50 | 194.41 ms | 146.91 ms | **0.77** |
| stream-32 | turn P50 | 300.22 ms | 203.85 ms | **0.69** |
| stream-32 | 吞吐 P50 | 99.4 turns/s | 134.3 turns/s | **1.32×** |
| cancel | cancel P50 | 0.68 ms | 0.67 ms | 0.99 |
| cancel | cancel_to_idle P50 | 0.94 ms | 0.92 ms | 0.98 |

解读：

- **create-64 是最大收益**：64 次 create 的 WAL 增量低于 4096 页，基线会撞上
  checkpoint、优化后不会；P95 从约 50 ms 降到约 5 ms，吞吐约 4.4 倍。P50 只降
  约 11%，说明收益主要在长尾。
- **stream-32 同步改善**：32 个会话的 claim/审计/消息写把 WAL 推过 1000 页，
  基线频繁 checkpoint；TTFT -23%、turn -31%、吞吐 +32%。
- **持续 create-2000 的 P95 变差**（约 55 → 118 ms）：4096 页的 checkpoint 更少
  但更大，单次停顿更长。P50 与吞吐仍是净收益（吞吐 1.56×，配对轮次 1.0–2.1×），
  且另一次测量中基线出现过 1.5 s 级尖刺。若未来以批量创建为主，应改用异步/
  后台 checkpoint，而不是继续调大阈值。
- **stream-1/8、cancel、startup 在噪声内**，没有回退；取消延迟仍在亚毫秒级。

### 11.6 未采纳的改动

- **把待执行迁移合并到一个事务**（3 次提交 → 1 次）：store 级探针显示
  `Migrate` 9.1 ms vs 9.2 ms，端到端 fresh startup 也在噪声内；同时会把
  “每个迁移一个事务”的既有失败语义改成整批原子，收益不足，未保留。
- **`cache_size(-8000)`（2 MiB → 8 MiB）**：stream-32 TTFT 配对中位数 -6%、
  吞吐 +5%，create 无变化，落在本机噪声内，且增加常驻内存；未保留。
- **减少每请求审计写事务 / 后台 checkpoint**：这是把 create 拉回 v0.4.0 水平
  （§10.2）的正解，但会改动一致性/生命周期语义，属于独立工作项。

### 11.7 复现

```bash
export PATH=/usr/local/go/bin:$PATH
go build -o /tmp/opencode/p23-bin/agent-runtime ./cmd/agent-runtime
go build -o /tmp/opencode/p23-bin/bench-regression ./bench/regression

# startup（fresh / warm）
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode startup -trials 10 -cap-mode ga -max-concurrent-sessions 8 \
  -per-client-sessions 0 -per-client-requests 0
# 先跑一次上面的命令（或任意 startup 测量）让 data dir 落库，再测 warm：
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode startup -trials 10 -reuse-dir /tmp/opencode/p23-warm \
  -cap-mode ga -max-concurrent-sessions 8 \
  -per-client-sessions 0 -per-client-requests 0

# 吞吐
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode create -sessions 64 -concurrency 16 -trials 5 \
  -cap-mode ga -max-concurrent-sessions 64 \
  -per-client-sessions 0 -per-client-requests 0
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode create -sessions 2000 -concurrency 16 -trials 2 \
  -cap-mode ga -max-concurrent-sessions 2000 \
  -per-client-sessions 0 -per-client-requests 0
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode stream -sessions 32 -trials 3 \
  -cap-mode ga -max-concurrent-sessions 32 \
  -per-client-sessions 0 -per-client-requests 0

# 取消
/tmp/opencode/p23-bin/bench-regression -bin /tmp/opencode/p23-bin/agent-runtime \
  -mode cancel -trials 10 -deltas 120 -delay-ms 10 -first-delay-ms 10 \
  -cap-mode ga -max-concurrent-sessions 8 \
  -per-client-sessions 0 -per-client-requests 0

# store 基线微基准（fresh / warm open + migrate）
go test -run '^$' -bench 'Benchmark(Fresh|Warm)OpenMigrate' -benchtime 10x ./internal/store
```

对照测量时，分别用 `origin/main` 与改动后的源码构建两个二进制，按轮次交替
运行并将 `-json-out` 的 `metrics_median` 按轮取中位数。

---

## 12. P28：P24–P27 合入后的健康磁盘复测（2026-12-13）

> 分支 `p16-parallel`（从 `origin/main` `74b4226` 新建，已含 P23 WAL 调优与
> P24–P27）。主机：20 vCPU、go1.23.1；测量期间 1 分钟负载约 2–12，根分区
> 96% 使用（剩余约 9.8 GiB）。共享主机仍有明显噪声，绝对值只作回归信号。
>
> 目的：确认 P24–P27（独立构建、契约测试、文档同步）没有引入新的时间型回退，
> 并在相对健康的磁盘上刷新一组与 v0.4.0 的对照数字。
>
> 方法：沿用 `bench/regression` 与 `BASELINE_REF=d1559c0`；每个场景 3 轮，
> **每轮 5 trials**，baseline/current 相邻交替。表中数字为“每轮先取 5 个 trial
> 的中位数，再对 3 轮取中位数”。所有场景 `errors=0`。

### 12.1 结果

| 场景 | 指标 | baseline `d1559c0` | current `74b4226` | Δ |
|---|---|---:|---:|---:|
| create-64 | create P50 / P95 (ms) | 3.81 / 7.83 | 5.65 / 12.39 | +48.3% / +58.2% |
| create-64 | 吞吐 P50 (creates/s) | 3030.8 | 2512.4 | -17.1% |
| stream-1 | TTFT P50 (ms) | 12.96 | 13.13 | +1.3% |
| stream-1 | turn P50 (ms) | 55.90 | 55.90 | 0.0% |
| stream-1 | 吞吐 P50 (turns/s) | 17.9 | 17.9 | 0.0% |
| stream-8 | TTFT P50 / P95 (ms) | 24.36 / 26.00 | 25.00 / 26.86 | +2.6% / +3.3% |
| stream-8 | turn P50 / P95 (ms) | 72.45 / 74.35 | 77.83 / 79.10 | +7.4% / +6.4% |
| stream-8 | 吞吐 P50 (turns/s) | 107.4 | 100.8 | -6.2% |
| stream-32 | TTFT P50 / P95 (ms) | 73.89 / 121.64 | 69.57 / 86.24 | -5.8% / -29.1% |
| stream-32 | turn P50 / P95 (ms) | 134.70 / 178.66 | 125.95 / 143.36 | -6.5% / -19.8% |
| stream-32 | 吞吐 P50 (turns/s) | 173.9 | 219.8 | +26.4% |

P7 默认策略下的单客户端表现（current，global cap 8、per-client 4 sessions /
16 requests）：

| 指标 | 值 |
|---|---:|
| TTFT P50 / P95 (ms) | 45.32 / 74.38 |
| turn P50 / P95 (ms) | 87.96 / 117.85 |
| 吞吐 P50 (turns/s) | 67.8 |
| errors | 0 |

### 12.2 解读

- **create-64 相对 v0.4.0 仍有审计成本**：current 每次 create 有 3 个写事务
  （session INSERT、`api.request`、`session.create`），v0.4.0 的 create handler
  不写审计。因 WAL 调优已生效，P95 约 12 ms，远低于 §0 记录的约 49 ms；
  吞吐约为 v0.4.0 的 0.83×。
- **stream-1 与 baseline 持平**（TTFT +1.3%、turn 0%）。TTFT 含 mock provider
  固定的 10 ms 首延迟，服务端开销约 3 ms。
- **stream-8 在噪声内**：TTFT +2.6%、turn +7.4%、吞吐 -6.2%；逐轮 TTFT P50 范围
  baseline 19.9–33.8 ms、current 22.1–32.1 ms，区间重叠明显。
- **stream-32 仍明显好于 v0.4.0**：TTFT P95 -29%、turn P95 -20%、吞吐 +26%，
  与 P23 降低 checkpoint 频率的结论一致；本轮 32 worker 的绝对负载高于 P23，
  但配对方向稳定。
- 本轮未复测 startup / cancel / create-2000；它们沿用 §11 的 P23 结论。

### 12.3 复现

```bash
export PATH=/usr/local/go/bin:$PATH
# 快速信号（3 轮 × 1 trial，run.sh 默认每轮单 trial）
TRIALS=3 OUT=/tmp/p16-bench ./bench/regression/run.sh

# 本节数字（3 轮 × 5 trials）：复用 run.sh 构建的同一对二进制，
# 对每个场景执行其 run_round 命令并把 -trials 设为 5，例如 stream-1：
OUT=/tmp/p16-bench
"$OUT/bench-regression" -bin "$OUT/agent-runtime-baseline" -trials 5 \
  -deltas 20 -delay-ms 2 -first-delay-ms 10 \
  -json-out "$OUT/baseline/stream-1-r1.json" -mode=stream -sessions=1
# current 追加 -cap-mode=ga -max-concurrent-sessions=8 \
#   -per-client-sessions=0 -per-client-requests=0；
# 重复 r1..r3 后用 merge.py / summarize.py 汇总。
```

---

## 13. P29：P27/P28 合入后的 3×5 复测（2026-12-13）

> 分支 `p29-perf-bench`（从 `origin/main` `cd5745f` 新建，已含 P27/P28 契约
> 测试与文档）。主机：20 vCPU、go1.23.1；测量窗口 `load average` 约 7–14，
> 根分区 98% 使用（剩余约 4.6 GiB）。共享主机噪声仍大，绝对值只作回归信号。
>
> 目的：刷新 P27/P28 合入后的主对照，并检查相对上一轮 §12（`74b4226`）是否
> 有 **>10%** 的时间型回归。
>
> 方法：`TRIALS=3 TRIALS_PER_ROUND=5 bench/regression/run.sh`；每轮 5 个
> fresh-process trials，baseline/current 相邻交替。表中数字为“每轮先取 5 个
> trial 的中位数，再对 3 轮取中位数”。所有场景 `errors=0`。

### 13.1 主对照

| 场景 | 指标 | baseline `d1559c0` | current `cd5745f` | Δ vs baseline | Δ vs 上轮 `74b4226` |
|---|---|---:|---:|---:|---:|
| create-64 | create P50 / P95 (ms) | 3.25 / 5.80 | 4.08 / 6.98 | +25.6% / +20.3% | -27.7% / -43.7% |
| create-64 | 吞吐 P50 (creates/s) | 4418.2 | 3502.1 | -20.7% | +39.4% |
| stream-1 | TTFT P50 / P95 (ms) | 13.14 / 13.14 | 13.38 / 13.38 | +1.9% / +1.9% | +1.9% / +1.9% |
| stream-1 | turn P50 / P95 (ms) | 57.31 / 57.31 | 57.80 / 57.80 | +0.9% / +0.9% | +3.4% / +3.4% |
| stream-1 | 吞吐 P50 (turns/s) | 17.4 | 17.3 | -0.8% | -3.4% |
| stream-8 | TTFT P50 / P95 (ms) | 18.66 / 20.43 | 20.68 / 21.65 | +10.8% / +6.0% | -17.3% / -19.4% |
| stream-8 | turn P50 / P95 (ms) | 66.01 / 68.01 | 69.22 / 70.35 | +4.9% / +3.4% | -11.1% / -11.1% |
| stream-8 | 吞吐 P50 (turns/s) | 117.3 | 113.3 | -3.4% | +12.4% |
| stream-32 | TTFT P50 / P95 (ms) | 54.71 / 194.35 | 52.57 / 69.85 | -3.9% / -64.1% | -24.4% / -19.0% |
| stream-32 | turn P50 / P95 (ms) | 177.17 / 247.29 | 109.07 / 130.12 | -38.4% / -47.4% | -13.4% / -9.2% |
| stream-32 | 吞吐 P50 (turns/s) | 129.2 | 243.8 | +88.7% | +10.9% |

### 13.2 默认配额（单客户端）

`stream-8-shipped-default` 使用全局 cap 8、每客户端 4 sessions / 16 requests。
完整 3×5 run 的末尾块为：

| 指标 | P28 `74b4226` | P29 完整 run | Δ vs P28 |
|---|---:|---:|---:|
| TTFT P50 / P95 (ms) | 45.32 / 74.38 | 56.76 / 87.70 | +25.2% / +17.9% |
| turn P50 / P95 (ms) | 87.96 / 117.85 | 101.47 / 132.95 | +15.4% / +12.8% |
| 吞吐 P50 (turns/s) | 67.8 | 60.1 | -11.4% |

这是本轮唯一超过 10% 的“相对上轮”变化。定位结论与受控复测见下节。

### 13.3 >10% 回归定位：默认配额块是测量漂移，不是代码回归

先确认代码面：`git diff 74b4226..cd5745f` 对非测试源码没有运行时改动
（仅 `README.md`、`CHANGELOG.md`、`docs/` 和 `internal/api/contract_p28_test.go`）。
随后用 §12 的 `74b4226` 二进制与本次 `cd5745f` 二进制做同配置、3 轮 × 5 trials
的交替 A/B（只跑 shipped-default）：

| 二进制 | TTFT P50 / P95 (ms) | turn P50 / P95 (ms) | 吞吐 P50 (turns/s) |
|---|---:|---:|---:|
| P28 `74b4226` | 46.99 / 76.46 | 90.93 / 120.47 | 66.35 |
| P29 `cd5745f` | 47.01 / 76.80 | 90.59 / 120.81 | 66.13 |
| Δ | +0.0% / +0.4% | -0.4% / +0.3% | -0.3% |

两个二进制在受控 A/B 中一致；相对 P28 文档值（45.32 / 74.38）也只差约
+3.7% / +3.3%，在共享主机噪声内。因此完整 run 的 shipped-default 块
（56.76 / 87.70）是测量窗口的漂移，不应触发运行时改动。

**修复建议（按优先级）**：

1. **不改运行时**：本轮没有证据表明默认配额路径退化；不要用完整 run 末尾的
   shipped-default 单块触发代码修改。
2. **压测流程**：shipped-default 只有 current、没有 baseline 交错，最容易受
   时间漂移影响。建议后续让它与固定参考二进制交替，或在主套件前后各跑一次
   取中位数；若隔离复测与交错 A/B 相差 >10%，自动标记为需重跑。
3. **可观测性**：在 `bench/regression` 的 JSON/log 中记录每个 block 的起止时间
   与 `load average`，便于下次直接区分“真实回归”和“共享主机突发”。
4. **create-64 的基线差异**：相对 v0.4.0 仍有 +25.6% P50 / +20.3% P95、
   吞吐 -20.7%，这是每次 create 多写审计事件的既有端点成本；相对上轮已改善
   27.7% / 43.7%，继续在文档中按“功能成本”记录即可。
5. 若未来 A/B 仍能稳定复现默认配额退化，再 profile `internal/api` 的准入、
   每客户端配额和 SSE 首包路径；当前不需要改代码。

### 13.4 复现

```bash
export PATH=/usr/local/go/bin:$PATH
# 3 轮 × 每轮 5 trials（本轮新增 TRIALS_PER_ROUND）
TRIALS=3 TRIALS_PER_ROUND=5 OUT=/tmp/opencode/p29-bench \
  ./bench/regression/run.sh

# 仅复测 shipped-default；旧/新二进制交替，各 3 轮 × 5 trials
OUT=/tmp/opencode/p29-bench
"$OUT/bench-regression" -bin /path/to/p28-binary -trials 5 \
  -deltas 20 -delay-ms 2 -first-delay-ms 10 \
  -mode=stream -sessions=8 -cap-mode=ga -max-concurrent-sessions=8 \
  -per-client-sessions=4 -per-client-requests=16 \
  -json-out "$OUT/ab/old-r1.json"
# 对 current 二进制与 r2/r3 重复，再用 merge.py / summarize.py 汇总。
```

---

## 14. P29b：store/tools 核心路径微基准（2026-12-13）

> 分支 `p29-bench-iter`（从 `origin/main` `02eae14` 新建，只新增基准测试与文档，
> 不改运行时）。主机：20 vCPU（i7-12700）、go1.23.1；测量窗口 `load average`
> 约 4.8–10.3，根分区 96% 使用。共享主机噪声仍然明显，绝对值只作回归信号。
>
> 目的：给 P23/P29 的外部 HTTP 基准补上 store 与 tools 的**包内微基准**，并用
> 同一份 benchmark 源码在 `origin/main` `02eae14`（上轮）与本轮两个 worktree
> 上交替运行，检查是否存在 **>10%** 的时间型回归。
>
> 方法：`go test -run '^$' -bench '<9 个基准>' -benchtime=300ms -count=5`，
> 共 3 轮；每轮先取 5 个 trial 的中位数，再对 3 轮取中位数。两个 worktree
> 交替运行（current 先、prev 后），所有基准开启 `ReportAllocs`。

### 14.1 基准覆盖

| 基准 | 覆盖路径 |
|---|---|
| `BenchmarkStoreInsertSession` | `sessions` 表 INSERT（create 的落盘部分） |
| `BenchmarkStoreGetSession` | 主键读取（`GET /v1/sessions/{id}`） |
| `BenchmarkStoreAppendMessage` | 事务内 `seq` 计算 + message INSERT |
| `BenchmarkStoreListMessages` | 50 条消息中取一页 20 条 |
| `BenchmarkRegistryLookup` | 每次工具调用的读锁 map 查找 |
| `BenchmarkRegistrySpecs` | 为 provider 请求克隆工具 spec |
| `BenchmarkSchemaValidateReadFile` | `read_file` 参数 JSON Schema 校验 |
| `BenchmarkReadFileInvoke` | 完整 `Registry.Invoke`，4 KiB 文件（页缓存命中） |
| `BenchmarkWriteFileInvoke` | 完整 `Invoke`，1 KiB 原子写（temp + fsync + rename） |

### 14.2 结果（上轮 `02eae14` vs 本轮）

| 基准 | 上轮 | 本轮 | Δ |
|---|---:|---:|---:|
| `StoreInsertSession` | 159.7 µs | 169.3 µs | +6.0% |
| `StoreGetSession` | 17.03 µs | 18.85 µs | +10.7% |
| `StoreAppendMessage` | 178.5 µs | 197.5 µs | +10.6% |
| `StoreListMessages` | 82.9 µs | 89.8 µs | +8.3% |
| `RegistryLookup` | 13.5 ns | 12.1 ns | -10.5% |
| `RegistrySpecs` | 378.3 ns | 379.9 ns | +0.4% |
| `SchemaValidateReadFile` | 2.983 µs | 2.959 µs | -0.8% |
| `ReadFileInvoke` | 321.2 µs | 322.7 µs | +0.4% |
| `WriteFileInvoke` | 7.496 ms | 7.410 ms | -1.1% |

`WriteFileInvoke` 包含真实的 `fsync`，绝对值受共享磁盘影响；其余基准主要反映
CPU、SQLite 与内存分配成本。

### 14.3 >10% 回归检查

首轮 3×5 有 3 项越过 10% 阈值：`StoreAppendMessage` +10.6%、
`StoreGetSession` +10.7%、`RegistryLookup` -10.5%（变快）。处理如下：

1. **先确认代码面**：
   `git diff origin/main -- ':!**/*_test.go' ':!docs/**' ':!CHANGELOG.md' ':!README.md'`
   为空；本轮分支只新增 `internal/store/core_bench_test.go`、
   `internal/tools/bench_test.go` 和文档。运行时字节级一致，理论上不存在真实回归。
2. **受控确认 A/B**：对两项“变慢”指标用 `-benchtime=800ms -count=5` 再做
   3 轮交替测量：

| 基准 | 上轮 | 本轮 | Δ |
|---|---:|---:|---:|
| `StoreAppendMessage` | 192.9 µs | 169.9 µs | **-11.9%** |
| `StoreGetSession` | 16.08 µs | 16.04 µs | -0.3% |

`StoreAppendMessage` 的方向直接反转，`StoreGetSession` 的差异消失；逐轮中位数
区间也大幅重叠（`StoreAppendMessage`：上轮 178.7/251.2/192.9 µs，本轮
167.1/232.6/169.9 µs）。`RegistryLookup` 的 -10.5% 发生在 12–14 ns 量级，
属于亚 20 ns 噪声。

**结论**：没有可复现的 >10% 回归，本轮**不修改运行时**。首轮的 +10.6%/+10.7%
是共享主机在 300 ms 采样窗口内的漂移，不是代码退化。

### 14.4 复现

```bash
export PATH=/usr/local/go/bin:$PATH
BENCH='Benchmark(StoreInsertSession|StoreGetSession|StoreAppendMessage|StoreListMessages|RegistryLookup|RegistrySpecs|SchemaValidateReadFile|ReadFileInvoke|WriteFileInvoke)$'
for r in 1 2 3; do
  go test -run '^$' -bench "$BENCH" -benchtime=300ms -count=5 \
    ./internal/store ./internal/tools
done
# A/B：在 origin/main 的独立 worktree 中复制同两份 *_bench_test.go 后重复上述命令。
```

---

## 15. P32：P30 基线并发 / 每客户端配额 3×5 复测（2026-12-13）

> 分支 `p32-bench-refresh`（从 `origin/main` `4eed4c4` 新建）。主机：20 vCPU
> （i7-12700）、go1.23.1；测量窗口 load average 从 11.72 爬升到 17.04，根分区 99%
> 使用（剩余约 2.6 GiB）。共享主机噪声大，绝对值只作回归信号。
>
> 目的：P30（CLI 契约测试）之后复跑并发会话与每客户端配额基准，与 **P30 基线**
> 对比。本文把“P30 基线”定义为派单前 `origin/main` 的 P30 合入点 `4eed4c4`
> 构建的二进制。`4eed4c4` 与本轮分支的运行时源码完全一致
> （`git diff 4eed4c4 HEAD -- '*.go' 'go.mod' 'go.sum'` 为空，差异只有测试与
> 文档），因此这一轮同时充当“同源码 A/B”的噪声标定。
>
> 方法：3 轮 × 每轮 5 个 fresh-process trials，baseline/current 相邻交替；每轮先取
> 5 个 trial 的中位数，再对 3 轮取中位数。baseline 与 current 使用**对称的 GA
> 配额 profile**：旧 `run.sh` 对 baseline 固定用 legacy profile，遇到 `4eed4c4`
> 这类支持 GA 字段的基线会退回默认 8/4/16，无法做同配置对比，本轮用相同的
> `-cap-mode=ga` 参数分别驱动两侧。所有场景 `errors=0`。
>
> 场景：create-64（16 并发建会话）、stream-1/8/32（并发 SSE turn）、以及
> `stream-8-shipped-default`（全局 cap 8、每客户端 4 sessions / 16 requests 的
> 默认配额策略）。每个 trial 用一个已鉴权客户端驱动 N 个并发会话；实时多
> `client_id` 的行为正确性由 `make release-demo` 覆盖，不在本计时基准内。

### 15.1 主对照（P30 基线 `4eed4c4` vs P32）

| 场景 | 指标 | P30 baseline | P32 current | Δ |
|---|---|---:|---:|---:|
| create-64 | create P50 / P95 (ms) | 4.06 / 6.07 | 4.73 / 6.58 | +16.5% / +8.3% |
| create-64 | 吞吐 P50 (creates/s) | 3808.4 | 3173.5 | -16.7% |
| stream-1 | TTFT P50 / P95 (ms) | 13.40 / 13.40 | 13.14 / 13.14 | -1.9% / -1.9% |
| stream-1 | turn P50 / P95 (ms) | 57.04 / 57.04 | 57.13 / 57.13 | +0.2% / +0.2% |
| stream-1 | 吞吐 P50 (turns/s) | 17.5 | 17.5 | -0.1% |
| stream-8 | TTFT P50 / P95 (ms) | 22.31 / 23.43 | 22.37 / 23.69 | +0.2% / +1.1% |
| stream-8 | turn P50 / P95 (ms) | 67.28 / 68.98 | 67.78 / 69.26 | +0.7% / +0.4% |
| stream-8 | 吞吐 P50 (turns/s) | 115.8 | 115.2 | -0.6% |
| stream-32 | TTFT P50 / P95 (ms) | 54.31 / 73.00 | 61.09 / 82.70 | +12.5% / +13.3% |
| stream-32 | turn P50 / P95 (ms) | 110.43 / 120.23 | 123.15 / 138.59 | +11.5% / +15.3% |
| stream-32 | 吞吐 P50 (turns/s) | 263.7 | 229.7 | -12.9% |
| shipped-default | TTFT P50 / P95 (ms) | 49.70 / 81.85 | 48.74 / 80.05 | -1.9% / -2.2% |
| shipped-default | turn P50 / P95 (ms) | 95.19 / 126.58 | 92.94 / 125.38 | -2.4% / -0.9% |
| shipped-default | 吞吐 P50 (turns/s) | 63.0 | 63.4 | +0.6% |

create-64、stream-32 出现 3 项 >10% 的“变慢”，但两侧二进制来自同一份运行时
源码，先按下节控制组判定。

### 15.2 控制组：同二进制与交换顺序

两个控制组只跑噪声最大的 create-64 与 stream-32，同为 3 轮 × 5 trials，
对照组紧随主 run 执行（主机 load 先从 11.72 升到 17.04，控制组结束时回落到
约 10.6）。

**A. 两侧使用同一个二进制（同源码、同顺序）**

| 场景 | 指标 | baseline | current | Δ |
|---|---|---:|---:|---:|
| create-64 | P50 / P95 (ms) | 3.69 / 5.07 | 3.58 / 5.26 | -3.1% / +3.7% |
| create-64 | 吞吐 P50 (creates/s) | 4215.1 | 4423.6 | +4.9% |
| stream-32 | TTFT P50 / P95 (ms) | 50.55 / 62.56 | 48.23 / 59.38 | -4.6% / -5.1% |
| stream-32 | turn P50 / P95 (ms) | 100.24 / 108.26 | 97.51 / 104.43 | -2.7% / -3.5% |
| stream-32 | 吞吐 P50 (turns/s) | 294.5 | 303.5 | +3.1% |

同一个二进制在标准顺序下差异只有 -5.1%～+4.9%，已经低于主表的 10% 级差异。

**B. 交换两个二进制（P32 先跑、P30 后跑）**

| 场景 | 指标 | baseline (P32) | current (P30) | Δ |
|---|---|---:|---:|---:|
| create-64 | P50 / P95 (ms) | 4.12 / 6.05 | 3.57 / 5.37 | -13.3% / -11.2% |
| create-64 | 吞吐 P50 (creates/s) | 3715.3 | 4254.0 | +14.5% |
| stream-32 | TTFT P50 / P95 (ms) | 50.10 / 62.13 | 48.63 / 62.85 | -2.9% / +1.2% |
| stream-32 | turn P50 / P95 (ms) | 101.31 / 109.12 | 101.18 / 109.27 | -0.1% / +0.1% |
| stream-32 | 吞吐 P50 (turns/s) | 290.8 | 289.2 | -0.5% |

交换顺序后 create-64 的符号直接反转（吞吐从 -16.7% 变为 +14.5%），
stream-32 收敛到 ±1%。这说明主表的差异来自“每轮 baseline 先跑、current 后跑”
叠加测量窗口内 load 爬升，而不是代码退化。

### 15.3 与 §13 P29 文档值的连续性

| 场景 | 指标 | §13 P29 `cd5745f` | P30 基线 `4eed4c4` | P32 |
|---|---|---:|---:|---:|
| create-64 | P50 / P95 (ms) | 4.08 / 6.98 | 4.06 / 6.07 | 4.73 / 6.58 |
| create-64 | 吞吐 P50 (creates/s) | 3502.1 | 3808.4 | 3173.5 |
| stream-1 | TTFT P50 / P95 (ms) | 13.38 / 13.38 | 13.40 / 13.40 | 13.14 / 13.14 |
| stream-8 | TTFT P50 / P95 (ms) | 20.68 / 21.65 | 22.31 / 23.43 | 22.37 / 23.69 |
| stream-32 | TTFT P50 / P95 (ms) | 52.57 / 69.85 | 54.31 / 73.00 | 61.09 / 82.70 |
| stream-32 | 吞吐 P50 (turns/s) | 243.8 | 263.7 | 229.7 |
| shipped-default | TTFT P50 / P95 (ms) | 56.76 / 87.70 | 49.70 / 81.85 | 48.74 / 80.05 |
| shipped-default | 吞吐 P50 (turns/s) | 60.1 | 63.0 | 63.4 |

与 §13 相比，P30 基线和本轮 current 都落在同一噪声带内：stream-1 几乎不动，
stream-8 TTFT 约 +8%，stream-32 偏高但由控制组证明是顺序/负载漂移；
shipped-default 反而比 §13 低约 12%～14%，同样属于跨窗口漂移。

### 15.4 判定与建议

- **判定：无可复现的 >10% 回归。** `4eed4c4` 与 P32 的运行时源码逐字节一致；
  主表的两组 >10% 在“同二进制”和“交换顺序”控制下分别缩小到 ±5% 和符号反转。
  本轮不改运行时，只更新文档。
- **噪声上界**：共享主机上同一二进制的 3×5 差异可达约 ±5%（同顺序），
  顺序偏差可放大到 ±15%。因此单次完整 run 的 10% 阈值只能作为“需要控制组复核”
  的触发器，不能直接判回归。
- **工具建议**：给 `bench/regression/run.sh` 增加两件事——(1) baseline 与 current
  使用同一套 cap profile（不要给现代基线固定 legacy）；(2) 每轮随机或交替
  baseline/current 的先后顺序，并记录每个 block 的起止时间与 load average。
  这两项成本很低，能消除本次看到的大部分假阳性。

### 15.5 复现

```bash
export PATH=/usr/local/go/bin:$PATH
OUT=/tmp/opencode/p32-bench
# baseline = P30 合入点；两侧使用相同的 GA 参数
BASE=4eed4c4
GA8="-cap-mode=ga -max-concurrent-sessions=8 -per-client-sessions=0 -per-client-requests=0"
GA32="-cap-mode=ga -max-concurrent-sessions=32 -per-client-sessions=0 -per-client-requests=0"
SHIPPED="-cap-mode=ga -max-concurrent-sessions=8 -per-client-sessions=4 -per-client-requests=16"
# 构建 harness、current 与 baseline worktree 二进制（见 bench/regression/run.sh）
# 每个场景 3 轮 × 5 trials，两侧交替：
#   "$HARNESS" -bin <bin> -trials 5 -json-out ... \
#     -mode=stream -sessions=8 $GA8
# 汇总：python3 bench/regression/merge.py ... && \
#       python3 bench/regression/summarize.py "$OUT"
# 控制组：先把两侧都指向同一个二进制跑一次；再交换两个二进制跑一次。
```

---

## 16. P37：冷启动 / 任务派发 / 上下文装配 20 次刷新（2026-12-13）

> 分支 `p37-bench-refresh`（从 `origin/main` `52aa5b3` 新建，只新增基准、测试与
> 文档，不改运行时）· 对照为上轮基准基线 `4eed4c4`（P32 使用的 P30 二进制）
> 主机：12th Gen Intel i7-12700，20 逻辑 CPU；Linux 5.15；根分区 **100% 使用**
> （可用约 897 MiB）；测量窗口 `load average` 5.5–8.5；go1.23.1。共享主机噪声
> 仍然明显，绝对值只作回归信号；结论以同一窗口内两个二进制交替的 A/B 为准。

本节回答两个问题：0.8 线一直沿用的 **冷启动** 数字是否仍然成立；以及
P32 之后新增的 **任务派发**、**上下文装配** 两个关键路径延迟是多少、是否回归。
P32（§15）之后 `main` 增加了 P33–P36（契约/可观测性、engine 纯文件拆分、provider
call 持久化、文档审计），因此对照点仍取 P32 的基线 `4eed4c4`。

### 16.1 指标与口径

| 指标 | 定义 | 工具 | 单次样本 |
|---|---|---|---|
| 冷启动 `startup_ms` | `exec` `agent-runtime serve` → `/v1/healthz` 返回 200 | `bench-regression -mode startup` | 新进程 + 全新 data dir/SQLite |
| 任务派发 `dispatch_ms` | `POST /v1/sessions/{id}/turns` 提交时刻 → SSE `turn.started` 且 `status=running`（dispatcher 领取、注册 worker） | `bench-regression -mode dispatch`（P37 新增） | 新会话 + 一个 turn |
| 上下文装配 `context_ms` | `session.Manager.Context`：session/message 读取、tool-call 组修复、分组、`maxBytes` 裁剪 | `BenchmarkManagerContext`（P37 新增） | 200 条消息（约 120 KiB），64 KiB 预算 |

采样协议：

- 三项各 **20 个单次样本**，取中位数。
- HTTP 两项按 **4 个 block × 5 样本** 运行，当前二进制与 `4eed4c4` 二进制逐
  block 交替（偶数 block 先跑上轮），这样两个 revision 看到同一分钟的负载。
- 上下文装配用 `-benchtime=1x -count=5` × 4 block，同样交替；每次样本重建
  200 条消息的 fixture，预热一次后计时，因此样本包含真实的 SQLite 读、分组和
  裁剪成本。
- `bench/regression/refresh.sh` 把三项串起来；`HTTP_BASELINE_BIN` 用于受控 A/B。

> 任务派发只测“排队 → running”这一段，不包含 provider 的首 token 延迟（那由
> §13 的 TTFT 覆盖）；上下文装配只测装配本身，不含 provider 调用。

### 16.2 结果（20 样本中位数）

| 指标 | 上轮 `4eed4c4` | 本轮 `52aa5b3` | Δ | 判定 |
|---|---:|---:|---:|---|
| 冷启动 p50 | 44.880 ms | **42.817 ms** | -4.6% | 噪声内 |
| 任务派发 p50 | 2.268 ms | **1.911 ms** | -15.7% | 噪声内（双相） |
| 上下文装配 p50 | 0.755 ms | **0.757 ms** | +0.3% | 噪声内 |

样本范围（本轮）：冷启动 39.1–96.6 ms（含 1 个 96.6 ms 尖刺）、任务派发
1.48–6.71 ms、上下文装配 0.72–1.11 ms。冷启动的 96.6 ms 与派发的 6.7 ms 都
出现在系统负载抬升的 block，和上轮的 69.2 ms / 6.8 ms 尖刺同量级。

### 16.3 逐 block 中位数（噪声判断）

| 指标 | 二进制 | block 1 | block 2 | block 3 | block 4 |
|---|---|---:|---:|---:|---:|
| 冷启动 | 上轮 `4eed4c4` | 66.42 | 45.74 | 42.71 | 41.81 |
| 冷启动 | 本轮 `52aa5b3` | 42.76 | 41.65 | 43.88 | 43.94 |
| 任务派发 | 上轮 `4eed4c4` | 5.32 | 5.72 | 1.71 | 1.85 |
| 任务派发 | 本轮 `52aa5b3` | 1.66 | 2.31 | 5.02 | 1.60 |
| 上下文装配 | 上轮 `4eed4c4` | 0.757 | 0.744 | 0.762 | 0.752 |
| 上下文装配 | 本轮 `52aa5b3` | 0.748 | 0.782 | 0.743 | 0.759 |

解读：

- **冷启动**：本轮四个 block 稳定在 41.7–43.9 ms；上轮第一个 block 明显偏慢
  （66.4 ms，进程/页缓存尚未预热），之后回落到 41.8–45.7 ms。中位数的 -4.6%
  主要来自上轮的这个慢 block，不是本轮变快。
- **任务派发**：两侧都呈 **双相** —— 约 1.6–2.3 ms 与约 5.0–5.7 ms 两个档位，
  且方向逐 block 翻转（block 1 本轮 1.66 vs 上轮 5.32；block 3 本轮 5.02 vs
  上轮 1.71）。这是共享主机负载/调度造成的档位切换，不是 revision 差异；
  -15.7% 不能当作真实改善。
- **上下文装配**：两侧逐 block 都在 0.743–0.782 ms，差异 < 0.01 ms，属于零差异。
  同一窗口内先单独跑了 20 样本的 `refresh.sh`（p50 0.849 ms，min 0.728、max
  3.889），与随后交替 A/B 的 0.757 ms 相差约 12%，再次说明跨窗口绝对值会漂移，
  回归判断必须看交替 A/B。

### 16.4 与上次文档值的关系

| 指标 | 上次文档值 | 本轮 | 说明 |
|---|---:|---:|---|
| 冷启动 fresh p50 | 62.41 ms（§11.5，P23 `83a66b6`） | 42.82 ms | P23 时根分区写满、`fsync` 40–976 ms；本轮同为 100% 但负载较低。条件不同，只作趋势；回归判据是 §16.2 的 `4eed4c4` A/B |
| 任务派发 p50 | 无（首次记录） | 1.91 ms | 以 `4eed4c4` 的 2.27 ms 为未来对照锚点 |
| 上下文装配 p50 | 无（首次记录） | 0.76 ms | 以 `4eed4c4` 的 0.76 ms 为未来对照锚点 |

`docs/benchmarks.md` 此前的启动数字只有 §11.5 的 P23 一轮；P28/P29/P32 都没有
复测 startup，因此 42.82 ms 是本文件当前最新的冷启动记录。

### 16.5 回归判定

- **没有可复现的 >10% 变慢**：三项中唯一越过 10% 的是任务派发 -15.7%（变快），
  但它在两侧都双相、且逐 block 方向翻转，属于负载档位噪声，不作为改善结论。
- **代码面复核**：`internal/session/manager.go`（上下文装配）自 `4eed4c4` 未改动；
  P34 的 engine 拆分在 [`refactor-notes.md`](refactor-notes.md) 中记录为函数体
  不变的纯文件移动；P33/P35 改的是 SSE 字段、provider-call 持久化与 tools tracing，
  不在启动、dispatcher 领取或 `Context` 装配路径上。逐 block A/B 与代码面一致。
- **本轮不修改运行时**，只新增 `bench/regression` 的 `dispatch` 模式、
  `BenchmarkManagerContext`、`refresh.sh` 和本节记录。后续刷新请以 20 样本 +
  `4eed4c4` 交替 A/B 为最低口径，并在负载档位切换时同时报告逐 block 中位数。

### 16.6 复现

```bash
export PATH=/usr/local/go/bin:$PATH

# 上轮对照二进制
git worktree add --detach /tmp/p37-base 4eed4c4
(cd /tmp/p37-base && go build -o /tmp/p37-base-bin ./cmd/agent-runtime)

# 冷启动 + 任务派发 + 上下文装配：20 样本、4 block、交替 A/B
HTTP_BASELINE_BIN=/tmp/p37-base-bin SAMPLES=20 BLOCKS=4 \
  OUT=/tmp/opencode/p37 bench/regression/refresh.sh

# 上下文装配交替 A/B（refresh.sh 会打印同样的命令）
cp internal/session/context_bench_test.go /tmp/p37-base/internal/session/
for r in 1 2 3 4; do
  (cd /tmp/p37-base && go test -run '^$' -bench '^BenchmarkManagerContext$' \
      -benchtime=1x -count=5 ./internal/session)
  (cd . && go test -run '^$' -bench '^BenchmarkManagerContext$' \
      -benchtime=1x -count=5 ./internal/session)
done

git worktree remove --force /tmp/p37-base
```

单独跑某一项：

```bash
# 冷启动
bench-regression -bin ./agent-runtime -mode startup -trials 20 \
  -cap-mode ga -max-concurrent-sessions 8 -per-client-sessions 0 -per-client-requests 0

# 任务派发
bench-regression -bin ./agent-runtime -mode dispatch -trials 20 \
  -cap-mode ga -max-concurrent-sessions 8 -per-client-sessions 0 -per-client-requests 0

# 上下文装配
go test -run '^$' -bench '^BenchmarkManagerContext$' -benchtime=1x -count=20 \
  ./internal/session
```

## 17. P41：P40 之后冷启动 / 任务派发 / 上下文装配复测（2026-12-14）

> 分支 `p41-perf-bench`（从 `origin/main` `828cac2` 新建，**只更新基准与文档，
> 不改运行时**）。对照为 **P37 分支 `0d1cf50`** 构建的二进制，即 §16 所用的同源
> 实现；同时并列 §16 的文档值，便于看出跨窗口漂移。
>
> 主机：12th Gen Intel i7-12700，20 逻辑 CPU；Linux `5.15.0-139-generic` x86_64；
> 根分区 **100% 使用**（可用 2.0–3.6 GiB）；go1.23.1 linux/amd64。测量窗口
> `load average` **22–78**（§16 为 5.5–8.5），期间有其他 worker 的编译与 benchmark
> 突发。为降低调度噪声，harness、被测服务进程和上下文 benchmark 统一
> `GOMAXPROCS=4`，两侧完全一致。
>
> 结论先行：**三项都没有可复现的 >10% 回归**。与同一窗口内交替运行的 P37 二进制
> 相比，冷启动 +2.4%、任务派发 +4.7%、上下文装配 +1.3%，均在噪声内；本轮不改
> 运行时。

### 17.1 口径与采样

指标定义、fixture 和工具链与 §16.1 完全一致（冷启动 = `exec` → `/v1/healthz` 200；
任务派发 = `POST /turns` → SSE `turn.started(status=running)`；上下文装配 =
`Manager.Context`，200 条消息 / 64 KiB 预算）。区别只在采样规模：

- **主 run（run2）**：HTTP 两项 8 block × 5 样本 = **40 个单次样本**；P37 二进制与
  当前二进制逐 block 交替，偶数 block 先跑 P37。
- **复核 run（run1）**：4 block × 5 样本 = 20 个样本，同一交替顺序，用于检查主 run
  的方向是否稳定。
- 上下文装配：8 block × 5 样本，两侧各 40 个样本；每个样本新建 200 条消息的会话，
  `-benchtime=1x -count=5`，预热一次后计时。
- 所有数值为**单次样本的中位数**；跨 block 先汇总原始样本再取中位数，不先对
  block 取中位数再平均。

```bash
export PATH=/usr/local/go/bin:$PATH

# 上轮对照二进制（P37 分支 tip）
git worktree add --detach /tmp/p41-base 0d1cf50
(cd /tmp/p41-base && go build -o /tmp/p41-base-bin ./cmd/agent-runtime)

# 冷启动 + 任务派发 + 上下文装配（主 run：40 样本 / 8 block，固定 GOMAXPROCS）
GOMAXPROCS=4 HTTP_BASELINE_BIN=/tmp/p41-base-bin SAMPLES=40 BLOCKS=8 \
  OUT=/tmp/opencode/p41-bench/run2 bench/regression/refresh.sh

# 上下文装配交替 A/B（各自 40 样本）
for r in $(seq 1 8); do
  (cd /tmp/p41-base && GOMAXPROCS=4 go test -run '^$' \
    -bench '^BenchmarkManagerContext$' -benchtime=1x -count=5 ./internal/session)
  (cd . && GOMAXPROCS=4 go test -run '^$' \
    -bench '^BenchmarkManagerContext$' -benchtime=1x -count=5 ./internal/session)
done
```

### 17.2 结果：同一窗口交替 A/B（主 run run2）

| 指标 | P37 二进制 `0d1cf50` | 当前 `828cac2` | Δ |
|---|---:|---:|---:|
| 冷启动 p50 | 139.647 ms | 143.043 ms | **+2.4%** |
| 任务派发 p50 | 3.783 ms | 3.962 ms | **+4.7%** |
| 上下文装配 p50 | 1.656 ms | 1.677 ms | **+1.3%** |

上下文装配的分配数据：P37 `649,504 B/op`、`6,765 allocs/op`；当前
`649,720 B/op`、`6,767 allocs/op`。差异为 **+216 B（+0.03%）、+2 次分配**，
来自 P40 对 `internal/store` 扫描辅助函数的整理，量级可忽略。

复核 run（run1，20 样本）方向一致或更好：

| 指标 | P37 二进制 | 当前 | Δ |
|---|---:|---:|---:|
| 冷启动 p50 | 165.745 ms | 170.815 ms | +3.1% |
| 任务派发 p50 | 3.561 ms | 3.057 ms | -14.2%（噪声，见下） |
| 上下文装配 p50（当前单独采样） | — | 1.582 ms | — |

任务派发在 run1 为 -14.2%、run2 为 +4.7%，符号翻转，是 §16 已记录的
“1.6–2.3 ms / 5 ms 双相”在负载变化下的档位切换，不能当作改善或回归。

### 17.3 与 §16 文档值的对比（跨窗口，仅作趋势）

| 指标 | §16 P37 文档值 | 本轮 run2 | 表面变化 |
|---|---:|---:|---:|
| 冷启动 p50 | 42.817 ms | 143.043 ms | +234% |
| 任务派发 p50 | 1.911 ms | 3.962 ms | +107% |
| 上下文装配 p50 | 0.757 ms | 1.677 ms | +122% |

**这组百分比不能判回归。** 本轮测量窗口的 load average 是 22–78（§16 为
5.5–8.5），根分区可用空间只剩 2–3 GiB；冷启动和上下文装配都包含 SQLite
建库/读取与页缓存路径，对主机 I/O 和调度极度敏感。判断依据是 17.2 的**同一分钟
交替 A/B**：把 P37 二进制和当前二进制放在完全相同的负载下，三项差异都 <10%。
P37 文档值保留为“低负载窗口”的历史锚点，后续刷新应始终带同窗口基线二进制。

### 17.4 逐 block 中位数（噪声形态）

冷启动（ms）：

| 二进制 | b1 | b2 | b3 | b4 | b5 | b6 | b7 | b8 |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| P37 `0d1cf50` | 1077.1 | 1295.2 | 106.9 | 91.7 | 122.5 | 153.3 | 136.8 | 189.8 |
| 当前 `828cac2` | 1991.5 | 126.4 | 121.8 | 96.8 | 119.7 | 1939.8 | 167.6 | 144.7 |

两侧都出现 1–2 个被主机停顿拉高到 1–2 s 的 block；正常 block 在 77–190 ms。
中位数因此落在 140 ms 左右，而单看某个 block 会得到完全不同的结论。

任务派发（ms）：

| 二进制 | b1 | b2 | b3 | b4 | b5 | b6 | b7 | b8 |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| P37 `0d1cf50` | 3.40 | 2.11 | 3.96 | 4.73 | 3.93 | 4.24 | 3.74 | 1.55 |
| 当前 `828cac2` | 1.80 | 4.14 | 4.36 | 3.89 | 3.52 | 4.75 | 3.63 | 5.13 |

上下文装配（ms）：

| 二进制 | b1 | b2 | b3 | b4 | b5 | b6 | b7 | b8 |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| P37 `0d1cf50` | 1.380 | 2.222 | 1.632 | 1.604 | 1.738 | 1.704 | 1.692 | 1.546 |
| 当前 `828cac2` | 1.813 | 1.562 | 1.646 | 1.672 | 1.713 | 1.920 | 1.681 | 1.856 |

上下文装配逐 block 差异在 -24%～+31% 之间来回摆动，合并 40 个样本后仅为 +1.3%；
这给出了共享主机上单个 block 的噪声上界。

### 17.5 回归判定与代码面复核

- **没有可复现的 >10% 慢化。** 主 run 的三项为 +2.4% / +4.7% / +1.3%，复核 run
  的冷启动为 +3.1%，任务派发符号翻转。
- **代码面**：`internal/session/manager.go`（上下文装配）自 P37 未改动；
  P38 只加契约测试与 golden；P39 新增 `internal/metrics` 并在 API 层埋点，不在启动、
  dispatcher 领取或 `Context` 路径上；P40 对 `internal/store` / `internal/tools` 做
  函数体等价的文件拆分与扫描辅助函数整理。上下文装配的 +2 allocs/op 与这一整理
  一致，未带来 >10% 的时间变化。
- **本轮不修改运行时**，只新增本节与变更记录。后续复测的最低口径：同仓库构建
  P37 对照二进制、40 个单次样本、逐 block 交替、固定 `GOMAXPROCS`，并同时报告
  load average 与逐 block 中位数。

### 17.6 独立复核（逐对 ABBA，HTTP 40 对 / 上下文 30 对）

同日另做一轮独立采样（04:04–04:24，load 22–102，根分区可用 0.7–2.2 GiB），
改用**逐对 ABBA**：每对交替一个单样本，HTTP 两项各 40 对、上下文装配 30 对；
每对计算 `P37/当前-1`（正数 = 当前更快），取配对中位数并做符号检验。上下文用
`go test -c` 预编译的测试二进制逐样本运行，避免 `go build` 抖动。

| 指标 | P37 p50 | 当前 p50 | 配对中位差（P37/当前） | 当前更快 / 更慢 | 符号检验 |
|---|---:|---:|---:|---:|---:|
| 冷启动（40 对） | 249.101 ms | 206.916 ms | +5.7% | 23 / 17 | p=0.43 |
| 任务派发（40 对） | 3.853 ms | 3.544 ms | -0.1% | 20 / 20 | p=1.00 |
| 上下文装配（30 对） | 1.679 ms | 1.667 ms | +3.2% | 15 / 15 | p=1.00 |

这一窗口的绝对值比 17.2 更高（load 峰值更大），但与 17.2 的结论一致：三项都在
±6% 内，逐对胜负接近 50/50，没有系统性变慢。配对中位差的 95% bootstrap 区间为
`[-2.8%, +30.5%]`、`[-16.5%, +23.2%]`、`[-17.6%, +24.2%]`，区间宽由主机争用
导致，因此同样只能用于排除“稳定复现的 >10% 变慢”。

## 18. 长稳与资源观测（soak，P48）

> 日期：2026-12-19 · 分支：`p48-soak-hardening` · 基线：`origin/main` `14d5dfd`
> 工具：[`bench/soak`](../bench/soak) / [`scripts/soak-smoke.sh`](../scripts/soak-smoke.sh)

本工具只通过公开 HTTP API 驱动真实 `agent-runtime serve` 二进制 + 确定性本地 OpenAI
SSE mock + 临时 SQLite，采集进程 RSS（Linux `/proc/<pid>/statm`）、SQLite
DB/WAL/SHM 大小和 `/v1/healthz`，并在结束时校验工具工作区、`/v1/audit/verify` 与
SIGTERM 优雅退出。它不测量模型延迟，也不替代 `bench/regression` 的首 token 基线。
P48 另一条并行分支保留的 `bench/regression -mode soak` / `bench/soak/run.sh`
入口及其在合入后 `main` 上的复测见 §19。

默认有界运行（`make soak`：60 turns / 2 workers / 5 turns per session / 5 ms mock
delay / 1 s warmup；写入 `write_file` 工具产物）：

| 指标 | 结果 |
|---|---|
| 结果 | **PASS**（11/11 checks） |
| 耗时（不含构建） | 4.14 s；启动 1.24 s |
| Turn 吞吐 / 延迟 | 14.5 turns/s；P50 69.0 ms / P95 557.0 ms / P99 995.6 ms |
| Sessions / workspaces | 12 创建 / 12 完成 / 12 校验通过 |
| Provider 请求 | 120 |
| RSS baseline / peak / growth | 15.5 / 50.9 / 35.5 MiB（阈值 512 / 128 MiB） |
| SQLite DB / WAL / SHM max | 1.2 MiB / 16.1 MiB / 64.0 KiB（WAL 阈值 64 MiB） |
| `/v1/healthz` | 10 次采样，0 失败 |
| `GET /v1/audit/verify` | `ok=true` |
| SIGTERM 优雅退出 | 64.7 ms |

WAL 在约 16 MiB 处随自动 checkpoint 有界波动（与 §11 的
`wal_autocheckpoint=4096` 一致），短时运行不能代表 24h 趋势。24h 观测入口：

```bash
SOAK_TURNS=0 SOAK_DURATION=24h SOAK_WORKERS=4 SOAK_SAMPLE_INTERVAL=1m \
SOAK_TURNS_PER_SESSION=20 SOAK_DELAY=20ms SOAK_OUT=out/soak-24h \
  bash scripts/soak-smoke.sh
```

## 19. P49：长稳双入口对齐与复测（2026-12-19）

> 分支：`p49-par-soak-docs` · 基线：`origin/main` `94fb47b`
> 工具：[`bench/soak`](../bench/soak)（`make soak` → `scripts/soak-smoke.sh`）与
> [`bench/soak/run.sh`](../bench/soak/run.sh)（`bench/regression -mode soak`）

P48 两条并行分支合并后，仓库同时保留两套黑盒 soak 入口。本节对齐文档/验收清单并
做同机串行复测；两者都只通过公开 HTTP API 驱动真实 `agent-runtime serve`、确定性
本地 mock provider 和临时 SQLite，不修改运行时。

| 入口 | 适用 | 判定与产物 |
|---|---|---|
| `make soak` / `scripts/soak-smoke.sh` → `bench/soak` | **默认/推荐**：GA 有界冒烟与目标环境 24h 长稳；覆盖面更全 | 11 项 checks（turns/sessions/workspace/health/audit/RSS/WAL/SIGTERM）；`out/soak*/soak-report.{json,md}`（`schema: 1`） |
| `bench/soak/run.sh` → `bench/regression -mode soak` | 回归集成补充：逐样本 RSS/fd/DB/WAL/SHM 时间序列、可选 RSS/总磁盘增长阈值 | 请求错误/audit/阈值判定；`$OUT/soak.json` + `$OUT/soak-report.md` |

复测在共享开发机（load average 约 3.1–3.3）上串行执行，无同机自建并发负载；绝对
值只作有界冒烟记录，不作为独占机器基线。

### 19.1 默认 `make soak` 有界复测

```bash
SOAK_OUT=/tmp/opencode/p49-make-soak make soak
```

结果 **PASS（11/11 checks）**，60 turns / 2 workers / 12 sessions（全部 complete 且
工作区校验通过，带 `write_file` 工具）：

| 指标 | 结果 |
|---|---:|
| 耗时 / 启动 | 1.47 s / 57.3 ms（吞吐 40.7 turns/s） |
| Turn 延迟 P50 / P95 / P99 | 44.7 / 46.4 / 163.5 ms |
| RSS baseline / peak / growth | 43.8 / 46.3 / 2.5 MiB（上限 512 / 128 MiB） |
| SQLite DB max / WAL max / SHM max | 848 KiB / 16.1 MiB / 64 KiB（WAL 上限 64 MiB） |
| `/v1/healthz` | 4 次采样 0 失败；共 4 个资源样本 |
| `GET /v1/audit/verify` | `ok=true` |
| SIGTERM 优雅退出 | 114.2 ms |

### 19.2 回归集成入口 8 秒冒烟

```bash
OUT=/tmp/opencode/p49-regression-soak DURATION=8s WORKERS=4 bench/soak/run.sh
```

结果 **PASS**：8.1 s / 10 个样本，完成 316 ops（308 turns + 8 sessions），0 请求
错误，39.16 ops/s；审计链 `ok=true`、`checked=1555`、`broken_seq=0`。阈值在冒烟中
关闭（`MAX_RSS_GROWTH_MB=0`、`MAX_DB_GROWTH_MB=0`），阈值判定由单测覆盖。

| 指标 | 结果 |
|---|---:|
| create 延迟 P50 / P95 | 0.65 / 1.49 ms |
| TTFT P50 / P95 | 14.71 / 18.62 ms |
| Turn 延迟 P50 / P95 | 58.30 / 147.28 ms |
| RSS start / end / peak | 15.34 / 61.97 / 61.97 MiB（开放 fds=14） |
| `agent.db` / WAL / SHM end | 5.38 / 16.12 / 0.06 MiB |
| SQLite+WAL+SHM start / end / peak | 0.27 / 21.56 / 21.56 MiB |

与 §18 的 4.14 s 历史运行相比绝对值不同（共享主机、预热采样窗口与 mock timing
差异）；8 秒窗口的 RSS/磁盘增长包含首轮堆扩张与 WAL checkpoint 周期，`soak.json`
里的 MiB/h 只是在观测窗口上的线性投影，不能当作 24h 泄漏/膨胀率。正式发布仍需在
目标部署跑满 24h 并按 §18 / [`bench/soak/README.md`](../bench/soak/README.md)
归档报告。

## 20. P50：共享主机负载上下文与基准文档一致性（2026-12-19）

> 分支：`p50-par-bench-context` · 基线：`origin/main` `ae111dd`
> 范围：仅基准工具元数据、文档与文档一致性测试，不修改运行时。

共享主机上的基准数字只有带上当时的负载/时间窗口才可解释。P50 给
[`bench/regression`](../bench/regression) 的 JSON `metadata` 增加：

- `finished_at`：完成所有 trial 的 UTC 时间（`started_at` 原本已有）；
- `load_avg_start` / `load_avg_end`：Linux `/proc/loadavg` 前三个字段
  （1/5/15 分钟负载）；文件不可读或非 Linux 时不写入，不影响其他字段。

`bench/regression -mode soak` 的 `soak.json` 复用同一 `metadata`，因此回归集成
长稳报告也带负载上下文。解析逻辑由
[`bench/regression/loadavg_test.go`](../bench/regression/loadavg_test.go) 覆盖；
`TestBenchmarkDocsMatchFlagsAndEnv` 校验 `bench/regression/README.md` 完整记录全部
flags、各 wrapper 环境变量与 `scripts/README.md` 一致。

同时在合入后的 `ae111dd` 上串行复跑（无同机自建并发任务，但共享开发机仍有其他
worker 突发）：

```bash
SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p50-refresh bench/regression/refresh.sh
```

此次运行的 JSON 元数据记录 `load_avg_start=[17.29, 8.20, 4.65]`、
`load_avg_end=[16.95, 8.28, 4.69]`；明显高于 §17，因此**不作为回归判定**，
只验证元数据采集与刷新脚本：

| 指标 | P50 本轮 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 114.205 ms | 77.569 | 277.822 | 20 |
| `dispatch` | 1.272 ms | 1.021 | 1.967 | 20 |
| `context_assembly` | 0.803 ms | 0.767 | 0.964 | 20 |

需要正式回归判定时，应在较低负载窗口重跑 `bench/regression/run.sh` 或
`refresh.sh`，并以 JSON 中的 `load_avg_*` 记录当时的窗口条件；不要用本节高负载
下的绝对值与 §16/§17 直接比较。

## 21. P51：I2 标准接口验收、soak 负载上下文与基准复测（2026-12-19）

> 分支：`p51-par-docs-acceptance` · 基线：`origin/main` `875eb16`
> 范围：验收客户端、soak harness、文档与一致性测试；不修改运行时。

P51 把 P50 合入的公开 I2 标准接口纳入黑盒验收与长稳，并让 standalone soak 报告
补齐与 `bench/regression` 相同的共享主机负载上下文：

- `examples/acceptance` 无 Bearer token 校验 `GET /healthz`、`GET /version`、
  `GET /metrics?format=json`、`GET /api/trace/tail?lines=5`，新增
  `standard.healthz` / `standard.version` / `standard.metrics` /
  `standard.trace_tail` 4 项检查（默认 16/16，沙箱 19/19）；
- `bench/soak` 结束时执行同类 4 端点校验，报告 `checks` 增加
  `standard_endpoints`（默认有界运行 12/12），JSON 顶层与 Markdown 报告记录
  Linux `/proc/loadavg` 的 `load_avg_start` / `load_avg_end`；解析逻辑由
  [`bench/soak/loadavg_test.go`](../bench/soak/loadavg_test.go) 覆盖；
- `internal/docs` 新增 `TestStandardInterfacesDocsAndAcceptance`，并扩展
  `TestBenchmarkDocsMatchFlagsAndEnv` 检查 `bench/soak/README.md` 的负载上下文字段。

本轮在 `875eb16` 上串行复跑（无同机自建并发任务；共享开发机 load average 约
3.4–4.0，绝对值只作工具/文档对齐证据）：

```bash
SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p51-refresh bench/regression/refresh.sh
```

本轮基准 JSON 记录 `load_avg_start=[3.47, 3.37, 2.87]`、
`load_avg_end=[3.51, 3.38, 2.88]`：

| 指标 | P51 本轮 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 50.402 ms | 45.925 | 1779.586 | 20 |
| `dispatch` | 1.080 ms | 1.013 | 1.789 | 20 |
| `context_assembly` | 0.789 ms | 0.739 | 1.159 | 20 |

同轮长稳与验收：`make acceptance` PASS 16/16（沙箱 19/19），`make soak`
PASS 12/12（60 turns / 12 sessions，`load_avg=[4.01, 3.46, 2.89]`，
`standard_endpoints` PASS），`bench/soak/run.sh` 8s 冒烟 PASS（423 turns +
12 sessions，0 错误，audit `checked=2139`，`load_avg` 3.63/3.40/2.88 →
3.47/3.37/2.87）。正式性能比较仍需在较低负载窗口重跑 `bench/regression/run.sh`，
并以 JSON 的 `load_avg_*` 记录窗口条件；不要用本节共享主机绝对值替代 §16/§17 的
回归判定。

## 22. P52：基准与 soak 二轮复测（2026-12-19）

> 分支：`p52-par-bench-soak` · 基线：`origin/main` `6f2202d`
> 范围：仅串行实测与文档/soak 报告刷新，不修改运行时。

在 P51 合入后的 `6f2202d` 上依次执行基准刷新、默认有界 soak 与回归集成长稳；
没有同机自建并发任务。共享开发机当时仍有其他 worker 活动，所以以下每项都同时
记录 JSON 中的 `/proc/loadavg` 上下文，绝对值只作为本轮有界观测，不替代低负载
同窗口 A/B 的回归判定。

### 22.1 冷启动 / 派发 / 上下文装配刷新

```bash
SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p52-refresh bench/regression/refresh.sh
```

本轮 JSON 元数据记录 `load_avg_start=[8.17, 4.80, 3.57]`、
`load_avg_end=[8.15, 4.85, 3.60]`（4 个 block 内基本稳定）：

| 指标 | P52 本轮 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 73.449 ms | 48.901 | 97.494 | 20 |
| `dispatch` | 1.391 ms | 1.098 | 2.358 | 20 |
| `context_assembly` | 0.915 ms | 0.782 | 1.644 | 20 |

与 §21（P51，load 约 3.4–4.0）相比，本轮共享主机 load 约 8.2，三项绝对值均更高；
这只是共享主机负载差异，不能据此判定回归。

### 22.2 默认有界 soak（`make soak` / `bench/soak`）

```bash
SOAK_OUT=/tmp/opencode/p52-soak make soak
```

结果 **PASS（12/12 checks）**，60 turns / 2 workers / 12 sessions，工作区与工具
产物全部校验通过；`standard_endpoints` 检查 PASS（无需 Bearer token 的
`GET /healthz`、`GET /version`、`GET /metrics?format=json`、
`GET /api/trace/tail?lines=5` 均符合契约）。JSON/Markdown 报告位于
`/tmp/opencode/p52-soak/soak-report.{json,md}`，`load_avg_start=[11.43, 5.91, 3.98]`
→ `load_avg_end=[12.43, 6.21, 4.09]`。

| 指标 | 结果 |
|---|---:|
| 耗时 / 启动 | 2.19 s / 137.4 ms（27.4 turns/s） |
| Turn 延迟 P50 / P95 / P99 / max | 60.6 / 86.4 / 231.4 / 231.4 ms |
| Sessions / workspaces / provider 请求 | 12 / 12 / 120 |
| RSS baseline / peak / growth | 39.3 / 47.6 / 8.3 MiB（阈值 512 / 128 MiB） |
| SQLite DB max / WAL max / SHM max | 1.4 MiB / 16.1 MiB / 64 KiB（WAL 阈值 64 MiB） |
| `/v1/healthz` | 6 次采样，0 失败 |
| I2 `standard_endpoints` | **PASS**：`GET /healthz, /version, /metrics?format=json, /api/trace/tail ok` |
| `GET /v1/audit/verify` | `ok=true` |
| SIGTERM 优雅退出 | 38.0 ms |

### 22.3 回归集成长稳（`bench/soak/run.sh`，30s）

```bash
OUT=/tmp/opencode/p52-regression-soak bench/soak/run.sh
```

结果 **PASS**：30.1 s / 32 个样本，完成 1168 ops（1144 turns + 24 sessions），
0 请求错误，38.85 ops/s；审计链 `ok=true`、`checked=5768`、`broken_seq=0`。
阈值保持关闭（`MAX_RSS_GROWTH_MB=0`、`MAX_DB_GROWTH_MB=0`）。报告位于
`/tmp/opencode/p52-regression-soak/soak.json` 与
`soak-report.md`，`metadata.load_avg_start=[12.00, 6.22, 4.10]`
→ `load_avg_end=[9.91, 6.29, 4.20]`。该入口按分工只做回归集成资源曲线，不包含
`bench/soak` 的 `standard_endpoints` 检查。

| 指标 | 结果 |
|---|---:|
| create 延迟 P50 / P95 / P99 | 1.25 / 2.32 / 2.66 ms（n=24） |
| TTFT P50 / P95 / P99 | 16.55 / 20.82 / 1197.12 ms（n=1144） |
| Turn 延迟 P50 / P95 / P99 | 61.58 / 168.48 / 1282.91 ms（n=1144） |
| RSS start / end / peak | 16.17 / 79.03 / 79.03 MiB（开放 fds=15） |
| `agent.db` / WAL / SHM end | 24.12 / 16.11 / 0.10 MiB |
| SQLite+WAL+SHM start / end / peak | 0.27 / 40.30 / 40.30 MiB |

30 秒窗口仍包含首轮堆扩张与 WAL checkpoint 周期，MiB/h 只是线性投影，不能当作
24h 泄漏/膨胀率；正式发布仍须在目标部署跑满 24h 并归档报告。

## 23. P52：I2 加固验收矩阵、soak 与最新 main 基准同步（2026-12-19）

> 分支：`p52-par-acceptance` · 基线：`origin/main` `1e15b63`（含 P51 加固 `243aabd`）
> 范围：补验收用例、同步验收/soak/基准文档与测试，不修改运行时。

P51 加固后的公开接口契约（无 Bearer token、`Cache-Control: no-store` /
`X-Content-Type-Options: nosniff`、统一 JSON `405 method_not_allowed` + `Allow: GET`、
`/metrics` 格式别名/汇总快照、`/api/trace/tail` 行数边界与合法 NDJSON）已纳入
黑盒验收矩阵：

- `examples/acceptance/client` 新增 `standard.methods`、`standard.metrics_aliases`、
  `standard.trace_validation` 3 项检查，并在 `standard.healthz` / `standard.version`
  / `standard.metrics` / `standard.trace_tail` 内断言加固响应头与 NDJSON；
- 默认验收为 **19/19 checks**，`ACCEPTANCE_SANDBOX=1` 为 **22/22 checks**；
- `bench/soak` 的 `standard_endpoints` 同步校验加固响应头、trace tail 合法 NDJSON
  与 4 个路径的 `405 + Allow: GET`；
- `examples/acceptance/README.md` 新增 I2 验收矩阵，同步 `docs/ga-checklist.md`、
  `docs/sandbox-acceptance.md`、`bench/soak/README.md` 与 `scripts/README.md`。

本轮在 `1e15b63` 上串行执行（无同机自建并发任务；共享开发机 load 约 6–7，绝对值仅
作有界窗口记录）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p52-acceptance-default make acceptance` | **PASS 19/19**；7 项 I2 检查全过，SSE 重放 3 条事件（ids 6..8） |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 ACCEPTANCE_OUT=/tmp/opencode/p52-acceptance-sandbox ACCEPTANCE_AGENT_PORT=17619 ACCEPTANCE_MOCK_PORT=17620 make acceptance` | **PASS 22/22**；沙箱三项 + 7 项 I2 检查 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p52acc-soak make soak` | **PASS 12/12**；60 turns / 12 sessions；`standard_endpoints` 含响应头/NDJSON/405 全过；RSS 43.0→46.2 MiB（增长 3.2 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 114.8 ms；`load_avg` 7.02/3.78/2.75 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p52acc-refresh bench/regression/refresh.sh` | **完成 20 样本**；`load_avg` 6.17/3.79/2.78 → 6.00/3.80/2.79 |

本轮基准刷新结果：

| 指标 | P52 验收线 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 48.490 ms | 45.089 | 62.378 | 20 |
| `dispatch` | 1.213 ms | 1.035 | 1.911 | 20 |
| `context_assembly` | 0.784 ms | 0.760 | 0.969 | 20 |

完整验收矩阵、soak 报告字段与命令见
[`docs/product-acceptance.md`](./product-acceptance.md) §12；共享主机绝对值不替代
低负载同窗口 A/B 回归判定。

## 24. P53：凭据代理验收与最新 main 基准/soak 同步（2026-12-19）

> 分支：`p53-par-acceptance` · 基线：`origin/main` `81b27bd`（含 P52 credential
> proxy W-14）· 范围：补凭据代理黑盒验收与文档/一致性测试，串行刷新验收、soak
> 与基准证据，不修改运行时。

P52 凭据代理已进入黑盒验收：`ACCEPTANCE_CREDENTIALS=1` 模式下
`examples/acceptance/mock-cred` 提供本地假 nexus vault 与受保护 HTTP 目标，
`acceptance-client` 新增 6 项检查（`credential.inject`、`credential.scope_denied`、
`credential.lease_denied`、`credential.private_target_denied`、`credential.audit`、
`credential.secret_safe`），默认验收仍为 **19/19**、沙箱 **22/22**、凭据代理
**25/25**；脚本同时对日志与报告做秘密值 grep 断言。

本轮在 `81b27bd` 上串行执行（无同机自建并发任务；共享开发机负载较高，绝对值仅作
有界窗口记录）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| 默认验收 | `bash examples/acceptance/run.sh`（端口 18519/18520） | **PASS 19/19**；7 项 I2 检查全过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 18619/18620） | **PASS 22/22**；沙箱三项 + 7 项 I2 检查 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 18719/18720，vault/target 18721/18722） | **PASS 25/25**；注入/越权/未知凭据/内网目标拒绝与 lease/use/deny 审计、秘密不外泄全过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p53-soak make soak` | **PASS 12/12**；60 turns / 12 sessions；`standard_endpoints` PASS；RSS 43.4→47.5 MiB（增长 4.1 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 26.6 ms；`load_avg` 11.86/10.70/6.57 → 11.23/10.59/6.55 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p53-refresh bench/regression/refresh.sh` | **完成 20 样本**；`load_avg` 11.23/10.59/6.55 → 10.73/10.50/6.54 |

本轮基准刷新结果：

| 指标 | P53 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 45.730 ms | 36.541 | 76.600 | 20 |
| `dispatch` | 1.255 ms | 1.037 | 1.928 | 20 |
| `context_assembly` | 0.816 ms | 0.753 | 1.194 | 20 |

完整验收矩阵、凭据代理检查说明与报告字段见
[`docs/product-acceptance.md`](./product-acceptance.md) §13；共享主机绝对值不替代
低负载同窗口 A/B 回归判定。

## 25. P54：数据保留/离线 `gc` 验收与最新 main 基准/soak 同步（2026-12-19）

> 分支：`p54-par-acceptance` · 基线：`origin/main` `051c2fc`（含 P53 离线 `gc` 与凭据
> 代理验收）· 范围：把 P53 数据保留/`gc` 纳入黑盒验收矩阵，补验收用例、文档与
> 一致性测试，串行刷新验收、soak 与基准证据，不修改运行时。

P53 的离线数据保留命令已进入 `examples/acceptance` 默认流程：在线阶段结束后先优雅
停止 `serve`（`gc` 必须离线执行，避免运行中的审计 logger 缓存旧链头），再由
`examples/acceptance/gc-check` 对同一真实 SQLite 调用真实 `agent-runtime gc --config`
CLI，分别执行 `--session-retention 24h --dry-run --json` 与
`--session-retention 24h --json`。新增 5 项检查：

- `gc.dry_run`：报告待删会话、5 类子表计数与 2 条过期幂等键，且不删除行/不写审计；
- `gc.session_purge`：删除过期验收会话并级联 5 类子表，受保护的新会话保留；
- `gc.idempotency`：过期 complete/pending 幂等键删除、未过期键保留；
- `gc.compliance_retention`：`audit_events` 与 `credential_leases` 永久保留，
  `session.delete`/`gc.run` 审计含 retention/cutoff 与保留标志；
- `gc.audit_chain`：`gc` 追加事件后审计哈希链仍可验证（检查条数 +2）。

当前验收计数：默认 **24/24 checks**、沙箱 **27/27 checks**、凭据代理 **30/30 checks**
（三种模式均含 5 项 `gc.*`）。本轮在 `051c2fc` 上串行执行（无同机自建并发任务；
共享开发机负载较高，`/proc/loadavg` 约 23.7–29.1，绝对值仅作有界窗口记录）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| 默认验收 | `bash examples/acceptance/run.sh`（端口 18819/18820） | **PASS 24/24**；7 项 I2 + 5 项 `gc.*` 全过；`gc` 删除 1 会话（turns=1 messages=4 provider_calls=2）、清理 2 过期幂等键、audit 19→21、1 条 lease 保留、hash chain 21 条 ok |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 18919/18920） | **PASS 27/27**；沙箱三项 + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条 ok |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 19019/19020，vault/target 19021/19022） | **PASS 30/30**；6 项凭据检查 + 5 项 `gc.*`；audit 35→37、2 条真实 credential lease 保留、秘密值不外泄 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p54-soak make soak` | **PASS 12/12**；60 turns / 12 sessions；`standard_endpoints` PASS；RSS 15.9→52.2 MiB（增长 36.3 MiB），WAL max 16.1 MiB，health 10/0，audit `ok=true`，SIGTERM 103.4 ms；`load_avg` 25.51/12.81/6.21 → 25.15/12.95/6.29 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p54-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 153.372 ms`、`dispatch 1.159 ms`、`context_assembly 1.254 ms`；`load_avg` startup 23.7/12.85/6.3、dispatch 28.43/14.51/6.95 |

本轮基准刷新结果（`cold_start` 单次 max 3130.799 ms 为高负载尖峰，min 91.574 ms；
绝对值不替代低负载同窗口 A/B 回归判定）：

| 指标 | P54 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 153.372 ms | 91.574 | 3130.799 | 20 |
| `dispatch` | 1.159 ms | 1.049 | 2.083 | 20 |
| `context_assembly` | 1.254 ms | 0.760 | 2.303 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`，避免共享 `./out` 历史 trace 段影响
`/api/trace/tail` 的 1 MiB 截断边界；`gc` 属离线维护命令，不进入 TTFT/流式吞吐
主基准，其正确性由上述黑盒验收与 `cmd/agent-runtime/gc_test.go`、
`internal/store/gc_test.go` 覆盖。完整验收矩阵与 `gc` 语义见
[`docs/product-acceptance.md`](./product-acceptance.md) §14 与
[`docs/recovery.md`](./recovery.md) §3。

## 26. P55：MCP stdio 适配器验收与最新 main 基准/soak 同步（2026-12-19）

> 分支：`p55-par-acceptance` · 基线：`origin/main` `c8a8f46`（含 P54 MCP stdio 适配器与
> 离线 `gc`/数据保留验收）· 范围：把 P54 MCP 适配器纳入黑盒验收矩阵，补验收用例、
> 文档一致性测试并串行刷新验收/soak/基准证据，不修改运行时。

`examples/acceptance` 新增 `ACCEPTANCE_MCP=1` 模式（与沙箱/凭据模式互斥），配置通过
`mcp_servers.acceptance` 启动本地 stdio fixture `examples/acceptance/mock-mcp`，mock
provider 走 `mcp` 场景依次执行 `write_file`、`mcp_acceptance_ping`
（`{"message":"hello-mcp"}`）、`mcp_acceptance_fail`。新增 3 项检查：

- `mcp.tool_call`：`initialize` 握手 + `tools/list` 注册后，`mcp_acceptance_ping`
  经 JSON Schema 参数校验转发 `tools/call`，文本内容扁平化为 `pong:hello-mcp`；
- `mcp.error`：`mcp_acceptance_fail` 的 `isError=true` 远程失败归一化为 error 结果
  （内容 `remote boom`，审计 outcome=`error`）；
- `mcp.audit`：两个 MCP 工具均记录 `tool.start`（ok）与 `tool.finish`
  （outcome `ok`/`error`）。

报告新增 `mcp` 布尔标记与 `MCP adapter` Markdown 行，`gc-check` 重写离线报告时保留。
当前验收计数：默认 **24/24**、沙箱 **27/27**、凭据代理 **30/30**、MCP 模式
**27/27**（四种模式均含 5 项 `gc.*`）。本轮在 `c8a8f46` 上串行执行（无同机自建并发
任务；共享开发机负载约 9–14，绝对值仅作有界窗口记录）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 bash examples/acceptance/run.sh`（端口 19119/19120） | **PASS 27/27**；3 项 `mcp.*` 全过；`gc` 级联 messages=8/provider_calls=4，audit 24→26、hash chain 26 条 ok |
| 默认验收 | `bash examples/acceptance/run.sh`（端口 19219/19220） | **PASS 24/24**；`gc` 级联 messages=4/provider_calls=2，audit 19→21 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 19319/19320） | **PASS 27/27**；`gc` 级联 messages=8/provider_calls=4，audit 23→25 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 19419/19420，vault/target 19421/19422） | **PASS 30/30**；2 条真实 lease 保留，audit 34→36、hash chain 36 条 ok |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p55-soak make soak` | **PASS 12/12**；60 turns / 12 sessions（34.6 turns/s，p50 45.2 ms / p95 57.4 ms）；`standard_endpoints` PASS；RSS 42.9→47.9 MiB（增长 5.0 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 23.7 ms；`load_avg` 9.65/6.18/5.54 → 9.65/6.18/5.54 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p55-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 47.352 ms`、`dispatch 1.160 ms`、`context_assembly 0.891 ms`；`load_avg` startup 9.65/6.18/5.54、dispatch 9.04/6.11/5.52 → 13.59/7.21/5.89 |

本轮基准刷新结果（`cold_start` 单次 max 1794.748 ms 为共享主机负载尖峰，min
37.967 ms；绝对值不替代低负载同窗口 A/B 回归判定）：

| 指标 | P55 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 47.352 ms | 37.967 | 1794.748 | 20 |
| `dispatch` | 1.160 ms | 1.072 | 2.033 | 20 |
| `context_assembly` | 0.891 ms | 0.757 | 1.423 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`；MCP fixture 进程由 `serve` 启动/退出时清理，
不进入 TTFT/流式吞吐主基准，其正确性由上述黑盒验收与 `internal/mcp`、
`cmd/agent-runtime/mcp_test.go` 覆盖。完整验收矩阵与 MCP 适配器说明见
[`docs/product-acceptance.md`](./product-acceptance.md) §15 与
[`docs/config.md`](./config.md) §2.6。

## 27. P56：MCP stdio resources 验收与最新 main 基准/soak 同步（2026-12-19）

> 分支：`p56-par-acceptance` · 基线：`origin/main` `915065c`（含 P55 MCP stdio
> resources 能力与辅助工具）· 范围：把 MCP resources 同步进黑盒验收矩阵，补验收
> 用例、文档一致性测试并串行刷新验收/soak/基准证据，不修改运行时。

`examples/acceptance/mock-mcp` 现声明 `tools` + `resources` 双能力并实现
`resources/list`、`resources/templates/list`、`resources/read`；`mcp` mock 场景在
`mcp_acceptance_ping`/`mcp_acceptance_fail` 之后调用
`mcp_acceptance_list_resources` 与 `mcp_acceptance_read_resource`
（`acceptance://greeting`，返回文本 `hello resource` + base64 blob `AAECAw==`）。
新增 2 项检查：

- `mcp.resources_list`：辅助工具汇总 `resources/list` 与 `resources/templates/list`，
  返回 `acceptance://greeting` 与 `acceptance://{name}`；
- `mcp.resource_read`：辅助工具调用 `resources/read`，文本直接回填，二进制 blob 保留
  base64 并带 `[binary resource ...]` 标记。

`mcp.audit` 同步覆盖 4 个 MCP 工具（ping/helpers=`ok`、fail=`error`）。当前验收计数：
默认 **24/24**、沙箱 **27/27**、凭据代理 **30/30**、MCP 模式 **29/29**（四种模式
均含 5 项 `gc.*`）。本轮在 `915065c` 上串行执行（无同机自建并发任务；共享开发机
负载约 3–5，绝对值仅作有界窗口记录）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 bash examples/acceptance/run.sh`（端口 19519/19520） | **PASS 29/29**；5 项 `mcp.*` 全过；`gc` 级联 messages=12/provider_calls=6，audit 28→30、hash chain 30 条 ok |
| 默认验收 | `bash examples/acceptance/run.sh`（端口 19619/19620） | **PASS 24/24**；`gc` 级联 messages=4/provider_calls=2，audit 20→22 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 19719/19720） | **PASS 27/27**；`gc` 级联 messages=8/provider_calls=4，audit 23→25 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 19819/19820，vault/target 19821/19822） | **PASS 30/30**；2 条真实 lease 保留，audit 34→36、hash chain 36 条 ok |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p56-soak make soak` | **PASS 12/12**；60 turns / 12 sessions（32.7 turns/s，p50 45.8 ms / p95 168.1 ms）；`standard_endpoints` PASS；RSS 40.9→48.0 MiB（增长 7.1 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 28.2 ms；`load_avg` 3.23/5.08/4.42 → 3.23/5.08/4.42 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p56-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 53.192 ms`、`dispatch 1.183 ms`、`context_assembly 0.787 ms`；`load_avg` startup 4.26/5.26/4.48、dispatch 4.26/5.26/4.48 → 4.21/5.22/4.47 |

本轮基准刷新结果（`cold_start` 单次 max 271.739 ms，min 42.961 ms；绝对值不替代
低负载同窗口 A/B 回归判定）：

| 指标 | P56 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 53.192 ms | 42.961 | 271.739 | 20 |
| `dispatch` | 1.183 ms | 1.037 | 2.067 | 20 |
| `context_assembly` | 0.787 ms | 0.752 | 1.370 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`；MCP fixture 进程由 `serve` 启动/退出时清理，
不进入 TTFT/流式吞吐主基准，其正确性由上述黑盒验收与 `internal/mcp`、
`cmd/agent-runtime/mcp_test.go` 覆盖。完整验收矩阵与 MCP resources 说明见
[`docs/product-acceptance.md`](./product-acceptance.md) §16 与
[`docs/config.md`](./config.md) §2.6。

## 28. P57：MCP stdio prompts 验收与最新 main 基准/soak 同步（2026-12-19）

> 分支：`p57-par-acceptance` · 基线：`origin/main` `37119e1`（含 P56 MCP stdio
> prompts 能力与辅助工具）· 范围：把 MCP prompts 同步进黑盒验收矩阵，补验收用例、
> 文档一致性测试并串行刷新验收/soak/基准证据，不修改运行时。

`examples/acceptance/mock-mcp` 现声明 `tools` + `resources` + `prompts` 三能力，实现
`prompts/list`（`review` 带 `path`/`tone` 参数，`media` 无参数）与 `prompts/get`
（`review` 参数替换渲染文本，`media` 渲染文本 + `image/png` 图片 + 嵌入二进制资源）。
`mcp` mock 场景在 resources 之后调用 `mcp_acceptance_list_prompts` 与
`mcp_acceptance_get_prompt`（`review`/`media`）。新增 2 项检查：

- `mcp.prompts_list`：辅助工具调用分页 `prompts/list`，返回含 `review`（`path` 必填、
  `tone` 可选）与 `media` 的 JSON；
- `mcp.prompt_get`：辅助工具调用 `prompts/get`，`review` 渲染
  `user: Please review hello.txt (brief)` + `assistant: I will review.`，`media`
  渲染 `[image image/png, base64 length 12]` 与嵌入
  `acceptance://greeting/blob` 的 `[binary resource ...]` + `AAECAw==`。

`mcp.audit` 同步覆盖 6 个 MCP 工具（ping、fail、list/read resources、
list/get prompts；ping/helpers=`ok`、fail=`error`）。当前验收计数：默认 **24/24**、
沙箱 **27/27**、凭据代理 **30/30**、MCP 模式 **31/31**（四种模式均含 5 项 `gc.*`）。
本轮在 `37119e1` 上串行执行（无同机自建并发任务；共享开发机负载约 8.6–8.8，
绝对值仅作有界窗口记录，不替代低负载同窗口 A/B 回归判定）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 bash examples/acceptance/run.sh`（端口 20519/20520） | **PASS 31/31**；7 项 `mcp.*` 全过；`gc` 级联 messages=18/provider_calls=9，audit 33→35、hash chain 35 条 ok |
| 默认验收 | `bash examples/acceptance/run.sh`（端口 20619/20620） | **PASS 24/24**；`gc` 级联 messages=4/provider_calls=2，audit 19→21 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 20719/20720） | **PASS 27/27**；`gc` 级联 messages=8/provider_calls=4，audit 23→25 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 20819/20820，vault/target 20821/20822） | **PASS 30/30**；2 条真实 lease 保留，audit 34→36、hash chain 36 条 ok |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p57-soak make soak` | **PASS 12/12**；60 turns / 12 sessions（16.1 turns/s，p50 56.6 ms / p95 554.0 ms）；`standard_endpoints` PASS；RSS 22.3→51.9 MiB（增长 29.6 MiB），WAL max 16.1 MiB，health 9/0，audit `ok=true`，SIGTERM 101.5 ms；`load_avg` 8.76/6.15/4.39 → 8.70/6.18/4.41 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p57-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 90.150 ms`、`dispatch 1.077 ms`、`context_assembly 0.800 ms`；`load_avg` startup 8.70/6.18/4.41、dispatch 8.56/6.19/4.42 |

本轮基准刷新结果（共享主机负载约 8.6–8.8，`cold_start` 单次 max 112.141 ms，min
46.444 ms；绝对值不替代低负载同窗口 A/B 回归判定）：

| 指标 | P57 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 90.150 ms | 46.444 | 112.141 | 20 |
| `dispatch` | 1.077 ms | 1.003 | 1.838 | 20 |
| `context_assembly` | 0.800 ms | 0.741 | 1.114 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`；MCP fixture 进程由 `serve` 启动/退出时清理，
不进入 TTFT/流式吞吐主基准，其正确性由上述黑盒验收与 `internal/mcp`、
`cmd/agent-runtime/mcp_test.go` 覆盖。完整验收矩阵与 MCP prompts 说明见
[`docs/product-acceptance.md`](./product-acceptance.md) §17 与
[`docs/config.md`](./config.md) §2.6。

## 29. P58：MCP stdio list_changed 目录刷新验收与最新 main 基准/soak 同步（2026-12-20）

> 分支：`p58-par-acceptance` · 基线：`origin/main` `f36f3f8`（含 P57 MCP stdio
> list_changed 通知合并与目录原子刷新）· 范围：把 MCP list_changed 同步进黑盒验收
> 矩阵，补验收用例、文档一致性测试并串行刷新验收/soak/基准证据，不修改运行时。

`examples/acceptance/mock-mcp` 初始 `tools/list` 返回 `ping`/`fail`/`mutate`；调用
`mutate` 时发出 `notifications/tools/list_changed` 并把目录切换为 `ping` + 新增的
`fresh`（移除 `fail`/`mutate`），在客户端发出刷新后的 `tools/list` 后才返回
`catalog mutated`。`mcp` mock 场景随后调用 `mcp_acceptance_fresh`（`fresh ok`）、
再次调用已移除的 `mcp_acceptance_mutate`（统一校验返回 `unknown_tool`）以及
`mcp_acceptance_list_resources`（验证辅助工具保留）。新增 2 项检查：

- `mcp.list_changed`：通知触发的后台目录刷新新增 `mcp_acceptance_fresh` 并保留
  resource helpers；
- `mcp.catalog_replace`：原子替换移除旧工具 `mcp_acceptance_mutate`，再次调用得到
  `unknown_tool` / `not registered`。

`mcp.audit` 同步覆盖 8 个 MCP 工具（ping、fail、list/read resources、list/get
prompts、mutate、fresh；ping/helpers/fresh=`ok`、fail=`error`、
mutate=`ok`+`error`）。当前验收计数：默认 **24/24**、沙箱 **27/27**、凭据代理
**30/30**、MCP 模式 **33/33**（四种模式均含 5 项 `gc.*`）。本轮在 `f36f3f8` 上
串行执行（无同机自建并发任务；共享开发机负载约 2.5–4.7，绝对值仅作有界窗口记录，
不替代低负载同窗口 A/B 回归判定）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 bash examples/acceptance/run.sh`（端口 21519/21520） | **PASS 33/33**；9 项 `mcp.*` 全过；`gc` 级联 messages=26/provider_calls=13，audit 41→43、hash chain 43 条 ok |
| 默认验收 | `bash examples/acceptance/run.sh`（端口 21619/21620） | **PASS 24/24**；`gc` 级联 messages=4/provider_calls=2，audit 19→21 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 21719/21720） | **PASS 27/27**；`gc` 级联 messages=8/provider_calls=4，audit 24→26 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 21819/21820，vault/target 21821/21822） | **PASS 30/30**；2 条真实 lease 保留，audit 34→36、hash chain 36 条 ok |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p58-soak make soak` | **PASS 12/12**；60 turns / 12 sessions（17.9 turns/s，p50 45.2 ms / p95 400.5 ms）；`standard_endpoints` PASS；RSS 35.7→50.6 MiB（增长 14.9 MiB），WAL max 16.1 MiB，health 8/0，audit `ok=true`，SIGTERM 57.4 ms；`load_avg` 2.47/4.62/3.44 → 2.92/4.68/3.46 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p58-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 48.417 ms`、`dispatch 1.181 ms`、`context_assembly 0.787 ms`；`load_avg` startup 2.92/4.68/3.46、dispatch 2.92/4.68/3.46 → 3.00/4.67/3.47 |

本轮基准刷新结果（共享主机负载约 2.5–4.7，`cold_start` 单次 max 57.922 ms，min
45.125 ms；绝对值不替代低负载同窗口 A/B 回归判定）：

| 指标 | P58 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 48.417 ms | 45.125 | 57.922 | 20 |
| `dispatch` | 1.181 ms | 1.080 | 1.922 | 20 |
| `context_assembly` | 0.787 ms | 0.746 | 1.034 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`；MCP fixture 进程由 `serve` 启动/退出时清理，
不进入 TTFT/流式吞吐主基准，其正确性由上述黑盒验收与 `internal/mcp`、
`cmd/agent-runtime/mcp_test.go` 覆盖。完整验收矩阵与 MCP list_changed 说明见
[`docs/product-acceptance.md`](./product-acceptance.md) §18 与
[`docs/config.md`](./config.md) §2.6。

## 30. 变更记录

- **P58 验收/文档（2026-12-20）**：在 `f36f3f8` 上把 P57 MCP stdio list_changed
  能力同步进 `examples/acceptance`（fixture 的初始 `mutate` 工具触发
  `notifications/tools/list_changed` 并将目录切换为 `ping`+`fresh`，`mcp` 场景调用
  `mcp_acceptance_mutate`/`mcp_acceptance_fresh`/再次调用已移除的 `mutate`，
  新增 `mcp.list_changed`、`mcp.catalog_replace` 检查并扩展 `mcp.audit` 到 8 个
  工具，MCP 模式 33/33、默认 24/24、沙箱 27/27、凭据代理 30/30），并新增
  `TestMCPListChangedDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与 20
  样本 `refresh.sh`（`cold_start 48.417 ms`、`dispatch 1.181 ms`、
  `context_assembly 0.787 ms`，load 约 2.5–4.7），记录于本节与
  `docs/product-acceptance.md` §18；不修改运行时。
- **P57 验收/文档（2026-12-19）**：在 `37119e1` 上把 P56 MCP stdio prompts 能力
  同步进 `examples/acceptance`（fixture 增加 `prompts/list`/`prompts/get`，
  `mcp` 场景调用 `mcp_acceptance_list_prompts` 与 `mcp_acceptance_get_prompt`，
  新增 `mcp.prompts_list`、`mcp.prompt_get` 检查并扩展 `mcp.audit` 到 6 个工具，
  MCP 模式 31/31、默认 24/24、沙箱 27/27、凭据代理 30/30），并新增
  `TestMCPPromptsDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与 20 样本
  `refresh.sh`（`cold_start 90.150 ms`、`dispatch 1.077 ms`、
  `context_assembly 0.800 ms`，load 约 8.6–8.8），记录于本节与
  `docs/product-acceptance.md` §17；不修改运行时。
- **P56 验收/文档（2026-12-19）**：在 `915065c` 上把 P55 MCP stdio resources 能力
  同步进 `examples/acceptance`（fixture 增加 `resources/list`/`templates/list`/`read`，
  `mcp` 场景调用 `mcp_acceptance_list_resources` 与 `mcp_acceptance_read_resource`，
  新增 `mcp.resources_list`、`mcp.resource_read` 检查并扩展 `mcp.audit` 到 4 个工具，
  MCP 模式 29/29、默认 24/24、沙箱 27/27、凭据代理 30/30），并新增
  `TestMCPResourcesDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与 20 样本
  `refresh.sh`（`cold_start 53.192 ms`、`dispatch 1.183 ms`、
  `context_assembly 0.787 ms`，load 约 3.2–5.3），记录于本节与
  `docs/product-acceptance.md` §16；不修改运行时。
- **P55 验收/文档（2026-12-19）**：在 `c8a8f46` 上把 P54 MCP stdio 适配器纳入
  `examples/acceptance`（新增 `ACCEPTANCE_MCP=1` 模式与本地 fixture
  `examples/acceptance/mock-mcp`，`mcp.tool_call`、`mcp.error`、`mcp.audit` 3 项
  检查，MCP 模式 27/27、默认 24/24、沙箱 27/27、凭据代理 30/30），并新增
  `TestMCPDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与 20 样本
  `refresh.sh`（`cold_start 47.352 ms`、`dispatch 1.160 ms`、
  `context_assembly 0.891 ms`，load 约 9.0–13.6），记录于本节与
  `docs/product-acceptance.md` §15；不修改运行时。
- **P54 验收/文档（2026-12-19）**：在 `051c2fc` 上把 P53 数据保留/离线 `gc` 纳入
  `examples/acceptance` 默认流程（停止 `serve` 后由 `gc-check` 驱动真实 `gc` CLI，
  新增 `gc.dry_run`、`gc.session_purge`、`gc.idempotency`、`gc.compliance_retention`、
  `gc.audit_chain` 5 项检查，默认 24/24、沙箱 27/27、凭据代理 30/30），并新增
  `TestDataRetentionGCDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与
  20 样本 `refresh.sh`（`cold_start 153.372 ms`、`dispatch 1.159 ms`、
  `context_assembly 1.254 ms`，load 约 23.7–29.1），记录于本节与
  `docs/product-acceptance.md` §14；不修改运行时。
- **P53 验收/文档（2026-12-19）**：在 `81b27bd` 上把 P52 credential proxy 纳入
  `examples/acceptance`（`ACCEPTANCE_CREDENTIALS=1`，本地假 nexus vault + 受保护
  HTTP 目标，新增 6 项凭据检查，默认 19/19、沙箱 22/22、凭据代理 25/25），并新增
  `TestCredentialProxyDocsAndAcceptance`；串行复跑验收、`make soak`（12/12）与
  20 样本 `refresh.sh`（`cold_start 45.730 ms`、`dispatch 1.255 ms`、
  `context_assembly 0.816 ms`，load 约 10.5–11.2），记录于本节与
  `docs/product-acceptance.md` §13；不修改运行时。
- **P52 验收/文档（2026-12-19）**：在 `1e15b63` 上把 P51 I2 加固契约纳入
  `examples/acceptance`（新增 `standard.methods`、`standard.metrics_aliases`、
  `standard.trace_validation`，默认 19/19、沙箱 22/22）与 `bench/soak`
  `standard_endpoints` 校验；新增 I2 验收矩阵文档并同步 GA/沙箱/soak/scripts
  文档。串行复跑 `make acceptance`、沙箱验收、`make soak`（12/12）与 20 样本
  `refresh.sh`（`cold_start 48.490 ms`、`dispatch 1.213 ms`、
  `context_assembly 0.784 ms`，load 约 6.0–6.2），记录于本节与
  `docs/product-acceptance.md` §12；不修改运行时。

- **P52（2026-12-19）**：在 P51 合入点 `6f2202d` 上串行完成基准与 soak 二轮复测：
  `refresh.sh` 20 样本（`cold_start` 73.449 ms、`dispatch` 1.391 ms、
  `context_assembly` 0.915 ms，load 约 8.2）；`make soak` PASS 12/12，明确覆盖
  I2 `standard_endpoints`（load 11.43–12.43）；`bench/soak/run.sh` 30s PASS
  （1168 ops、0 错误、audit `checked=5768`，load 12.00–9.91）。刷新本节与
  [`docs/product-acceptance.md`](./product-acceptance.md) §11；不修改运行时。

- **P51（2026-12-19）**：把 I2 公开标准接口（`/healthz`、`/version`、
  `/metrics?format=json`、`/api/trace/tail`）纳入 `examples/acceptance`（默认
  16/16、沙箱 19/19）与 `bench/soak`（`standard_endpoints`，12/12），并给
  `bench/soak` JSON/Markdown 报告增加 Linux `/proc/loadavg` 的
  `load_avg_start`/`load_avg_end`；新增 `TestStandardInterfacesDocsAndAcceptance`
  并扩展基准文档一致性测试。在 `875eb16` 上复跑 `make quickstart`、
  `make acceptance`（16/16、沙箱 19/19）、`make release-demo`（18/18 MATCH）、
  `make soak`（12/12）、8s `bench/soak/run.sh` 与 20 样本 `refresh.sh`（负载上下文
  见 §21）；不修改运行时。

- **P50（2026-12-19）**：给 `bench/regression` 聚合 JSON 增加 `finished_at` 与
  Linux `load_avg_start` / `load_avg_end` 元数据（`bench/regression/loadavg_test.go`
  覆盖解析），`bench/soak/run.sh` 的 `soak.json` 自动继承；补全
  `bench/regression/README.md` 的 flags 与 wrapper 环境变量表、
  `bench/idempotency/README.md` 环境变量和 `scripts/README.md` 环境变量全名。新增
  `TestBenchmarkDocsMatchFlagsAndEnv` 校验基准 flags、wrapper 环境变量与脚本文档
  一致。在 `ae111dd` 上复跑 `make quickstart`、`make acceptance`（12/12）、
  `make release-demo`（18/18、expected MATCH）和 20 样本 `refresh.sh`（高负载
  上下文见 §20；不修改运行时）。

- **P49（2026-12-19）**：对齐 `p48-par-stability` 与 `p48-soak-hardening` 合并后
  并存的两套 soak 入口：明确 `make soak` / `scripts/soak-smoke.sh` 为默认与 GA
  签字入口，`bench/soak/run.sh`（`bench/regression -mode soak`）为回归集成补充；
  更新 `bench/soak/README.md`、`bench/regression/README.md`、`scripts/README.md`、
  GA 清单与产品验收报告，补上遗漏的 `SOAK_TURN_TIMEOUT` 并将 `run.sh` 默认输出改为
  已忽略的 `out/soak-regression`；新增 `TestSoakDocsMatchEntrypoints` 校验 soak
  flags、wrapper 环境变量与脚本文档一致。合入后 `main`（`94fb47b`）串行复跑默认
  `make soak`（11/11 PASS）与 `bench/soak/run.sh` 8s（316 ops、0 错误、audit
  `checked=1555`），结果见 §19；不修改运行时。

- **P48（2026-12-19）**：新增 `bench/soak` 长稳工具（RSS / SQLite DB-WAL-SHM /
  health 采样、工具产物与审计链校验、SIGTERM 优雅退出、JSON+Markdown 报告）和
  `scripts/soak-smoke.sh` / `make soak`；默认 60 turns 有界运行 PASS（数字见 §18）。
  工具只做观测与有界阈值判定，不修改运行时；24h soak 仍需在目标环境单独执行。
  详见 [`bench/soak/README.md`](../bench/soak/README.md)。

- **P41（2026-12-14）**：在 P40 合入点 `828cac2` 上复测冷启动、任务派发与上下文
  装配，对照为 P37 分支 `0d1cf50` 构建的二进制。主 run 40 样本、8 block 交替，
  三项差异 +2.4% / +4.7% / +1.3%；20 样本复核 run 冷启动 +3.1%、任务派发
  符号翻转。测量窗口 load average 22–78、根分区 100%，跨窗口绝对值相对 §16
  明显抬升，但同窗口 A/B 未发现 >10% 回归，本轮不改运行时。另有一轮逐对 ABBA
  独立复核（40/40/30 对）得到 +5.7% / -0.1% / +3.2%（P37 相对当前），符号检验
  均接近 50/50，结论一致（见 §17.6）。详见 §17。

- **P37（2026-12-13）**：在 P36 合入点 `52aa5b3` 上以 20 个单次样本刷新冷启动、
  任务派发（提交 → `turn.started(status=running)`）和上下文装配
  （`Manager.Context`，200 条消息 / 64 KiB 预算），并与上轮基准基线 `4eed4c4`
  做 4 block × 5 样本交替 A/B。中位数：冷启动 42.82 vs 44.88 ms（-4.6%，
  上轮首 block 预热偏慢）、任务派发 1.91 vs 2.27 ms（两侧双相 1.6/5.3 ms，
  方向逐 block 翻转，噪声）、上下文装配 0.757 vs 0.755 ms（+0.3%）。没有可复现的
  >10% 变慢，本轮不改运行时；新增 `-mode dispatch`、`BenchmarkManagerContext`
  与 `refresh.sh`。详见 §16。

- **P32（2026-12-13）**：P30 合入后以 3 轮 × 5 trials 复跑 create-64、
  stream-1/8/32 与 shipped-default 配额场景。两侧使用对称 GA profile；
  `4eed4c4` 与 P32 运行时源码一致。主表出现 create-64 吞吐 -16.7%、stream-32
  +11.5%～+15.3%，但同二进制控制组仅 ±5%，交换顺序后 create-64 符号反转、
  stream-32 收敛到 ±1%，确认是顺序/负载漂移而非回归；本轮不改运行时。详见 §15。

- **P29b（2026-12-13）**：新增 store 与 tools 包内核心路径微基准（session
  insert/get、message append/list、registry lookup/specs、schema validation、
  read_file/write_file 的完整 `Invoke`），以 3 轮 × 5 trials 与上轮
  `02eae14` 交替对比。首轮两项超过 10%，受控 A/B 后方向反转/消失，确认是
  共享主机噪声；本轮不改运行时。详见 §14。

- **P29（2026-12-13）**：P27/P28 合入后，在共享主机负载 7–14、根分区 98%
  的条件下以 3 轮 × 5 trials 刷新 create-64 与 stream-1/8/32。create P95 降至
  6.98 ms，相对上轮 `74b4226` 改善 43.7%；stream-1 在噪声内；stream-8
  TTFT P95 -19.4%、turn P95 -11.1%；stream-32 TTFT P95 -19.0%、turn P95
  -9.2%、吞吐 +10.9%。默认配额块在完整 run 末尾出现 >10% 漂移，受控 A/B 证明
  `74b4226` 与 `cd5745f` 一致，不是代码回归；本轮不改运行时，只在
  `bench/regression/run.sh` 增加 `TRIALS_PER_ROUND` 以复现 3×5。详见 §13。

- **P28（2026-12-13）**：P24–P27 合入后、在健康磁盘上以 3 轮 × 5 trials 复测
  create-64 与 stream-1/8/32。create P95 约 12 ms（远低于 §0 的约 49 ms），
  相对 v0.4.0 吞吐约 0.83×；stream-1 持平，stream-8 在噪声内，stream-32
  TTFT P95 -29%、吞吐 +26%。未改动运行时。详见 §12。

- **P23（2026-12-13）**：补全启动延迟、请求吞吐、取消延迟的完整 profile；新增
  `bench/regression` 的 `startup`/`cancel` 模式与 `-reuse-dir`，以及 store 的
  fresh/warm open 微基准。定位 create 长尾与 stream-32 退化的共同根因是单写
  连接上的 WAL checkpoint，将 `wal_autocheckpoint` 1000 → 4096 页：create-64
  P95 约 50 → 5 ms、吞吐约 4.4×；stream-32 TTFT -23%、turn -31%、吞吐 +32%。
  持续 create-2000 的 P95 由约 55 升到约 118 ms（checkpoint 更大更少），但
  P50 与吞吐仍改善；启动与取消无回退。详见 §11。

- **P19（2026-12-13）**：GA hardening 的负载回归。新增混合 body 的幂等并发
  （create 32 并发、turn 16 并发）、10 会话并发取消（running + queued）、流式
  120 事件突发期间断线重连，以及 engine 层 submit/cancel 竞态测试。修复三处真实
  问题：leader 请求被取消后 follower 收到空 200；queued SSE 事件可能晚于 running
  事件；cancel 快照可能漏掉刚 claim 尚未注册的 running turn。SSE 订阅者缓冲从 32
  提升到回放窗口 256，重连回放期间窗口内突发不再丢失。本轮不重复采集时间型基准，
  复用 §10 的 v0.8.0 数字。
- **P18（2026-12-12）**：在 v0.8.0 `4e02fb6` 上以 `TRIALS=5` 复测 create-64 与
  stream-1/8/32；create 相对 v0.4.0 的审计写入回归仍在，流式场景在共享主机噪声内。
  同时补齐 trace 关联（请求 span 传入异步 turn worker）与失败路径的确定性覆盖，
  详见 `CHANGELOG.md` 与 `docs/tracing.md`。
- **P17（2026-12-12）**：用进程内单飞 + `idempotency_keys` pending 预留替换 P12 的
  `keyGate`，删除按 key 的进程内串行等待；新增跨 SQLite 连接/跨 server 并发测试、
  同 key 不同 body 32 并发集成测试，10 轮复测重复数仍为 0，同 key P50 从
  1.58/4.92/10.08 ms 降到 1.05/3.39/5.51 ms（8/32/64 并发），见 §8.1。
- **P13（2026-12-12）**：新增 create 路径 Go benchmark（audit/session/API，串行与并发），
  用 pprof 确认瓶颈在 SQLite 写入；`internal/audit` 缓存哈希链头，去掉每次 `Emit`
  的 `LastAuditEvent` 查询，单次 `Emit` 分配 141 → 50、API create 分配 495 → 308；
  端到端 HTTP 指标无可测变化，明确记录该边界。
- **P12（2026-12-12）**：修复并发同 key create 的 check-then-act 重复落库；
  新增 `keyGate`、确定性复现测试与 32 并发集成测试，10 轮复测重复数归零。
- **P11（2026-12-12）**：`bench/regression` 增加 `idem` 模式与 `bench/idempotency` 套件，
  在 `72176eb` 上量化 create 的审计/幂等成本，并复现并发同 key 重复落库；
  同时给 `examples/acceptance` 增加 `ACCEPTANCE_SANDBOX=1` 路径，记录 15/15 沙箱验收。
- **P8（2026-12-12）**：新增 `bench/regression` 外部 HTTP 压测器与 `run.sh`，
  记录 v0.4.0 vs current main 的 TTFT/并发吞吐，补充 v0.2.0 create-only 对照，
  并记录 P7 默认配额下的单客户端表现。
- 实测时 current 为 `b61e568`（`0.6.0-dev`）。随后 `origin/main` 前进到
  `92a7a17`（v0.7.0 release），两者运行时差异只有 `internal/buildinfo` 的版本号，
  因此本文数字对 v0.7.0 同样成立；分支已 rebase 到 `92a7a17`。

## 31. P59：MCP client roots 验收与最新 main 基准/soak 同步（2026-12-20）

> 分支：`p59-par-acceptance` · 基线：`origin/main` `ce8d46b`（含 P58 MCP client
> roots 能力与 list_changed 验收）· 范围：把 P58 MCP client roots 能力同步进黑盒
> 验收矩阵，补验收用例、文档一致性测试并刷新验收/soak/基准证据，不修改运行时。

`examples/acceptance/mock-mcp` 在 `initialize` 中记录客户端 capabilities 是否声明
roots 及 `listChanged` 值，在 `notifications/initialized` 后发出服务端发起的
`roots/list` 请求，并以新增 `roots` 工具（注册名 `mcp_acceptance_roots`）返回
`{"advertised":...,"listChanged":...,"response":...}`。`mcp` mock 场景在
list_changed 目录刷新之后调用 `mcp_acceptance_roots`，验证运行时声明
`roots` 能力（`listChanged=false`）、`roots/list` 返回唯一 `workspace` 根
（`file://` URI 对应验收 `workspace_root`），且目录原子替换后仍可应答。新增检查
`mcp.roots_list`，`mcp.audit` 扩展为 9 个 MCP 工具（新增 `mcp_acceptance_roots`
outcome=`ok`）。

当前验收计数：默认 **24/24**、沙箱 **27/27**、凭据代理 **30/30**、MCP 模式
**34/34**（四种模式均含 5 项 `gc.*`）。本轮在 `ce8d46b` 上串行执行（共享开发机
存在其他并发任务，负载窗口约 20–28，绝对值仅作有界窗口记录，不替代低负载同窗口
A/B 回归判定）：

| 验收/测量面 | 命令 | 结果 |
|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 bash examples/acceptance/run.sh`（端口 22519/22520） | **PASS 34/34**；10 项 `mcp.*` 全过（`mcp.roots_list` + 9 工具审计）；`gc` 级联 messages=28/provider_calls=14，audit 44→46、hash chain 46 条 ok |
| 默认验收 | `bash examples/acceptance/run.sh`（端口 22619/22620） | **PASS 24/24**；`gc` 级联 messages=4/provider_calls=2，audit 20→22 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 bash examples/acceptance/run.sh`（端口 22719/22720） | **PASS 27/27**；`gc` 级联 messages=8/provider_calls=4，audit 23→25 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 bash examples/acceptance/run.sh`（端口 22819/22820，vault/target 22821/22822） | **PASS 30/30**；2 条真实 lease 保留，audit 34→36、hash chain 36 条 ok |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p59-soak make soak` | **PASS 12/12**；60 turns / 12 sessions（23.1 turns/s，p50 72.0 ms / p95 262.4 ms）；`standard_endpoints` PASS；RSS 40.9→49.6 MiB（增长 8.6 MiB），WAL max 16.1 MiB，health 7/0，audit `ok=true`，SIGTERM 59.3 ms；`load_avg` 21.58/16.66/8.66 → 25.22/17.50/8.97 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p59-refresh bench/regression/refresh.sh` | **完成 20 样本**；`cold_start 1118.183 ms`、`dispatch 2.086 ms`、`context_assembly 0.876 ms`；`load_avg` startup 27.83/15.71/7.61→27.48/16.03/7.80、dispatch 24.37/16.43/8.20→22.60/16.31/8.25 |

本轮基准刷新结果（共享主机负载约 20–28，`cold_start` 单次 max 3411.315 ms，min
258.405 ms；绝对值不替代低负载同窗口 A/B 回归判定）：

| 指标 | P59 p50 | min | max | n |
|---|---:|---:|---:|---:|
| `cold_start` | 1118.183 ms | 258.405 | 3411.315 | 20 |
| `dispatch` | 2.086 ms | 1.134 | 17.333 | 20 |
| `context_assembly` | 0.876 ms | 0.779 | 1.286 | 20 |

本轮验收运行使用独立 `AGENT_TRACE_DIR`；MCP fixture 进程由 `serve` 启动/退出时清理，
不进入 TTFT/流式吞吐主基准，其正确性由上述黑盒验收与 `internal/mcp`、
`cmd/agent-runtime/mcp_test.go` 覆盖。完整验收矩阵与 MCP roots 说明见
[`docs/product-acceptance.md`](./product-acceptance.md) §19 与
[`docs/config.md`](./config.md) §2.6。P59 验收/文档变更记录同见本节（§31）。
