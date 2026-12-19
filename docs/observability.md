# 可观测性：Prometheus 指标与查询

> 状态：**P39 已落地**（2026-12-14，分支 `p39-observability-iter`）；P50 补齐 I2
> 标准汇总字段、JSON 形式与公开 trace 尾部端点；P51 加固公开端点的缓存/嗅探响应头、
> 统一方法错误、汇总快照与 trace 尾部输入校验。
> 运行时指标在 `GET /metrics` 默认以 Prometheus 文本格式暴露（`?format=json`
> 返回标准 JSON 汇总）；tracekit 事件目录见 [`tracing.md`](tracing.md)，审计链见
> [`API.md`](API.md) §4.12。

## 1. 端点概览

```bash
curl -sS http://127.0.0.1:7419/metrics | head
```

- 路径：`GET /metrics`，不在 `/v1` 前缀下。默认以及 `?format=prometheus` /
  `?format=text` 输出 Prometheus 文本（格式名忽略大小写与首尾空白）；`?format=json`
  输出 `requests_total` / `errors_total` / `latency_ms_p99`（以及 `ok` / `status` /
  `uptime` / `version`）JSON 汇总。非法 `format` 返回 `400 invalid_request`。
- **不需要 Bearer token**，方便本机 Prometheus / nexus-ui 直接抓取；服务默认只监听
  `127.0.0.1:7419`。如果使用 `--allow-remote` 或反向代理暴露服务，请只在受信网络
  内开放该路径，或由代理层追加鉴权。
- Prometheus 文本的 `Content-Type: text/plain; version=0.0.4; charset=utf-8`，
  JSON 的 `Content-Type: application/json; charset=utf-8`，所有成功/错误响应均带
  `Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`。
- 指标在进程内聚合，进程重启后归零；不写 SQLite，也不替代审计与 tracekit。
  汇总计数与各路由直方图在同一把锁内取一致快照，`latency_ms_p99` 取最近 10000 次
  完成请求并四舍五入到 3 位小数。
- `/metrics` 自身不计入指标，避免抓取频率污染请求统计；公开标准端点
  `GET /healthz`、`GET /version`、`GET /api/trace/tail` 会以各自路径计入请求汇总，
  其 405/400 错误响应同样计入。
- `GET /api/trace/tail?lines=200` 返回 tracekit 目录下普通 `.ndjson` 分段最近的
  合法行（`lines` 或 `limit`，`1..5000`；跳过符号链接、空行、非 JSON、残缺尾行和
  超过 1 MiB 的超长行；未开启追踪时返回空 `text/plain`），供 nexus-ui /
  watchtower 聚合。

## 2. 指标目录

| 指标 | 类型 | 标签 | 含义 |
| --- | --- | --- | --- |
| `agent_runtime_api_requests_total` | counter | `method`、`route`、`status` | 已完成的 API 请求数 |
| `agent_runtime_api_request_duration_seconds` | histogram | `method`、`route` | API 请求耗时（秒） |
| `agent_runtime_api_errors_total` | counter | `code`、`method`、`route`、`status` | 错误响应数，按统一错误体里的稳定 `error.code` 分类 |
| `agent_runtime_build_info` | gauge | `version`、`commit` | 当前二进制版本，值恒为 `1` |
| `agent_runtime_requests_total` | counter | 无 | 全部已完成请求数（I2 汇总） |
| `agent_runtime_errors_total` | counter | 无 | 全部错误响应数（I2 汇总） |
| `agent_runtime_latency_ms_p99` | gauge | 无 | 最近 10000 次完成请求的 P99 延迟（毫秒） |

说明：

- `route` 使用 `http.ServeMux` 的路径模式（如 `/v1/sessions/{id}`），不是请求原始
  路径。会话 ID、turn ID 不会进入标签，避免高基数。
- `status` 是最终 HTTP 状态码；401/429/400/404/405 等也会计入请求数。
- 错误分类读取响应 JSON 的 `error.code`（例如 `invalid_request`、
  `session_not_found`、`queue_full`）。如果响应不是标准错误体，记为 `unknown`。
- 延迟直方图默认桶：`0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10`
  秒，另有 `+Inf`。
- SSE 是长连接：它的请求计数和耗时在连接结束时记录，耗时表示连接生命周期，
  不建议与普通 REST 请求的 P95 混在同一张图里。SSE 的订阅/重连/断开会话细节看
  tracekit 的 `api.sse.*` 事件。

示例输出（节选）：

```text
# HELP agent_runtime_api_requests_total Total HTTP API requests by method, route and status.
# TYPE agent_runtime_api_requests_total counter
agent_runtime_api_requests_total{method="GET",route="/v1/healthz",status="200"} 12
agent_runtime_api_requests_total{method="POST",route="/v1/sessions",status="400"} 2

# HELP agent_runtime_api_request_duration_seconds API request latency in seconds.
# TYPE agent_runtime_api_request_duration_seconds histogram
agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="0.005"} 10
agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="+Inf"} 12
agent_runtime_api_request_duration_seconds_sum{method="GET",route="/v1/healthz"} 0.028
agent_runtime_api_request_duration_seconds_count{method="GET",route="/v1/healthz"} 12

# HELP agent_runtime_api_errors_total API error responses by stable error code.
# TYPE agent_runtime_api_errors_total counter
agent_runtime_api_errors_total{code="invalid_request",method="POST",route="/v1/sessions",status="400"} 2

# HELP agent_runtime_build_info Build version and commit of the running binary.
# TYPE agent_runtime_build_info gauge
agent_runtime_build_info{version="0.8.0",commit="abc1234"} 1

# HELP agent_runtime_requests_total Total completed HTTP API requests.
# TYPE agent_runtime_requests_total counter
agent_runtime_requests_total 14

# HELP agent_runtime_errors_total Total HTTP API error responses.
# TYPE agent_runtime_errors_total counter
agent_runtime_errors_total 2

# HELP agent_runtime_latency_ms_p99 HTTP API request p99 latency in milliseconds over recent requests.
# TYPE agent_runtime_latency_ms_p99 gauge
agent_runtime_latency_ms_p99 12.5
```

