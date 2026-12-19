# v0.7.0 产品视角验收报告（P9）

> 验收对象：`72176eb`（`Merge p8-bench-regression into main`，`VERSION=0.7.0`）
> 验收日期：2026-12-12（UTC 05:17–05:19）
> 分支：`p9-product-acceptance`（基于 `origin/main`）
> 结论：**通过**。安装/诊断、HTTP + SSE + 工具 + 审计、GA 安全面、严格契约测试
> 全部通过；性能基线见 [`docs/benchmarks.md`](./benchmarks.md)。
>
> 本文是**可执行证据的快照**，不替代 [`docs/ga-checklist.md`](./ga-checklist.md)
> 的人工签字，也不替代真实模型/真实网络下的用户验收。

---

## 1. 验收结论

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 安装、版本、诊断 | `make quickstart` | **PASS** | `doctor` 必需项全过，schema v2，token 0600 |
| HTTP + SSE + 工具 + 审计 | `make acceptance` | **PASS（12/12 checks）** | `acceptance-report.{json,md}`（本次实际在 `/tmp/opencode/p9-out/acceptance/`） |
| GA 安全面 / 多客户端 / 配额 / 轮换 | `make release-demo` | **PASS（18/18 checks）**，`expected output: MATCH` | `out/release-demo/release-demo.json` |
| 严格契约套件 | `AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract\|Fail' -count=1` | **ok** | `internal/api` 5.4s |
| 首 token / 并发吞吐 | `TRIALS=5 bench/regression/run.sh` | **已测量** | [`docs/benchmarks.md`](./benchmarks.md) |

产品视角的一句话结论：

- **单用户和 8 并发小团队场景可以按 v0.7.0 交付**：首 token P50 相对 v0.4.0 仅
  +2.8% / +4.6%，在共享主机噪声内。
- **32 并发扇出需要按场景评估**：P50 TTFT 从 52.5 ms 升到 88.0 ms，但 P95 从
  112.4 ms 降到 95.7 ms，长尾更稳；吞吐下降约 15%。
- **创建会话是当前最明显的成本点**：相对 v0.4.0 吞吐下降约 77%，原因是每次
  `POST /v1/sessions` 都写 `session.create` 审计事件。审计链是 GA 的产品能力，
  因此这是“可审计性换吞吐”的已知取舍，不是存储层故障。

---

## 2. 环境与方法

| 项 | 值 |
|---|---|
| 主机 | `xc-pc-linux`，共享开发机（非独占） |
| CPU / 内存 | Intel i7-12700，20 逻辑 CPU / 31 GiB |
| OS / 内核 | Linux 5.15.0-139-generic x86_64 |
| Go | `go1.23.1 linux/amd64`（模块声明 `go 1.22`） |
| 被测 commit | `72176eb` |
| 版本 | `VERSION=0.7.0`；release 构建注入 `0.7.0 (72176eb)`，schema v2 |
| Provider | 仓库自带确定性 mock OpenAI 服务；**无 API key、无外网** |
| 采集时负载 | `load average` ≈ 1.4–3.2；期间有其他 worker 突发 |

验收脚本会自行构建真实二进制、启动真实 `agent-runtime serve`、真实 SQLite 和
真实 HTTP/SSE 栈；mock 只替代上游模型。因此覆盖的是路由、鉴权、状态机、落盘、
SSE hub、工具执行和审计链，而不是 mock 出来的 HTTP 层。

为避免与其他并行 worker 抢端口，本次使用非默认端口：

```bash
export PATH=/usr/local/go/bin:$PATH

# 1) 安装 / 诊断
make quickstart

# 2) 严格契约
AGENT_RUNTIME_CONTRACT_STRICT=1 \
  go test ./internal/api -run 'Contract|Fail' -count=1

# 3) 一键验收（API + SSE 断线重连 + 工具 + 审计）
ACCEPTANCE_OUT=out/acceptance \
ACCEPTANCE_AGENT_PORT=17619 ACCEPTANCE_MOCK_PORT=17620 \
  make acceptance

# 4) GA 发布演示（多客户端 / 配额 / 令牌轮换）
RELEASE_DEMO_AGENT_PORT=17629 RELEASE_DEMO_MOCK_PORT=17630 \
  make release-demo

# 5) 性能基线（5 轮交替）
TRIALS=5 bench/regression/run.sh
```

> `release-demo` 的 `--check` 会把报告路径写进摘要并与
> `examples/release-demo/expected-output.txt` 逐行比较。若设置
> `RELEASE_DEMO_OUT` 到非默认目录，18 项检查仍会通过，但路径行会不同、
> `expected output: MISMATCH`，这是预期行为；要跑 `--check` 请使用默认
> `out/release-demo`。

---

## 3. 用户旅程验收

### J1 安装、版本与诊断

`make quickstart` 按 README 的安装路径构建并执行 `version` / `doctor`：

```text
0.7.0-dev
[ok]   config loaded
[ok]   database: sqlite ok, schema v2
[ok]   api token: .../api-token (1 token(s), 1 client(s))
[ok]   workspace_root: ...
[warn] provider: not configured; serve runs recovery-only and `run` will refuse to start
[warn] sandbox: disabled; tools run without process isolation
quickstart: PASS
```

`0.7.0-dev` 是普通 `go build` 的默认版本号；release 构建会通过 ldflags 注入
`0.7.0 (<commit>)`。两条 warning 是未配置 provider / 未启用沙箱时的预期提示，
不是失败项。token 文件权限验证为 `600`。

### J2 鉴权与多客户端隔离

`make release-demo` 覆盖：

- 默认 token 文件权限 `0600`；
- 无 Authorization 请求返回 `401`；
- `client_id:token` 多客户端 token（`default` + `ci`）均可鉴权；
- 用 `ci` 创建的会话，`client_id` 归属正确。

结果：全部 PASS。

### J3 会话、流式首 token 与工具循环

`make acceptance` 用真实 turn loop 跑通：

```text
session.create  PASS
turn.submit     PASS
sse.first_delta PASS  id=5
turn.completed  PASS
messages        PASS  4 messages
workspace       PASS  hello.txt: "hello from agent-runtime demo"
```

模型回复经 `write_file` 工具落盘，最终文本为：

```text
已写入 hello.txt（agent-runtime demo），并已通过 write_file 工具落盘。
```

说明：模型增量经 SSE 实时到达，工具调用完成后再继续同一 turn，最终消息和
工作区产物一致。

### J4 SSE 断线续传

验收客户端在首个 delta 后主动断开，再用 `Last-Event-ID` 重连：

| 观测 | 值 |
|---|---|
| First event id | 5 |
| Last event id | 8 |
| Events before break | 5 |
| Replayed events | 3（ids 6..8） |
| Replay truncated | false |
| Reconstructed text | 与最终 assistant 消息完全一致 |

结果：PASS。未出现缺口或重复；未触发截断标记。

### J5 持久化、usage 与审计链

- `messages`：4 条消息，assistant 文本与 SSE 重建结果一致；
- `usage`：release demo 断言已记录；
- `audit.list`：6 条事件覆盖完整 turn 生命周期；
- `audit.verify`：哈希链校验通过，共检查 17 条事件。

结果：PASS。

### J6 每客户端配额与资源释放

`make release-demo` 对 `max_concurrent_requests_per_client` 做了正反两面验证：

| 检查 | 结果 |
|---|---|
| 超限请求返回 `429 client_quota_exceeded` | PASS |
| 另一个客户端配额不受影响 | PASS |
| SSE 断开后 HTTP 配额立即释放 | PASS |

结果：PASS。配额按客户端隔离，且不会因流式连接泄漏槽位。

### J7 发布元数据与令牌轮换

- `GET /v1/version` 返回 `schema_version=2`，与构建元数据一致；
- `token rotate` 的 overlap 窗口内旧 token 仍有效；
- `keep=1` 后旧 token 被退休。

