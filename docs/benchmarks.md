# agent-runtime 性能回归基准（P8 / `p8-bench-regression`）

> 日期：2026-12-12 · 分支：`p8-bench-regression`（基于 `origin/main` `92a7a17`，v0.7.0 release）
> 对照：baseline `d1559c0`（v0.4.0，首个带流式 turn loop 的版本）
> vs current `92a7a17`（v0.7.0；运行时与实测的 `b61e568` 相同，仅多了发布元数据）
> 目标：首 token 延迟（TTFT）与并发吞吐回归；同时记录会话创建吞吐。
> **本文只做测量与记录，不修改运行时/存储实现。**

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

> 数字是单机、共享开发机上的回归信号，不是 SLA。每个场景 5 轮，baseline/current 交替运行，
> 表格取“每轮先算分位数、再对 5 轮取中位数”，并在正文给出轮间范围。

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

# 复用已经构建好的二进制（不重新 go build）
SKIP_BUILD=1 OUT=/tmp/opencode/p8-final bench/regression/run.sh
```

脚本会：

1. 从当前工作树构建 `agent-runtime-current`；
2. 用 `git worktree add --detach` 把 `BASELINE_REF` 检出到 `$OUT/build/agent-runtime`，
   构建 `agent-runtime-baseline`，然后移除 worktree；
3. 逐轮交替跑 `create-64`、`stream-1`、`stream-8`、`stream-32`，以及 current 的
   `stream-8-shipped-default`；
4. 用 `bench/regression/merge.py` 合并每轮单 trial JSON；
5. 用 `bench/regression/summarize.py` 生成 `$OUT/summary.md`。

> `go.mod` 有 `replace medivhc/tracekit => ../tracekit`。脚本会在
> `$OUT/build/tracekit` 建一个指向仓库父目录 `tracekit` 的软链；若你的检出不在
> `agent-runtime`/`tracekit` 同级，设置 `TRACEKIT_DIR=/path/to/tracekit`。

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
`metrics_median`（轮间中位数）和 `throughput_per_s`。

---

## 6. 限制

- **共享主机**：负载 3.5–5.3，swap 用满，其他 worker 会突发占用 CPU；绝对数字不能当 SLA。
  已用 5 轮交替 + 中位数降低漂移，但跨天比较仍应重跑。
- **合成 provider**：mock 的 10 ms 首 token + 20×2 ms 增量是固定的，不模拟真实网络、
  首包排队、tokenizer 或工具调用；它测的是运行时在同等上游时序下的开销。
- **未做 CPU 绑核**：为了让 HTTP server、mock、SQLite 和 GC 的调度保持真实，没有用
  `taskset`；代价是噪声更大。
- **create 对照的差异包含功能差异**：current 每 create 多一条审计事件，这是有意的产品行为；
  本基准把它作为“端点成本”记录，而不是把它当作纯实现退化。
- **工具循环未覆盖**：P8 只回答首 token 与并发吞吐；工具调用延迟见 P5 的
  `bench/loadtest` 结果。

---

## 7. 变更记录

- **P8（2026-12-12）**：新增 `bench/regression` 外部 HTTP 压测器与 `run.sh`，
  记录 v0.4.0 vs current main 的 TTFT/并发吞吐，补充 v0.2.0 create-only 对照，
  并记录 P7 默认配额下的单客户端表现。
- 实测时 current 为 `b61e568`（`0.6.0-dev`）。随后 `origin/main` 前进到
  `92a7a17`（v0.7.0 release），两者运行时差异只有 `internal/buildinfo` 的版本号，
  因此本文数字对 v0.7.0 同样成立；分支已 rebase 到 `92a7a17`。
