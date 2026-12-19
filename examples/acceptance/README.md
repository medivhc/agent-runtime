# 一键验收（P6）

`examples/acceptance/run.sh` 用**真实二进制 + 真实 HTTP/SSE + 真实 SQLite**
完成 `serve → API → SSE → audit` 验收，并在 SSE 流中途注入一次断线，验证
`Last-Event-ID` 重连能无缺口补齐事件。P51 起在无 Bearer token 的情况下检查 I2
公开标准接口 `GET /healthz`、`GET /version`、`GET /metrics?format=json` 与
`GET /api/trace/tail?lines=5`；P52 起按 P51 加固契约补齐缓存/嗅探响应头、统一
405 语义、metrics 格式别名和 trace tail 输入/NDJSON 校验；P53 起新增凭据代理
场景，校验运行时注入请求头、越权/未知凭据/内网目标拒绝、lease 审计与秘密不外泄。
脚本不需要 API key 或外网。

## 运行

```bash
bash examples/acceptance/run.sh
# 或
make acceptance
```

默认端口：runtime `127.0.0.1:17419`，mock provider `127.0.0.1:17420`。冲突时：

```bash
ACCEPTANCE_AGENT_PORT=18419 ACCEPTANCE_MOCK_PORT=18420 bash examples/acceptance/run.sh
```

凭据代理场景另用本地假 vault `127.0.0.1:17421` 与受保护目标
`127.0.0.1:17422`（可用 `ACCEPTANCE_CRED_VAULT_PORT` /
`ACCEPTANCE_CRED_TARGET_PORT` 覆盖）：

```bash
ACCEPTANCE_CREDENTIALS=1 make acceptance
```

## I2 公开接口验收矩阵（P51 加固后）

以下端点均不要求 Bearer token，成功与错误响应都必须带
`Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`；非 `GET` 方法返回
统一 JSON `405 method_not_allowed`、`Allow: GET`，并计入 `/metrics`（`/metrics`
自身不计入）。

| 端点 | 成功契约 | 错误 / 边界 | `make acceptance` 检查 |
|---|---|---|---|
| `GET /healthz` | `200`，恰好 `ok/status/uptime/version` 四个字段 | `POST` 等非 GET -> `405` | `standard.healthz`、`standard.methods` |
| `GET /version` | `200`，`{"version":"<版本>"}` 与 `/v1/version` 一致 | `POST` 等非 GET -> `405` | `standard.version`、`standard.methods` |
| `GET /metrics` | 默认 / `?format=prometheus` / `?format=text`（忽略大小写和首尾空白）输出相同文本；`?format=json` 含标准汇总字段 | 非法 `format` / 非 GET -> `400 invalid_request` / `405 method_not_allowed` | `standard.metrics`、`standard.metrics_aliases`、`standard.methods` |
| `GET /api/trace/tail` | `200 text/plain`，返回合法 NDJSON（`lines` 或 `limit`，`1..5000`；空行/坏行/残缺尾行/超长行跳过） | 非法/越界行数或非 GET -> `400 invalid_request` / `405 method_not_allowed` | `standard.trace_tail`、`standard.trace_validation`、`standard.methods` |

## 沙箱模式（P11）

打开沙箱并让 mock 走 `sandbox` 场景：

```bash
ACCEPTANCE_SANDBOX=1 make acceptance
```

此时配置为 `sandbox.enabled=true`、`command_allowlist=["ls"]`、`landlock=auto`，
场景依次执行 `write_file`、`run_command ls`、`run_command rm`。验收会额外断言：

- `ls` 成功（exit 0，stdout 含 `hello.txt`）；
- `rm` 在执行前被拒绝，tool 结果为 `error=denied`；
- 审计中 `run_command` 同时有 `ok` 与 `denied` 的 `tool.finish`；
- `hello.txt` 仍然存在。

P51 新增 4 项 I2 标准接口检查，P52 再新增 `standard.methods`、
`standard.metrics_aliases`、`standard.trace_validation` 3 项加固契约检查，因此当前
默认（关闭沙箱）是 19 项检查、沙箱运行是 22 项；P11 历史记录见
[`docs/sandbox-acceptance.md`](../../docs/sandbox-acceptance.md)。

## 凭据代理模式（P53）

`ACCEPTANCE_CREDENTIALS=1` 让 mock provider 走 `credential` 场景，并由
`examples/acceptance/mock-cred` 在 loopback 启动：

- 假 nexus vault：按 `GetSecret` 协议鉴权 `X-Nexus-Loopback-Token`，校验
  `Connect-Protocol-Version: 1`，写出 `0600` 的 `daemon.json` 与 `control-token`；
- 受保护 HTTP 目标：仅当收到注入的 `Authorization: Bearer <secret>` 时返回
  `200 {"ok":true,"authorized":true,"resource":"allowed"}`，并通过 `/__stats`
  暴露命中计数；响应附带 `Set-Cookie` 验证工具结果会剥离该头。