结果：PASS。

### J8 性能与容量

5 轮 baseline/current 逐轮交替的中位数（完整方法与轮间范围见
[`docs/benchmarks.md`](./benchmarks.md)）：

| 场景 | 指标 | v0.4.0 baseline | v0.7.0 current | 变化 |
|---|---|---:|---:|---:|
| 单会话流式 | TTFT P50 | 11.87 ms | 12.20 ms | +2.8% |
| 8 并发流式 | TTFT P50 | 19.13 ms | 20.01 ms | +4.6% |
| 8 并发流式 | 吞吐 P50 | 125.0 turns/s | 121.5 turns/s | -2.8% |
| 32 并发流式 | TTFT P50 | 52.48 ms | 88.02 ms | +67.7% |
| 32 并发流式 | TTFT P95 | 112.42 ms | 95.68 ms | **-14.9%** |
| 32 并发流式 | 吞吐 P50 | 202.2 turns/s | 171.5 turns/s | -15.1% |
| 会话创建（64 / 16 并发） | 吞吐 P50 | 4561.7 creates/s | 1055.8 creates/s | -76.9% |
| 会话创建（64 / 16 并发） | P95 | 4.90 ms | 48.65 ms | +893% |

产品解读：

- **交互式 1:1 / 小团队 8 并发**：首 token 无明显回归，可以直接按 v0.7.0 交付。
- **32 并发扇出**：中位延迟上移，但 P95 更紧；适合“总量优先、长尾稳定”的批处理，
  不适合把 P50 作为硬 SLA 的实时场景。
- **创建密集的 onboarding / 多租户批量建会话**：约 1k creates/s，且 P95 明显变长。
  这是审计事件带来的成本；如果产品目标是更高的创建速率，需要单独立项优化审计写路径，
  不应在本报告中被当作“已解决”。
- P7 默认配额（全局 8、每客户端 4 sessions / 16 requests）下单客户端 8 并发吞吐
  约 67.7 turns/s，是策略选择，不是运行时回归。

---

## 4. 检查明细

### 4.1 `make acceptance`：12/12

| Check | Result | Detail |
|---|---|---|
| healthz | PASS | `GET /v1/healthz` returned ok |
| version | PASS | `0.7.0 (72176eb)` schema v2 |
| session.create | PASS | `ses_c2723e35...` |
| turn.submit | PASS | `turn_1fd24db6...` |
| sse.first_delta | PASS | `id=5` |
| sse.break | PASS | 首个 delta 后主动断开 |
| turn.completed | PASS | 同一 turn 完成 |
| sse.reconnect | PASS | `Last-Event-ID=5` 回放 3 条，ids 6..8 |
| messages | PASS | 4 条消息，assistant 文本一致 |
| workspace | PASS | `hello.txt` 内容正确 |
| audit.list | PASS | 6 条事件覆盖 turn 生命周期 |
| audit.verify | PASS | 哈希链通过，17 条事件 |

### 4.2 `make release-demo`：18/18

分组结果：

- build/start：version、healthz、token 0600、401、schema v2；
- multi-client：`ci` token 可鉴权、会话归属 `ci`；
- turn/SSE：`turn.finished`、`write_file` 产物、assistant 落库、usage、审计链；
- quota：429 `client_quota_exceeded`、其他客户端独立、断连释放；
- rotation：overlap 内旧 token 有效、`keep=1` 退休旧 token；
- report：JSON 报告写出，`expected output: MATCH`。

### 4.3 严格契约

```text
AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run 'Contract|Fail' -count=1
ok  github.com/medivhc/agent-runtime/internal/api  5.385s
```

没有 skip 分支；鉴权、错误体、幂等冲突、SSE、工具循环、审计等契约项均执行。

---

## 5. 未覆盖与风险

| 风险 | 说明 | 建议 |
|---|---|---|
| 真实模型差异 | 使用确定性 mock，不覆盖真实 provider 的首包排队、tokenizer、限流和网络抖动 | 上线前用目标 provider 做小流量金丝雀 |
| 沙箱未在本轮启用 | acceptance / release-demo 均设置 `sandbox.enabled=false`；沙箱行为由单测和 `examples/demo` 覆盖 | 目标环境启用后补一次带 Landlock/rlimit 的验收 |
| 单机单进程 | 未覆盖多实例、共享 SQLite、反向代理/多副本 | 水平扩展前做多进程与代理场景压测 |
| 性能绝对值 | 共享主机、负载波动；P8 已用 5 轮交替 + 中位数降低偏差 | 跨天/跨机器比较时重跑 `bench/regression` |
| 创建吞吐 | 相对 v0.4.0 下降约 77%，P95 约 49 ms | 若创建是主路径，单独立项优化审计写路径 |
| 并发幂等 | 现有契约覆盖同 key 不同 body 的 `409`，本轮未专门压测并发同 key 竞态 | 增加并发 idempotency 压测/契约用例 |
| 长稳 | 已提供有界 `make soak`（RSS/SQLite WAL 阈值、审计链、优雅退出）；24h 连续运行仍需按运维周期在目标环境执行 | 用 `SOAK_TURNS=0 SOAK_DURATION=24h` 运行 [`scripts/soak-smoke.sh`](../scripts/soak-smoke.sh)，归档 `out/soak*/soak-report.{json,md}`；回归集成补充入口见 [`bench/soak/README.md`](../bench/soak/README.md) |

---

## 6. 产物与复现

本次验收产物（`out/` 已被 `.gitignore` 忽略，不随分支提交）：

```text
# make acceptance（本次用 ACCEPTANCE_OUT 指到 /tmp）
/tmp/opencode/p9-out/acceptance/
  acceptance-report.json
  acceptance-report.md

# make release-demo（默认 out/release-demo）
out/release-demo/
  release-demo.json
  release-demo-summary.txt
```

复现时注意：

1. `make acceptance` 默认端口 `17419/17420`，冲突时用
   `ACCEPTANCE_AGENT_PORT` / `ACCEPTANCE_MOCK_PORT`。
2. `make release-demo` 默认端口 `17519/17520`，冲突时用
   `RELEASE_DEMO_AGENT_PORT` / `RELEASE_DEMO_MOCK_PORT`。
3. `release-demo --check` 需要默认输出目录；自定义 `RELEASE_DEMO_OUT` 会导致
   摘要中的报告路径不同，从而 `MISMATCH`。
4. 性能基线单独运行 `TRIALS=5 bench/regression/run.sh`，其结果目录默认在
   `/tmp/opencode/p8-bench-results`。

---

## 7. 结论与建议

在 `72176eb` 上，v0.7.0 的**产品可执行路径**已经闭环：安装诊断、鉴权、多客户端、
会话与流式 turn、工具落盘、SSE 断线续传、usage、审计链、配额与令牌轮换均有真实
进程级证据。严格契约测试全绿，性能回归有可复现基线和明确的取舍记录。

建议：

1. 将本报告与 `out/acceptance/acceptance-report.json`、
   `out/release-demo/release-demo.json`、`docs/benchmarks.md` 一起归档到发布记录。
2. 真实 provider 和启用沙箱的目标环境各补一次小流量验收。
3. 若创建会话是核心路径，单独立项处理审计写吞吐；不要把它误判为存储层回归。
4. 对 32 并发扇出场景，以 P95/P99 和总吞吐作为验收指标，不只看 P50。

---

## 8. P48/P49 长稳工具补充（2026-12-19）

P48 新增黑盒长稳工具 [`bench/soak`](../bench/soak/README.md) 与包装脚本
[`scripts/soak-smoke.sh`](../scripts/soak-smoke.sh)（`make soak`），用于观测内存增长
与 SQLite 文件膨胀，并验证长稳运行后的审计链和优雅退出。它只通过公开 HTTP API
驱动真实的 `agent-runtime serve` 进程 + 临时 SQLite，不 import 运行时内部包。