## 3. Prometheus 抓取

```yaml
scrape_configs:
  - job_name: agent-runtime
    metrics_path: /metrics
    scrape_interval: 15s
    static_configs:
      - targets: ["127.0.0.1:7419"]
```

如果服务通过反向代理暴露：

```nginx
location = /metrics {
    allow 10.0.0.0/8;
    deny all;
    proxy_pass http://127.0.0.1:7419/metrics;
}
```

## 4. 示例查询

### 4.1 请求速率与路由热点

```promql
# 全站请求速率（req/s）
sum(rate(agent_runtime_api_requests_total[5m]))

# 按路由拆分，找流量最高的端点
topk(10, sum by (route) (rate(agent_runtime_api_requests_total[5m])))

# 某路由按状态码拆分
sum by (status) (rate(agent_runtime_api_requests_total{route="/v1/sessions"}[5m]))
```

### 4.2 延迟

```promql
# 全局 P95（聚合所有路由的桶）
histogram_quantile(
  0.95,
  sum by (le) (rate(agent_runtime_api_request_duration_seconds_bucket[5m]))
)

# 按路由的 P95
histogram_quantile(
  0.95,
  sum by (le, route) (rate(agent_runtime_api_request_duration_seconds_bucket[5m]))
)

# 平均耗时
sum(rate(agent_runtime_api_request_duration_seconds_sum[5m]))
/
clamp_min(sum(rate(agent_runtime_api_request_duration_seconds_count[5m])), 1)
```

### 4.3 错误分类与错误率

```promql
# 按稳定错误码看错误速率
topk(10, sum by (code) (rate(agent_runtime_api_errors_total[5m])))

# 5xx 占全部请求的比例
sum(rate(agent_runtime_api_requests_total{status=~"5.."}[5m]))
/
clamp_min(sum(rate(agent_runtime_api_requests_total[5m])), 1)

# 客户端错误码分布（401/400/404/405/409 等）
sum by (code, status) (rate(agent_runtime_api_errors_total{status=~"4.."}[5m]))

# 最近一小时某错误码的增量
increase(agent_runtime_api_errors_total{code="session_not_found"}[1h])
```

### 4.4 告警示例

```yaml
groups:
  - name: agent-runtime
    rules:
      - alert: AgentRuntimeHigh5xxRate
        expr: |
          sum(rate(agent_runtime_api_requests_total{status=~"5.."}[5m]))
          /
          clamp_min(sum(rate(agent_runtime_api_requests_total[5m])), 1)
          > 0.01
        for: 10m
        labels:
          severity: page
        annotations:
          summary: "agent-runtime 5xx 比例超过 1%"

      - alert: AgentRuntimeQueueFull
        expr: increase(agent_runtime_api_errors_total{code="queue_full"}[10m]) > 0
        for: 5m
        labels:
          severity: warn
        annotations:
          summary: "agent-runtime 出现 queue_full，检查并发配额与 worker 积压"

      - alert: AgentRuntimeSlowP95
        expr: |
          histogram_quantile(
            0.95,
            sum by (le) (rate(agent_runtime_api_request_duration_seconds_bucket{
              route!~"/v1/sessions/\\{id\\}/events"
            }[5m]))
          ) > 2
        for: 15m
        labels:
          severity: warn
        annotations:
          summary: "agent-runtime REST P95 超过 2s（已排除 SSE 长连接）"
```

## 5. 与 tracing / audit 的分工

| 信号 | 用途 | 保留时间 |
| --- | --- | --- |
| `/metrics` | 聚合趋势、告警、容量与 SLO | 进程内，重启归零 |
| tracekit NDJSON（[`tracing.md`](tracing.md)） | 单请求/单 turn 的调用链、工具与 provider 细节 | 按 `AGENT_TRACE_DIR` 落盘，由外部轮转 |
| 审计 SQLite（[`API.md`](API.md) §4.12） | 谁在何时做了什么、哈希链校验 | 持久化 |

排障时先用指标定位“哪类请求、哪个错误码、什么时候”，再用 `X-Trace-Id` 找 trace，
最后用审计链确认操作与结果。

## 6. 实现与测试

- 指标注册表与文本编码：`internal/metrics/metrics.go`
- API 中间件与 `/metrics` 处理器：`internal/api/metrics.go`
- 单元测试：`internal/metrics/metrics_test.go`、`internal/tracing/tail_test.go`
- HTTP 契约测试：`internal/api/metrics_test.go`（请求计数、直方图、错误码、公开
  抓取端点、405）与 `internal/api/standard_test.go`（I2 healthz/version/metrics/
  trace tail）

```bash
go test ./internal/metrics ./internal/api -count=1
go test ./... -count=1
```