配置只声明 `acceptance-api`（`vault_secret=acceptance/api-token`、scope 仅允许
`http_request GET 127.0.0.1 /v1/allowed`，显式 `allow_private_ip=true`）。场景依次
执行 `write_file`、一次允许的 `http_request`、一次越权路径请求、一次未知凭据
请求、一次未带凭据访问 loopback 的请求。`ACCEPTANCE_CREDENTIALS=1` 与
`ACCEPTANCE_SANDBOX=1` 互斥（mock 只能选一个场景）；当前共 25 项检查
（19 项基线 + 6 项凭据代理）：

| 检查 | 覆盖契约 |
|---|---|
| `credential.inject` | 允许请求返回 200，目标只命中 1 次且带正确注入头，工具结果剥离 `Set-Cookie` |
| `credential.scope_denied` | `/v1/forbidden` 在离开进程前被 lease scope 拒绝，目标 0 命中 |
| `credential.lease_denied` | 未知凭据 `acceptance-missing` fail-closed，返回 `credential_invalid`，目标 0 命中 |
| `credential.private_target_denied` | 未授权 loopback 目标被拒绝（`private or loopback`），目标 0 命中 |
| `credential.audit` | 审计记录 `cred.lease.issued`/`cred.lease.revoked` 各 2 次且 lease id 对应，`cred.use` 含 ok + `scope_denied`，`cred.lease.denied` 含 `credential_not_configured` |
| `credential.secret_safe` | 秘密值不出现在 SSE 文本、消息、工具结果与审计 detail 中 |

脚本结束时还会在 server/mock/vault 日志与 JSON/Markdown 报告中 grep 测试秘密值，
命中即失败；报告本身不记录秘密值。

保留临时目录（SQLite、日志、工作区）便于排障：

```bash
ACCEPTANCE_KEEP=1 bash examples/acceptance/run.sh
```

## 输出

```text
out/acceptance/acceptance-report.json
out/acceptance/acceptance-report.md
```

报告包含：

- 构建元数据（version / commit / build_date / schema_version）
- `Sandbox` / `Credential proxy` 模式标记
- session 与 turn id
- SSE 首个事件 id、断线前事件数、重连回放事件数、重建文本
- 检查表：`/v1/healthz`、`/v1/version`、I2 标准接口（`standard.healthz`、
  `standard.version`、`standard.metrics`、`standard.trace_tail`、
  `standard.methods`、`standard.metrics_aliases`、`standard.trace_validation`）、
  session、turn、SSE 首 delta、断线、完成、重连、消息落盘、工作区文件、审计动作、
  审计哈希链；凭据代理模式另含 `credential.inject`、`credential.scope_denied`、
  `credential.lease_denied`、`credential.private_target_denied`、
  `credential.audit`、`credential.secret_safe`

失败时脚本退出码非 0，并打印 server/mock 日志尾部；报告仍会尽量写出。

## 覆盖的路径

```text
examples/acceptance/run.sh
  ├─ go build ./cmd/agent-runtime      （真实发布二进制）
  ├─ go build ./examples/demo/mock-openai
  ├─ go build ./examples/acceptance/mock-cred（ACCEPTANCE_CREDENTIALS=1）
  ├─ go build ./examples/acceptance/client
  ├─ mock-cred -vault-addr ... -target-addr ... -vault-home ...（凭据模式）
  ├─ mock-openai -delay 1500ms
  ├─ agent-runtime serve --config ...
  └─ acceptance-client
       ├─ GET /v1/healthz
       ├─ GET /v1/version
       ├─ GET /healthz                  （无 token，I2 标准接口）
       ├─ GET /version                  （无 token，I2 标准接口）
       ├─ GET /metrics?format=json      （无 token，I2 标准接口）
       ├─ GET /api/trace/tail?lines=5   （无 token，I2 标准接口）
       ├─ POST /healthz,/version,...    （无 token，I2 405 契约）
       ├─ GET /metrics?format=prometheus|TEXT|invalid（别名与 400）
       ├─ GET /api/trace/tail?lines=... （边界与非法行数 400）
       ├─ POST /v1/sessions
       ├─ GET /v1/sessions/{id}/events   （SSE 连接 #1）
       ├─ POST /v1/sessions/{id}/turns
       ├─ 读取首个 message.delta 后断开连接
       ├─ GET /v1/sessions/{id}/turns    （等待 completed）
       ├─ GET /v1/sessions/{id}/events   （Last-Event-ID 重连）
       ├─ GET /v1/sessions/{id}/messages
       ├─ 读取工作区 hello.txt
       ├─ GET /v1/sessions/{id}/audit
       ├─ GET /v1/audit/verify
       └─ 凭据模式：http_request allowed/forbidden/missing/private 目标与
          vault/target 统计、lease/use/deny 审计、秘密值不外泄检查
```