一次默认有界运行（`60 turns` / 2 workers / 12 sessions / 带 `write_file` 工具）：

| 指标 | 结果 |
|---|---|
| 结果 | **PASS**（11/11 checks） |
| 完成 turn / sessions | 60；12 创建 / 12 完成 / 12 工作区校验 |
| RSS baseline / peak / growth | 15.5 / 50.9 / 35.5 MiB（上限 512 / 128 MiB） |
| SQLite DB / WAL max | 1.2 MiB / 16.1 MiB（WAL 上限 64 MiB；checkpoint 后保持有界） |
| `/v1/healthz` | 10 次采样 0 失败 |
| `GET /v1/audit/verify` | `ok=true` |
| SIGTERM 优雅退出 | 64.7 ms |

该项关闭了“长稳完全未测”的风险，但**不替代 24h soak**：24h 连续运行、真实模型
负载与目标环境（含沙箱）仍按 GA 清单在发布前单独执行并归档报告。

P48 两条并行分支合并后还保留了回归集成补充入口 `bench/soak/run.sh` →
`bench/regression -mode soak`（逐样本 RSS/fd/DB/WAL/SHM 时间序列与可选增长阈值，
不校验工作区和 SIGTERM）。P49 在合入后的 `main`（`94fb47b`）上串行复跑两者：

- `make soak`：**PASS 11/11**，60 turns / 12 sessions，RSS baseline→peak 43.8→46.3 MiB
  （增长 2.5 MiB），WAL max 16.1 MiB，health 4/0，audit `ok=true`，SIGTERM 114.2 ms；
- `bench/soak/run.sh`（8s 冒烟）：**PASS**，316 ops（308 turns + 8 sessions），0 错误，
  audit `checked=1555`，RSS 15.3→62.0 MiB、SQLite+WAL+SHM 0.3→21.6 MiB（8 秒数字
  仅用于验证工具，不作 24h 泄漏率）。

GA 默认入口与归档文件名已统一为 `make soak` / `scripts/soak-smoke.sh` 和
`out/soak*/soak-report.{json,md}`；完整复测数据、命令与入口对照见
[`docs/benchmarks.md`](./benchmarks.md) §19。

## 9. P50 验收与基准上下文复测（2026-12-19）

在 `origin/main` `ae111dd` 上以无同机并发任务的方式串行复跑可自动化的验收入口
（共享开发机仍有其他 worker 负载，长稳与性能结论仍以目标部署和低负载窗口为准）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 安装 / 版本 / 诊断 | `make quickstart` | **PASS** | `doctor` 必需项通过，schema v3，token `0600` |
| HTTP + SSE 断线重连 + 工具 + 审计 | `make acceptance` | **PASS（12/12 checks）** | `out/acceptance/acceptance-report.{json,md}`；SSE 重放 3 条事件 |
| 多客户端 / 配额 / 令牌轮换 / 发布演示 | `make release-demo` | **PASS（18 checks）**，`expected output: MATCH` | `out/release-demo/release-demo.json` |
| 基准元数据与刷新脚本 | `SAMPLES=20 BLOCKS=4 bench/regression/refresh.sh` | 已复测（高负载上下文） | JSON `metadata.load_avg_start/end`（见 [`docs/benchmarks.md`](./benchmarks.md) §20） |

P50 只扩展 `bench/regression` 的 JSON 元数据（`finished_at`、`load_avg_start`、
`load_avg_end`）并补全基准/脚本文档与一致性测试，未修改运行时。本轮 20 样本
`refresh.sh` 的负载均值约 17/8/4.7，仅用于验证元数据与脚本，不作为回归判定；
正式性能复测需在较低负载窗口重跑并引用 JSON 中记录的 `load_avg_*`。

## 10. P51 I2 标准接口验收与基准/长稳对齐（2026-12-19）

> 分支：`p51-par-docs-acceptance`（基于 `origin/main` `875eb16`）
> 范围：验收客户端覆盖 I2 公开标准接口、soak 增加标准接口检查与负载上下文、
> 基准/长稳/验收文档与一致性测试对齐；不修改运行时。

P50 合入的 I2 公开接口（无需 Bearer token：`GET /healthz`、`GET /version`、
`GET /metrics?format=json`、`GET /api/trace/tail?lines=N`）在 P51 进入黑盒验收和
有界长稳：`examples/acceptance` 新增 4 项检查，默认验收从 12 项变为 16 项，沙箱
验收从 15 项变为 19 项；`bench/soak` 结束时校验上述 4 个公开端点（`standard_endpoints`
检查），并在 JSON 报告顶层记录 Linux `/proc/loadavg` 的 `load_avg_start` /
`load_avg_end`，与 `bench/regression` 的共享主机负载上下文口径一致。

本轮在 `875eb16` 上串行复跑（无同机自建并发任务；共享开发机仍有其他 worker 负载
约 3.4–4.0）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 安装 / 版本 / 诊断 | `make quickstart` | **PASS** | schema v3，token `0600` |
| HTTP + SSE + 审计 + I2 标准接口 | `make acceptance` | **PASS（16/16 checks）** | `out/acceptance/acceptance-report.json`；新增 `standard.healthz` / `standard.version` / `standard.metrics` / `standard.trace_tail` 全过，SSE 重放 3 条事件（ids 6..8） |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 make acceptance` | **PASS（19/19 checks）** | 沙箱三项 + 4 项 I2 标准接口检查通过 |
| 多客户端 / 配额 / 令牌轮换 / 发布演示 | `make release-demo` | **PASS（18 checks）**，`expected output: MATCH` | `out/release-demo/release-demo.json` |
| 有界默认长稳 | `SOAK_OUT=/tmp/opencode/p51-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions，RSS 43.5→47.1 MiB（增长 3.6 MiB），WAL max 16.1 MiB，`load_avg_start/end=[4.01,3.46,2.89]`，`standard_endpoints` PASS，SIGTERM 116.8 ms |
| 回归集成长稳冒烟 | `OUT=/tmp/opencode/p51-regression-soak DURATION=8s WORKERS=4 bench/soak/run.sh` | **PASS** | 8.6 s / 10 样本，423 turns + 12 sessions，0 错误，audit `checked=2139`，`load_avg_start=[3.63,3.40,2.88]` → `end=[3.47,3.37,2.87]` |
| 基准上下文复测 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p51-refresh bench/regression/refresh.sh` | 已复测（shared-host 负载约 3.4–3.5） | `cold_start 50.402 ms` / `dispatch 1.080 ms` / `context_assembly 0.789 ms`（20 样本中位数，仅验证工具与上下文记录，不作低负载回归判定） |

`internal/docs` 新增 `TestStandardInterfacesDocsAndAcceptance`，校验公开 I2 端点同时
出现在 `docs/API.md`、`docs/observability.md`、验收客户端/Runbook 与 soak 文档中；
`TestBenchmarkDocsMatchFlagsAndEnv` 同时检查 `bench/soak/README.md` 记录
`load_avg_start` / `load_avg_end`。完整基准数据见
[`docs/benchmarks.md`](./benchmarks.md) §21。

## 11. P52 基准与 soak 二轮复测（2026-12-19）

> 分支：`p52-par-bench-soak`（基于 `origin/main` `6f2202d`）
> 范围：仅串行实测、刷新 `docs/benchmarks.md` 与 soak 证据，不修改运行时。

在 P51 合入后的 `6f2202d` 上按顺序执行三项，无同机自建并发任务；共享开发机仍有
其他 worker 活动，故每项都保留 `/proc/loadavg` 上下文，作为有界二轮基线而非
低负载回归判定：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 冷启动 / 派发 / 上下文装配刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p52-refresh bench/regression/refresh.sh` | **完成（20 样本）**，load 约 8.15–8.17 | `cold_start 73.449 ms` / `dispatch 1.391 ms` / `context_assembly 0.915 ms`；`metadata.load_avg_start/end` 见 [`docs/benchmarks.md`](./benchmarks.md) §22.1 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p52-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions，`standard_endpoints` **PASS**（4 个 I2 公开端点），RSS 39.3→47.6 MiB（增长 8.3 MiB），WAL max 16.1 MiB，health 6/0，audit `ok=true`，SIGTERM 38.0 ms；`load_avg` 11.43/5.91/3.98 → 12.43/6.21/4.09；报告 `/tmp/opencode/p52-soak/soak-report.{json,md}` |
| 回归集成长稳（30s） | `OUT=/tmp/opencode/p52-regression-soak bench/soak/run.sh` | **PASS** | 30.1 s / 32 样本，1168 ops（1144 turns + 24 sessions），0 错误，audit `checked=5768`、`broken_seq=0`，吞吐 38.85 ops/s，RSS 16.17→79.03 MiB，SQLite+WAL+SHM 0.27→40.30 MiB，`load_avg` 12.00/6.22/4.10 → 9.91/6.29/4.20；报告 `/tmp/opencode/p52-regression-soak/soak-report.md` + `soak.json` |

