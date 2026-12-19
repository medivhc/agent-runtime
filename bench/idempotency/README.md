# create / 并发幂等压测（P11）

用 [`bench/regression`](../regression) 的外部 HTTP 模式补两组 P8 未覆盖的数字：

1. `POST /v1/sessions` 的创建吞吐与延迟，以及带唯一 `Idempotency-Key` 的额外成本；
2. N 个并发请求共享同一个 `Idempotency-Key` 时，API 是否只产生一个会话。

每个 trial 都会启动全新的 server、data dir 和 SQLite，不跨 trial 累计数据。
`mode=idem` 用 `GET /v1/sessions` 统计落库总数：响应体只说明调用方看到了什么，
不能证明副作用发生了几次。

## 运行

```bash
TRIALS=10 bench/idempotency/run.sh

# 自定义输出目录（默认 /tmp/opencode/p11-bench-results）
OUT=/tmp/opencode/p11-results TRIALS=5 bench/idempotency/run.sh
```

环境变量：`OUT`（默认 `/tmp/opencode/p11-bench-results`）、`TRIALS`（默认 `5`，
交替轮数）。

脚本会：

- 交替运行 10 轮“无 key / 唯一 key”的 `create-c16`，避免主机噪声偏向某一侧；
- 跑一次 64 并发的 create；
- 跑 `idem` 的 8 / 32 / 64 并发同 key、同 body，以及 32 并发同 key、不同 body；
- 生成 `summary.md`。JSON 保留每轮数据。

## 输出

```text
$OUT/summary.md
$OUT/create-c16-{none,unique}.json
$OUT/create-c64-none.json
$OUT/idem-same-{8,32,64}.json
$OUT/idem-diff-32.json
$OUT/rounds/            # 交互交替的逐轮 JSON
```

## 结果解读

- `status_201` / `status_409`：调用方看到的响应。
- `distinct_response_sessions`：不同响应 session id 的数量。
- `sessions_in_db`：`GET /v1/sessions` 的真实落库数。
- `duplicate_sessions`：`max(0, sessions_in_db - 1)`。理想值应为 0。

P11 在该套件上复现了并发同 key 重复落库；P12 已用进程内 `keyGate`
（`internal/api/idempotency.go`）修复，10 轮复测 `duplicate_sessions` 均为 0。
若再次出现非零，先检查 key gate 是否覆盖该请求路径；多进程共享 SQLite 仍需数据库级预留。
实测记录见 [`docs/benchmarks.md`](../../docs/benchmarks.md) §7（缺陷）与 §8（修复）。