`bench/soak`（默认入口）在结束时无 token 校验 `GET /healthz`、`GET /version`、
`GET /metrics?format=json` 与 `GET /api/trace/tail?lines=5`，本次二轮 `make soak`
的 `standard_endpoints` 检查为 PASS；`bench/soak/run.sh` 仍作为回归集成的逐样本
资源曲线补充，按文档分工不做该检查。完整数据、命令与负载窗口见
[`docs/benchmarks.md`](./benchmarks.md) §22。

## 12. P52 I2 加固验收矩阵与文档同步（2026-12-19）

> 分支：`p52-par-acceptance`（基于 `origin/main` `1e15b63`，已含 P51 加固 `243aabd` 与
> P52 基准/soak 二轮 `1e15b63`）· 范围：补验收用例、同步验收/soak/基准文档，不改运行时。

P51 加固后的公开 I2 契约已进入黑盒验收矩阵：`examples/acceptance` 在既有 4 项
标准接口检查上新增 3 项，并在原有检查内断言成功响应头：

| 验收项 | 覆盖契约 |
|---|---|
| `standard.healthz` / `standard.version` | 无 Bearer token；字段集合/版本一致性；`Cache-Control: no-store`、`X-Content-Type-Options: nosniff` |
| `standard.metrics` | `?format=json` 汇总字段、`requests_total >= 1`、JSON Content-Type 与加固响应头 |
| `standard.trace_tail` | `text/plain`、`lines=5` 返回合法 NDJSON 且行数受限 |
| `standard.methods` | `POST /healthz`、`/version`、`/api/trace/tail`、`/metrics` 均返回统一 JSON `405 method_not_allowed`、`Allow: GET` 与加固响应头 |
| `standard.metrics_aliases` | 默认、`?format=prometheus`、`?format=TEXT`、带空白 `?format=%20text%20` 文本完全相同；非法 `format=xml` -> `400 invalid_request` |
| `standard.trace_validation` | `lines=1/5000`、空 `lines` 默认、`limit=1`、`lines=1&limit=9999` 均合法 NDJSON；`0/-1/5001/abc`、`limit=abc`、非法 `lines` 优先于合法 `limit` -> `400 invalid_request` |

当前验收计数：默认 `make acceptance` **PASS（19/19 checks）**，沙箱
`ACCEPTANCE_SANDBOX=1 make acceptance` **PASS（22/22 checks）**。本轮在最新 main
`1e15b63` 上串行执行（无同机自建并发任务；共享主机 load 约 6–7）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p52-acceptance-default make acceptance` | **PASS（19/19 checks）** | 7 项 I2 检查全过；SSE 重放 3 条事件（ids 6..8）；`/tmp/opencode/p52-acceptance-default/acceptance-report.{json,md}` |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 ACCEPTANCE_OUT=/tmp/opencode/p52-acceptance-sandbox ACCEPTANCE_AGENT_PORT=17619 ACCEPTANCE_MOCK_PORT=17620 make acceptance` | **PASS（22/22 checks）** | 沙箱 allow/deny/audit 三项 + 7 项 I2 检查全过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p52acc-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions；`standard_endpoints` 覆盖成功字段、加固响应头、NDJSON 与 405；RSS 43.0→46.2 MiB（增长 3.2 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 114.8 ms；`load_avg` 7.02/3.78/2.75；`/tmp/opencode/p52acc-soak/soak-report.{json,md}` |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p52acc-refresh bench/regression/refresh.sh` | **完成（20 样本）** | load `6.17/3.79/2.78 → 6.00/3.80/2.79`；`cold_start 48.490 ms`、`dispatch 1.213 ms`、`context_assembly 0.784 ms`；仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`bench/soak` 的 `verifyStandardEndpoints` 同步校验 4 个公开端点的加固响应头、
trace tail 合法 NDJSON 以及全部路径的 `405 + Allow: GET`，因此 `standard_endpoints`
检查现已覆盖 P51 加固语义。完整基准/soak 数据与负载窗口见
[`docs/benchmarks.md`](./benchmarks.md) §23。

## 13. P53 凭据代理黑盒验收与最新 main 同步（2026-12-19）

> 分支：`p53-par-acceptance`（基于 `origin/main` `81b27bd`，已含 P52 credential
> proxy W-14）· 范围：新增凭据代理验收场景、文档与一致性测试，刷新基准/soak
> 证据，不修改运行时。

P52 的凭据代理与硬化能力进入黑盒验收：`examples/acceptance` 新增
`ACCEPTANCE_CREDENTIALS=1` 模式，启动 `examples/acceptance/mock-cred` 提供的本地假
nexus vault（实现 `GetSecret`、`Connect-Protocol-Version: 1` 与
`X-Nexus-Loopback-Token` 校验，并以 `0600` 写入 `daemon.json` / `control-token`）
和受保护 HTTP 目标，通过真实 `agent-runtime serve` 驱动 `http_request` 工具调用。
检查项如下：

| 验收项 | 覆盖契约 |
|---|---|
| `credential.inject` | scope 允许的 `GET /v1/allowed` 由运行时注入 `Authorization: Bearer <secret>`；目标 1/0/0 命中（allowed/forbidden/unauthorized）；工具结果剥离 `Set-Cookie` |
| `credential.scope_denied` | `GET /v1/forbidden` 在出口前被 lease scope 拒绝（`credential scope denied`）；目标 0 命中 |
| `credential.lease_denied` | 未配置凭据 `acceptance-missing` 在工具调用前 fail-closed（`credential_invalid` / `unknown credential`）；目标 0 命中 |
| `credential.private_target_denied` | 无凭据访问 loopback 目标被拒（`private or loopback`）；目标 0 命中 |
| `credential.audit` | 审计含 `cred.lease.issued`/`revoked` 各 2 次且 lease id 对应；`cred.use` 含 ok + `scope_denied`；`cred.lease.denied` 含 `credential_not_configured` |
| `credential.secret_safe` | 测试秘密值不出现在 SSE 文本、消息、工具结果、审计 detail；脚本另对 server/mock/vault 日志与 JSON/Markdown 报告做 grep 断言 |

当前验收计数：默认 `make acceptance` **PASS（19/19 checks）**，沙箱
`ACCEPTANCE_SANDBOX=1 make acceptance` **PASS（22/22 checks）**，凭据代理
`ACCEPTANCE_CREDENTIALS=1 make acceptance` **PASS（25/25 checks）**。本轮在最新
main `81b27bd` 上串行执行（无同机自建并发任务；共享主机负载较高，`/proc/loadavg`
约 10.6–11.9）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p53-acceptance-default ACCEPTANCE_AGENT_PORT=18519 ACCEPTANCE_MOCK_PORT=18520 bash examples/acceptance/run.sh` | **PASS（19/19 checks）** | 7 项 I2 检查全过；SSE 重放 3 条事件；`/tmp/opencode/p53-acceptance-default/acceptance-report.{json,md}` |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 ACCEPTANCE_OUT=/tmp/opencode/p53-acceptance-sandbox ACCEPTANCE_AGENT_PORT=18619 ACCEPTANCE_MOCK_PORT=18620 bash examples/acceptance/run.sh` | **PASS（22/22 checks）** | 沙箱 allow/deny/audit 三项 + 7 项 I2 检查 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 ACCEPTANCE_OUT=/tmp/opencode/p53-acceptance-cred ACCEPTANCE_AGENT_PORT=18719 ACCEPTANCE_MOCK_PORT=18720 ACCEPTANCE_CRED_VAULT_PORT=18721 ACCEPTANCE_CRED_TARGET_PORT=18722 bash examples/acceptance/run.sh` | **PASS（25/25 checks）** | 6 项凭据代理检查 + 19 项基线全过；`cred.lease.issued=2 revoked=2`、`cred.use` ok+scope_denied、秘密值不在日志/报告/消息/审计 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p53-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions；`standard_endpoints` PASS；RSS 43.4→47.5 MiB（增长 4.1 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 26.6 ms；`load_avg` 11.86/10.70/6.57 → 11.23/10.59/6.55；`/tmp/opencode/p53-soak/soak-report.{json,md}` |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p53-refresh bench/regression/refresh.sh` | **完成（20 样本）** | load `11.23/10.59/6.55 → 10.73/10.50/6.54`；`cold_start 45.730 ms`、`dispatch 1.255 ms`、`context_assembly 0.816 ms`；仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestCredentialProxyDocsAndAcceptance`，锁定验收客户端/Runbook、
假 vault/目标、mock 场景与文档中的凭据代理证据标记。完整基准/soak 数据与负载窗口见
[`docs/benchmarks.md`](./benchmarks.md) §24。

## 14. P54 数据保留与离线 `gc` 验收矩阵（2026-12-19）

> 分支：`p54-par-acceptance`（基于 `origin/main` `051c2fc`，已含 P53 数据保留与离线
> `gc`）· 范围：把 P53 数据保留/`gc` 纳入黑盒验收矩阵，补验收用例、文档与一致性
> 测试，刷新基准/soak 证据；不修改运行时。

P53 的离线数据保留命令已进入 `examples/acceptance` 默认流程：在线阶段（API + SSE
断线重连 + 工具 + 审计）结束后，脚本先向 `serve` 发送 `SIGTERM` 并等待退出（避免
运行中的审计 logger 与 `gc` 并发写链），再由 `examples/acceptance/gc-check` 对同一个
真实 SQLite / 配置文件调用真实 `agent-runtime gc` CLI。离线阶段把在线验收会话
`updated_at` 调整到 72 小时前，并准备受保护的新会话、过期 complete/pending 幂等键、
未过期幂等键与凭据 lease 记录，随后追加 5 项检查：

| 验收项 | 覆盖契约 |
|---|---|
| `gc.dry_run` | `--session-retention 24h --dry-run --json` 报告 1 个待删会话、5 类子表计数与 2 条过期幂等键；会话/子表/幂等键/audit/lease 均不变，不写审计 |
| `gc.session_purge` | 实际 `gc --config ... --session-retention 24h --json` 删除过期验收会话并级联清理 turns/messages/tool_calls/sandbox_runs/provider_calls；未过期的受保护会话保留 |
| `gc.idempotency` | 过期 complete/pending 幂等键被删除，未过期键保留 |
| `gc.compliance_retention` | `audit_events` 与 `credential_leases` 不裁剪；追加 `session.delete`（retention/cutoff/子行计数）与 `gc.run`（`audit_events_retained=true`、`credential_leases_retained=true`） |
| `gc.audit_chain` | `gc` 写入后审计哈希链 `ok=true`，检查条数为原条数 + 2 |

当前验收计数：默认 `make acceptance` **PASS（24/24 checks）**，沙箱
`ACCEPTANCE_SANDBOX=1 make acceptance` **PASS（27/27 checks）**，凭据代理
`ACCEPTANCE_CREDENTIALS=1 make acceptance` **PASS（30/30 checks）**；三种模式都包含
上述 5 项离线 `gc` 检查。本轮在 `051c2fc` 上串行执行（无同机自建并发任务；共享主机
负载较高，`/proc/loadavg` 约 24–29）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p54-acceptance-default ACCEPTANCE_AGENT_PORT=18819 ACCEPTANCE_MOCK_PORT=18820 bash examples/acceptance/run.sh` | **PASS（24/24 checks）** | SSE 重放 3 条（ids 6..8）；`gc` 删除 1 会话（turns=1 messages=4 provider_calls=2）、清理 2 过期幂等键、audit 19→21、1 条 credential lease 保留、hash chain 21 条校验通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1 ...`（端口 18919/18920） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；`gc` 级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1 ...`（端口 19019/19020，vault/target 19021/19022） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；审计 35→37、2 条真实 credential lease 保留、秘密值仍未出现在日志/报告 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p54-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions；`standard_endpoints` PASS；RSS 15.9→52.2 MiB（增长 36.3 MiB），WAL max 16.1 MiB，health 10/0，audit `ok=true`，SIGTERM 103.4 ms；`load_avg` 25.51/12.81/6.21 → 25.15/12.95/6.29 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p54-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 153.372 ms`、`dispatch 1.159 ms`、`context_assembly 1.254 ms`；负载约 23.7–29.1，仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

验收报告新增 `gc` 布尔标记与 5 项 `gc.*` 检查表；`examples/acceptance/README.md`、
`docs/recovery.md` §3.3、`docs/ga-checklist.md` 与 `docs/benchmarks.md` §25 同步
数据保留语义、检查项与证据。本轮验收运行使用独立 `AGENT_TRACE_DIR` 避免共享
`./out` 历史 trace 段的干扰。完整基准/soak 数据与负载窗口见
[`docs/benchmarks.md`](./benchmarks.md) §25。

## 15. P55 MCP stdio 适配器验收矩阵（2026-12-19）

> 分支：`p55-par-acceptance`（基于 `origin/main` `c8a8f46`，已含 P54 MCP stdio 适配器
> 与离线 `gc`/数据保留验收）· 范围：把 P54 MCP 适配器同步进黑盒验收矩阵，补验收
> 用例、文档一致性测试与基准/soak 证据；不修改运行时。

`examples/acceptance/run.sh` 新增 `ACCEPTANCE_MCP=1` 模式（与沙箱/凭据模式互斥，
mock provider 走 `mcp` 场景），配置中通过 `mcp_servers.acceptance` 启动本地 stdio
fixture `examples/acceptance/mock-mcp`。fixture 实现换行分隔 JSON-RPC 2.0：
`initialize` 协商 `2024-11-05` 并声明 `tools` 能力，`tools/list` 返回 `ping` 与
`fail` 两个工具，`tools/call` 分别返回文本 `pong:<message>` 与
`isError=true` 的 `remote boom`。场景依次执行 `write_file`、
`mcp_acceptance_ping`（参数 `{"message":"hello-mcp"}`）、`mcp_acceptance_fail`，
在线阶段仍以 `SIGTERM` 停止 `serve` 后执行离线 `gc` 阶段；报告新增 `mcp` 布尔
标记与 `MCP adapter` Markdown 行（`gc-check` 重写报告时保留）。新增 3 项检查：

| 验收项 | 覆盖契约 |
|---|---|
| `mcp.tool_call` | `initialize` 握手 + `tools/list` 注册后，`mcp_acceptance_ping` 经 JSON Schema 参数校验转发 `tools/call`，MCP 文本内容回填为 `pong:hello-mcp` |
| `mcp.error` | `mcp_acceptance_fail` 的 `isError=true` 远程失败归一化为 error 结果（tool 内容 `remote boom`，审计 outcome=`error`） |
| `mcp.audit` | 两个 MCP 工具均记录 `tool.start`（ok）与 `tool.finish`，outcome 分别为 `ok` / `error` |

当前验收计数：默认 `make acceptance` **PASS（24/24 checks）**，沙箱
`ACCEPTANCE_SANDBOX=1` **PASS（27/27 checks）**，凭据代理 `ACCEPTANCE_CREDENTIALS=1`
**PASS（30/30 checks）**，MCP 模式 `ACCEPTANCE_MCP=1` **PASS（27/27 checks）**；
四种模式都包含 5 项离线 `gc` 检查。本轮在 `c8a8f46` 上串行执行（无同机自建并发
任务；共享开发机负载约 9–14）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 ACCEPTANCE_OUT=/tmp/opencode/p55-acceptance-mcp ACCEPTANCE_AGENT_PORT=19119 ACCEPTANCE_MOCK_PORT=19120 bash examples/acceptance/run.sh` | **PASS（27/27 checks）** | 3 项 `mcp.*` 全过（`pong:hello-mcp`、`remote boom`、ping=ok/fail=error 审计）；SSE 重放 3 条（ids 10..12）；`gc` 级联 turns=1 messages=8 tool_calls=0 provider_calls=4，audit 24→26、1 条 lease 保留、hash chain 26 条通过 |
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p55-acceptance-default`（端口 19219/19220） | **PASS（24/24 checks）** | 5 项 `gc.*`；`gc` 级联 messages=4/provider_calls=2，audit 19→21、hash chain 21 条通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1`（端口 19319/19320） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1`（端口 19419/19420，vault/target 19421/19422） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；2 条真实 lease 保留，audit 34→36、hash chain 36 条通过，秘密值仍未出现在日志/报告 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p55-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions（34.6 turns/s）；`standard_endpoints` PASS；RSS 42.9→47.9 MiB（增长 5.0 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 23.7 ms；`load_avg` 9.65/6.18/5.54 → 9.65/6.18/5.54 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p55-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 47.352 ms`、`dispatch 1.160 ms`、`context_assembly 0.891 ms`；load startup 9.65/6.18/5.54、dispatch 9.04/6.11/5.52 → 13.59/7.21/5.89，仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestMCPDocsAndAcceptance`，锁定 fixture、mock 场景、验收客户端、
`run.sh` 与 README/GA/产品验收/基准/变更记录中的 MCP 适配器证据标记。本轮验收运行使用
独立 `AGENT_TRACE_DIR` 避免共享 `./out` 历史 trace 段的干扰。完整基准/soak 数据与
负载窗口见 [`docs/benchmarks.md`](./benchmarks.md) §26。

## 16. P56 MCP stdio resources 验收矩阵（2026-12-19）

> 分支：`p56-par-acceptance`（基于 `origin/main` `915065c`，已含 P55 MCP stdio
> resources 能力与辅助工具）· 范围：把 P55 MCP resources 验收同步进黑盒验收矩阵，
> 补验收用例、文档一致性测试与基准/soak 证据；不修改运行时。

`examples/acceptance/mock-mcp` fixture 现声明 `tools` + `resources` 双能力并实现
`resources/list`（返回 `acceptance://greeting`）、`resources/templates/list`
（返回 `acceptance://{name}`）与 `resources/read`（对 `acceptance://greeting` 返回
文本 `hello resource` 与 base64 blob `AAECAw==`）。`mcp` mock 场景在原有
`write_file`、`mcp_acceptance_ping`、`mcp_acceptance_fail` 之后依次调用运行时注册的
resources 辅助工具 `mcp_acceptance_list_resources` 与
`mcp_acceptance_read_resource`（参数 `{"uri":"acceptance://greeting"}`）；在线阶段
仍以 `SIGTERM` 停止 `serve` 后执行离线 `gc` 阶段。新增 2 项检查（MCP 模式由
27 项增至 29 项）：

| 验收项 | 覆盖契约 |
|---|---|
| `mcp.resources_list` | `mcp_acceptance_list_resources` 汇总分页 `resources/list` 与 `resources/templates/list`，返回含 `acceptance://greeting`（name=`greeting`）与 `acceptance://{name}`（name=`acceptance-resource`）的 JSON |
| `mcp.resource_read` | `mcp_acceptance_read_resource` 调用 `resources/read`，文本 `hello resource` 直接回填，二进制 blob 保留 base64 `AAECAw==` 并带 `[binary resource acceptance://greeting/blob (application/octet-stream), base64 length 8]` 标记 |

`mcp.audit` 同步扩展为检查 4 个 MCP 工具的 `tool.start`（ok）与 `tool.finish`
（ping/helpers=`ok`、fail=`error`）。当前验收计数：默认 `make acceptance`
**PASS（24/24 checks）**，沙箱 `ACCEPTANCE_SANDBOX=1` **PASS（27/27 checks）**，
凭据代理 `ACCEPTANCE_CREDENTIALS=1` **PASS（30/30 checks）**，MCP 模式
`ACCEPTANCE_MCP=1` **PASS（29/29 checks）**；四种模式都包含 5 项离线 `gc` 检查。
本轮在 `915065c` 上串行执行（无同机自建并发任务；共享开发机负载约 3–5）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 ACCEPTANCE_OUT=/tmp/opencode/p56-acceptance-mcp ACCEPTANCE_AGENT_PORT=19519 ACCEPTANCE_MOCK_PORT=19520 bash examples/acceptance/run.sh` | **PASS（29/29 checks）** | 5 项 `mcp.*` 全过（resources 1 资源 + 1 模板、文本 + base64 blob 渲染、4 工具审计）；SSE 重放 3 条（ids 14..16）；`gc` 级联 turns=1 messages=12 provider_calls=6，audit 28→30、1 条 lease 保留、hash chain 30 条通过 |
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p56-acceptance-default`（端口 19619/19620） | **PASS（24/24 checks）** | 5 项 `gc.*`；`gc` 级联 messages=4/provider_calls=2，audit 20→22、hash chain 22 条通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1`（端口 19719/19720） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1`（端口 19819/19820，vault/target 19821/19822） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；2 条真实 lease 保留，audit 34→36、hash chain 36 条通过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p56-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions（32.7 turns/s，p50 45.8 ms / p95 168.1 ms）；`standard_endpoints` PASS；RSS 40.9→48.0 MiB（增长 7.1 MiB），WAL max 16.1 MiB，health 5/0，audit `ok=true`，SIGTERM 28.2 ms；`load_avg` 3.23/5.08/4.42 → 3.23/5.08/4.42 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p56-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 53.192 ms`、`dispatch 1.183 ms`、`context_assembly 0.787 ms`；load startup 4.26/5.26/4.48、dispatch 4.26/5.26/4.48 → 4.21/5.22/4.47，仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestMCPResourcesDocsAndAcceptance`，锁定 fixture 的 resources
协议方法、mock 场景、客户端 `mcp.resources_list`/`mcp.resource_read` 检查、审计 4 工具
校验与 README/GA/产品验收/基准/变更记录中的 P56 证据标记。本轮验收运行使用独立
`AGENT_TRACE_DIR` 避免共享 `./out` 历史 trace 段的干扰。完整基准/soak 数据与负载窗口
见 [`docs/benchmarks.md`](./benchmarks.md) §27。

## 17. P57 MCP stdio prompts 验收矩阵（2026-12-19）

> 分支：`p57-par-acceptance`（基于 `origin/main` `37119e1`，已含 P56 MCP stdio prompts
> 能力与辅助工具）· 范围：把 P56 MCP prompts 验收同步进黑盒验收矩阵，补验收用例、
> 文档一致性测试与基准/soak 证据；不修改运行时。

`examples/acceptance/mock-mcp` fixture 现声明 `tools` + `resources` + `prompts` 三能力，
在原有 resources 方法之外实现 `prompts/list`（返回 `review` 与 `media` 两个模板，
`review` 带 `path` 必填、`tone` 可选参数）与 `prompts/get`（`review` 按参数渲染文本、
`media` 渲染文本 + `image/png` 图片 + 嵌入二进制资源）。`mcp` mock 场景在原有 5 个
工具调用之后依次调用运行时注册的 prompts 辅助工具 `mcp_acceptance_list_prompts` 与
`mcp_acceptance_get_prompt`（`review` 带 `{"path":"hello.txt","tone":"brief"}`，`media`
带 `{"name":"media"}`）；在线阶段仍以 `SIGTERM` 停止 `serve` 后执行离线 `gc` 阶段。
新增 2 项检查（MCP 模式由 29 项增至 31 项）：

| 验收项 | 覆盖契约 |
|---|---|
| `mcp.prompts_list` | `mcp_acceptance_list_prompts` 调用分页 `prompts/list`，返回 JSON 含 `review`（description=`Acceptance review prompt`，参数 `path` 必填、`tone` 非必填）与 `media`（description=`Acceptance media prompt`） |
| `mcp.prompt_get` | `mcp_acceptance_get_prompt` 调用 `prompts/get`：`review` 渲染 `user: Please review hello.txt (brief)` + `assistant: I will review.`；`media` 渲染 `user: look`、`assistant: [image image/png, base64 length 12]` 与 `user: [binary resource acceptance://greeting/blob (application/octet-stream), base64 length 8]` + `AAECAw==` |

`mcp.audit` 同步扩展为检查 6 个 MCP 工具（ping、fail、list/read resources、
list/get prompts）的 `tool.start`（ok）与 `tool.finish`（ping/helpers=`ok`、
fail=`error`）。当前验收计数：默认 `make acceptance` **PASS（24/24 checks）**，沙箱
`ACCEPTANCE_SANDBOX=1` **PASS（27/27 checks）**，凭据代理 `ACCEPTANCE_CREDENTIALS=1`
**PASS（30/30 checks）**，MCP 模式 `ACCEPTANCE_MCP=1` **PASS（31/31 checks）**；四种
模式都包含 5 项离线 `gc` 检查。本轮在 `37119e1` 上串行执行（无同机自建并发任务；
共享开发机负载约 8.6–8.8）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 ACCEPTANCE_OUT=/tmp/opencode/p57-acceptance-mcp ACCEPTANCE_AGENT_PORT=20519 ACCEPTANCE_MOCK_PORT=20520 bash examples/acceptance/run.sh` | **PASS（31/31 checks）** | 7 项 `mcp.*` 全过（prompts 2 模板 / review 参数替换 / media 图片 `iVBORw0KGgo=` + 嵌入 `AAECAw==`、6 工具审计）；SSE 重放 3 条（ids 20..22）；`gc` 级联 turns=1 messages=18 tool_calls=0 provider_calls=9，audit 33→35、1 条 lease 保留、hash chain 35 条通过 |
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p57-acceptance-default`（端口 20619/20620） | **PASS（24/24 checks）** | 5 项 `gc.*`；`gc` 级联 messages=4/provider_calls=2，audit 19→21、hash chain 21 条通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1`（端口 20719/20720） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1`（端口 20819/20820，vault/target 20821/20822） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；2 条真实 lease 保留，audit 34→36、hash chain 36 条通过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p57-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions（16.1 turns/s，p50 56.6 ms / p95 554.0 ms）；`standard_endpoints` PASS；RSS 22.3→51.9 MiB（增长 29.6 MiB），WAL max 16.1 MiB，health 9/0，audit `ok=true`，SIGTERM 101.5 ms；`load_avg` 8.76/6.15/4.39 → 8.70/6.18/4.41（高负载窗口记录） |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p57-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 90.150 ms`、`dispatch 1.077 ms`、`context_assembly 0.800 ms`；load startup 8.70/6.18/4.41、dispatch 8.56/6.19/4.42，仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestMCPPromptsDocsAndAcceptance`，锁定 fixture 的 `prompts/list`
与 `prompts/get`、mock 场景、客户端 `mcp.prompts_list`/`mcp.prompt_get` 检查、审计 6
工具校验与 README/GA/产品验收/基准/变更记录中的 P57 证据标记。本轮验收运行使用独立
`AGENT_TRACE_DIR` 避免共享 `./out` 历史 trace 段的干扰。完整基准/soak 数据与负载窗口
见 [`docs/benchmarks.md`](./benchmarks.md) §28。

## 18. P58 MCP stdio list_changed 目录刷新验收矩阵（2026-12-20）

> 分支：`p58-par-acceptance`（基于 `origin/main` `f36f3f8`，已含 P57 MCP stdio
> list_changed 通知合并与目录原子刷新）· 范围：把 P57 MCP list_changed 验收同步进
> 黑盒验收矩阵，补验收用例、文档一致性测试与基准/soak 证据；不修改运行时。

`examples/acceptance/mock-mcp` fixture 的初始 `tools/list` 返回 `ping`、`fail` 与
`mutate`；调用 `mcp_acceptance_mutate` 时 fixture 发出
`notifications/tools/list_changed` 并将目录切换为 `ping` + 新增的 `fresh`（移除
`fail`/`mutate`），在客户端发出刷新后的 `tools/list` 后才返回 `catalog mutated`，
使运行时异步目录刷新可确定性完成。`mcp` mock 场景随后调用新注册的
`mcp_acceptance_fresh`（返回 `fresh ok`）、再次调用已移除的
`mcp_acceptance_mutate`（由运行时工具注册表以 `unknown_tool` 拒绝）以及
`mcp_acceptance_list_resources`（确认资源辅助工具在目录原子替换后仍保留）。在线阶段
仍以 `SIGTERM` 停止 `serve` 后执行离线 `gc` 阶段。新增 2 项检查（MCP 模式由 31 项
增至 33 项）：

| 验收项 | 覆盖契约 |
|---|---|
| `mcp.list_changed` | `mutate` 触发 `notifications/tools/list_changed`，后台合并并刷新目录：`mcp_acceptance_fresh` 调用返回 `fresh ok`，`mcp_acceptance_list_resources` 仍返回 `acceptance://greeting` 与 `acceptance://{name}` |
| `mcp.catalog_replace` | 原子替换移除旧工具 `mcp_acceptance_mutate`，再次调用被统一校验拒绝为 `unknown_tool`（`tool "mcp_acceptance_mutate" is not registered`） |

`mcp.audit` 同步扩展为检查 8 个 MCP 工具（ping、fail、list/read resources、
list/get prompts、mutate、fresh）的 `tool.start`（ok）与 `tool.finish`
（ping/helpers/fresh=`ok`、fail=`error`、mutate=`ok`+`error`）。当前验收计数：默认
`make acceptance` **PASS（24/24 checks）**，沙箱 `ACCEPTANCE_SANDBOX=1`
**PASS（27/27 checks）**，凭据代理 `ACCEPTANCE_CREDENTIALS=1`
**PASS（30/30 checks）**，MCP 模式 `ACCEPTANCE_MCP=1` **PASS（33/33 checks）**；
四种模式都包含 5 项离线 `gc` 检查。本轮在 `f36f3f8` 上串行执行（无同机自建并发
任务；共享开发机负载约 2.5–4.7）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 ACCEPTANCE_OUT=/tmp/opencode/p58-acceptance-mcp ACCEPTANCE_AGENT_PORT=21519 ACCEPTANCE_MOCK_PORT=21520 bash examples/acceptance/run.sh` | **PASS（33/33 checks）** | 9 项 `mcp.*` 全过（`mutate`→`catalog mutated`、刷新后 `fresh`→`fresh ok`、已移除 `mutate`→`unknown_tool`、helper 保留、8 工具审计）；SSE 重放 3 条（ids 28..30）；`gc` 级联 turns=1 messages=26 tool_calls=0 provider_calls=13，audit 41→43、1 条 lease 保留、hash chain 43 条通过 |
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p58-acceptance-default`（端口 21619/21620） | **PASS（24/24 checks）** | 5 项 `gc.*`；`gc` 级联 messages=4/provider_calls=2，audit 19→21、hash chain 21 条通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1`（端口 21719/21720） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 24→26、hash chain 26 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1`（端口 21819/21820，vault/target 21821/21822） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；2 条真实 lease 保留，audit 34→36、hash chain 36 条通过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p58-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions（17.9 turns/s，p50 45.2 ms / p95 400.5 ms）；`standard_endpoints` PASS；RSS 35.7→50.6 MiB（增长 14.9 MiB），WAL max 16.1 MiB，health 8/0，audit `ok=true`，SIGTERM 57.4 ms；`load_avg` 2.47/4.62/3.44 → 2.92/4.68/3.46 |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p58-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 48.417 ms`、`dispatch 1.181 ms`、`context_assembly 0.787 ms`；load startup 2.92/4.68/3.46、dispatch 2.92/4.68/3.46 → 3.00/4.67/3.47，仅作共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestMCPListChangedDocsAndAcceptance`，锁定 fixture 的
`notifications/tools/list_changed` 与目录切换、mock 场景、客户端 `mcp.list_changed`
`/mcp.catalog_replace` 检查、审计 8 工具校验与 README/GA/产品验收/基准/变更记录中的
P58 证据标记。本轮验收运行使用独立 `AGENT_TRACE_DIR` 避免共享 `./out` 历史 trace
段的干扰。完整基准/soak 数据与负载窗口见 [`docs/benchmarks.md`](./benchmarks.md) §29。

## 19. P59 MCP client roots 验收矩阵（2026-12-20）

> 分支：`p59-par-acceptance`（基于 `origin/main` `ce8d46b`，已含 P58 MCP 客户端
> roots 能力与 list_changed 验收）· 范围：把 P58 roots 验收同步进黑盒验收矩阵，补
> 验收用例、文档一致性测试并刷新验收/soak/基准证据；不修改运行时。

`examples/acceptance/mock-mcp` fixture 在 `initialize` 阶段记录客户端 capabilities
是否声明 roots 及 `listChanged` 值；在 `notifications/initialized` 后发出
`roots/list` 请求并捕获运行时响应。新增 `roots` 工具（注册名
`mcp_acceptance_roots`）返回
`{"advertised":true,"listChanged":false,"response":{"roots":[{"uri":"file:///...","name":"workspace"}]}}`。
`mcp` mock 场景在 `mcp_acceptance_mutate` 触发的 list_changed 目录刷新与
`mcp_acceptance_fresh` 之后调用 `mcp_acceptance_roots`，同时确认 roots/list 能力在
目录原子替换后仍可用。新增 1 项检查（MCP 模式由 33 项增至 34 项）：

| 验收项 | 覆盖契约 |
|---|---|
| `mcp.roots_list` | `mcp_acceptance_roots` 返回 `advertised=true`、`listChanged=false` 且无 JSON-RPC error；`roots/list` 响应恰含 1 个根，`name=workspace`，`uri` 等于验收 `workspace_root` 的转义绝对 `file://` URI |

`mcp.audit` 同步扩展为检查 9 个 MCP 工具（新增 `mcp_acceptance_roots`，
outcome=`ok`）。当前验收计数：默认 `make acceptance` **PASS（24/24 checks）**，
沙箱 `ACCEPTANCE_SANDBOX=1` **PASS（27/27 checks）**，凭据代理
`ACCEPTANCE_CREDENTIALS=1` **PASS（30/30 checks）**，MCP 模式
`ACCEPTANCE_MCP=1` **PASS（34/34 checks）**；四种模式都包含 5 项离线 `gc` 检查。
本轮在 `ce8d46b` 上串行执行（共享开发机存在其他并发任务，负载窗口约 20–28）：

| 验收面 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MCP 适配器验收 | `ACCEPTANCE_MCP=1 ACCEPTANCE_OUT=/tmp/opencode/p59-acceptance-mcp ACCEPTANCE_AGENT_PORT=22519 ACCEPTANCE_MOCK_PORT=22520 bash examples/acceptance/run.sh` | **PASS（34/34 checks）** | 10 项 `mcp.*` 全过（`mcp_acceptance_roots` 验证 `advertised=true`、`listChanged=false`、唯一 `workspace` 根 `file://` URI 且刷新后仍可用；9 工具审计）；SSE 重放 3 条（ids 30..32）；`gc` 级联 turns=1 messages=28 tool_calls=0 provider_calls=14，audit 44→46、1 条 lease 保留、hash chain 46 条通过 |
| 默认验收 | `ACCEPTANCE_OUT=/tmp/opencode/p59-acceptance-default`（端口 22619/22620） | **PASS（24/24 checks）** | 5 项 `gc.*`；`gc` 级联 messages=4/provider_calls=2，audit 20→22、hash chain 22 条通过 |
| 沙箱验收 | `ACCEPTANCE_SANDBOX=1`（端口 22719/22720） | **PASS（27/27 checks）** | 沙箱 allow/deny/audit + 5 项 `gc.*`；级联 messages=8/provider_calls=4，audit 23→25、hash chain 25 条通过 |
| 凭据代理验收 | `ACCEPTANCE_CREDENTIALS=1`（端口 22819/22820，vault/target 22821/22822） | **PASS（30/30 checks）** | 6 项凭据检查 + 5 项 `gc.*`；2 条真实 lease 保留，audit 34→36、hash chain 36 条通过 |
| 默认有界 soak | `SOAK_OUT=/tmp/opencode/p59-soak make soak` | **PASS（12/12 checks）** | 60 turns / 12 sessions（23.1 turns/s，p50 72.0 ms / p95 262.4 ms）；`standard_endpoints` PASS；RSS 40.9→49.6 MiB（增长 8.6 MiB），WAL max 16.1 MiB，health 7/0，audit `ok=true`，SIGTERM 59.3 ms；`load_avg` 21.58/16.66/8.66 → 25.22/17.50/8.97（高负载共享主机窗口记录） |
| 基准刷新 | `SAMPLES=20 BLOCKS=4 OUT=/tmp/opencode/p59-refresh bench/regression/refresh.sh` | **完成（20 样本）** | `cold_start 1118.183 ms`、`dispatch 2.086 ms`、`context_assembly 0.876 ms`；load startup 27.83/15.71/7.61→27.48/16.03/7.80、dispatch 24.37/16.43/8.20→22.60/16.31/8.25，仅作高负载共享主机窗口记录，不替代低负载 A/B 回归判定 |

`internal/docs` 新增 `TestMCPRootsDocsAndAcceptance`，锁定 fixture 的
`roots/list` 请求与 `roots` 工具、mock 场景、客户端 `mcp.roots_list` 检查、审计 9
工具校验与 README/GA/产品验收/基准/变更记录中的 P59 证据标记。本轮验收运行使用
独立 `AGENT_TRACE_DIR` 避免共享 `./out` 历史 trace 段的干扰。完整基准/soak 数据与
负载窗口见 [`docs/benchmarks.md`](./benchmarks.md) §31。
