# 一键验收（P6）

`examples/acceptance/run.sh` 用**真实二进制 + 真实 HTTP/SSE + 真实 SQLite**
完成 `serve → API → SSE → audit` 验收，并在 SSE 流中途注入一次断线，验证
`Last-Event-ID` 重连能无缺口补齐事件。P51 起在无 Bearer token 的情况下检查 I2
公开标准接口 `GET /healthz`、`GET /version`、`GET /metrics?format=json` 与
`GET /api/trace/tail?lines=5`；P52 起按 P51 加固契约补齐缓存/嗅探响应头、统一
405 语义、metrics 格式别名和 trace tail 输入/NDJSON 校验；P53 起新增凭据代理
场景，校验运行时注入请求头、越权/未知凭据/内网目标拒绝、lease 审计与秘密不外泄；
P54 起在线阶段结束时优雅停止 `serve`，再以离线 `agent-runtime gc` 校验数据保留与
删除语义（dry-run 只读、会话级联删除、过期幂等键清理、审计与凭据 lease 永久保留、
审计哈希链仍可验证）；P55 起新增 MCP stdio 适配器模式，校验 `mcp_servers` 启动握手、
工具注册与调用、`isError` 归一化及 tool 审计；P56 起 MCP 模式扩展 resources 能力
（`resources/list`、`resources/templates/list`、`resources/read` 的文本与二进制 blob
渲染）；P57 起再扩展 prompts 能力（`prompts/list` 与 `prompts/get` 的参数替换、图片/
嵌入资源渲染）；P58 起校验 `notifications/tools/list_changed` 触发的异步目录刷新与
原子替换（新增/移除工具、保留辅助工具）。脚本不需要 API key 或外网。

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

MCP stdio 适配器场景使用本地 fixture `examples/acceptance/mock-mcp`（与沙箱/凭据
模式互斥）：

```bash
ACCEPTANCE_MCP=1 make acceptance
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
默认（关闭沙箱）是 24 项检查、沙箱运行是 27 项、MCP 模式是 33 项（P56 resources
阶段为 29 项、P57 prompts 阶段为 31 项，均含 5 项数据保留/`gc` 检查）；P11 历史记录见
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
`ACCEPTANCE_SANDBOX=1` 互斥（mock 只能选一个场景）；当前共 30 项检查
（19 项基线 + 6 项凭据代理 + 5 项数据保留/`gc`；沙箱模式为 27 项）：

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

## MCP stdio 工具、resources、prompts 与 list_changed 适配器模式（P55–P58）

`ACCEPTANCE_MCP=1` 让 mock provider 走 `mcp` 场景，并在配置的
`mcp_servers.acceptance` 下启动本地 stdio fixture `examples/acceptance/mock-mcp`：
它按换行分隔 JSON-RPC 2.0 完成 `initialize` 握手并声明 `tools` + `resources` +
`prompts` 能力，初始 `tools/list` 返回 `ping`、`fail` 与 `mutate` 三个工具，
`tools/call` 对 `ping`/`fail` 分别返回文本 `pong:<message>` 与 `isError=true` 的
`remote boom`；`resources/list` 返回 `acceptance://greeting`，
`resources/templates/list` 返回 `acceptance://{name}`，`resources/read` 对
`acceptance://greeting` 返回文本内容 `hello resource` 与 base64 blob `AAECAw==`；
`prompts/list` 返回带参数（`path` 必填、`tone` 可选）的 `review` 与无参数的 `media`
两个模板，`prompts/get` 对 `review` 渲染 `Please review <path> (<tone>)`，对 `media`
渲染文本、`image/png` 图片（base64 长度 12 的 `iVBORw0KGgo=`）与嵌入的
`acceptance://greeting/blob` 二进制资源（base64 `AAECAw==`）。调用 `mutate` 会发出
`notifications/tools/list_changed` 并把目录切换为 `ping` + 新增的 `fresh`（移除
`fail`/`mutate`）；fixture 等到客户端发出刷新后的 `tools/list` 后才返回
`catalog mutated`，`fresh` 返回 `fresh ok`。运行时注册 `mcp_acceptance_ping`、
`mcp_acceptance_fail`、resources 辅助工具 `mcp_acceptance_list_resources`、
`mcp_acceptance_read_resource`、prompts 辅助工具 `mcp_acceptance_list_prompts`、
`mcp_acceptance_get_prompt` 以及初始工具 `mcp_acceptance_mutate`；场景依次执行
`write_file`、`mcp_acceptance_ping`（`{"message":"hello-mcp"}`）、
`mcp_acceptance_fail`、`mcp_acceptance_list_resources`、
`mcp_acceptance_read_resource`（`{"uri":"acceptance://greeting"}`）、
`mcp_acceptance_list_prompts`、`mcp_acceptance_get_prompt`（review：
`{"name":"review","arguments":{"path":"hello.txt","tone":"brief"}}`）与
`mcp_acceptance_get_prompt`（media：`{"name":"media"}`），随后调用
`mcp_acceptance_mutate` 触发热刷新、调用刷新后新增的 `mcp_acceptance_fresh`、再次
调用已移除的 `mcp_acceptance_mutate`（由运行时报 `unknown_tool`）并调用
`mcp_acceptance_list_resources` 确认辅助工具仍在。`ACCEPTANCE_MCP=1` 与
`ACCEPTANCE_SANDBOX=1`、`ACCEPTANCE_CREDENTIALS=1` 互斥；当前共 33 项检查
（19 项基线 + 9 项 MCP + 5 项数据保留/`gc`）：

| 检查 | 覆盖契约 |
|---|---|
| `mcp.tool_call` | `initialize` 握手与 `tools/list` 注册后，`mcp_acceptance_ping` 经 JSON Schema 参数校验转发 `tools/call`，文本内容回填为 `pong:hello-mcp` |
| `mcp.error` | `mcp_acceptance_fail` 返回 `isError=true` 的 `remote boom`，归一化为 error 结果（tool 结果为 `remote boom`，审计 outcome=`error`、`error_code=mcp_tool_error`） |
| `mcp.resources_list` | `mcp_acceptance_list_resources` 汇总 `resources/list` + `resources/templates/list`，返回 `acceptance://greeting` 与 `acceptance://{name}` 的 JSON |
| `mcp.resource_read` | `mcp_acceptance_read_resource` 调用 `resources/read`，文本内容直接回填，二进制 blob 保留 base64 并以 `[binary resource ...]` 头标记 |
| `mcp.prompts_list` | `mcp_acceptance_list_prompts` 调用分页 `prompts/list`，返回含 `review`（`path` 必填、`tone` 可选参数）与 `media` 的 JSON |
| `mcp.prompt_get` | `mcp_acceptance_get_prompt` 调用 `prompts/get`：`review` 按参数渲染 `user: Please review hello.txt (brief)` + `assistant: I will review.`；`media` 渲染文本、`[image image/png, base64 length 12]` 与嵌入二进制资源标记/`AAECAw==` |
| `mcp.list_changed` | `mcp_acceptance_mutate` 触发 `notifications/tools/list_changed`，异步刷新后新增 `mcp_acceptance_fresh` 调用返回 `fresh ok`，`mcp_acceptance_list_resources` 等辅助工具仍保留 |
| `mcp.catalog_replace` | 原子目录替换移除旧工具 `mcp_acceptance_mutate`，再次调用被统一校验拒绝为 `unknown_tool`（`tool "mcp_acceptance_mutate" is not registered`） |
| `mcp.audit` | 八个 MCP 工具（ping、fail、list/read resources、list/get prompts、mutate、fresh）均有 `tool.start`（outcome=ok）与 `tool.finish`，outcome 分别为 ping/helpers/fresh=`ok`、fail=`error`、mutate=`ok`+`error` |

报告模式标记为 `MCP adapter`（`mcp: true`）；fixture 子进程由 `serve` 在启动/退出时
清理，验收结束时仍会先停 `serve` 再执行离线 `gc` 阶段。

## 数据保留与离线 `gc` 验收（P54）

在线阶段结束后，脚本先向 `serve` 发送 `SIGTERM` 并等待退出（`gc` 是离线命令；
运行中的审计 logger 缓存哈希链头，必须避免并发写入），再由
`examples/acceptance/gc-check` 对同一个真实 SQLite 执行离线验收：

- 把在线验收创建的会话 `updated_at` 调整到 72 小时前，并插入一个 24 小时内的
  受保护会话、两条过期幂等键（complete + pending）、一条未过期幂等键和一条
  凭据 lease（凭据模式使用真实 lease；其余模式补一条合规记录）；
- 通过真实 `agent-runtime gc` CLI 以 `--config`（不传 `--data-dir`）分别运行
  `--session-retention 24h --dry-run --json` 和 `--session-retention 24h --json`；
- 校验 JSON 报告字段、SQLite 行状态、级联子表计数、审计事件和哈希链。

当前默认共 **24 项**检查、沙箱 **27 项**、凭据代理 **30 项**、MCP 模式 **33 项**；
P54 新增的 5 项为：

| 检查 | 覆盖契约 |
|---|---|
| `gc.dry_run` | dry-run 报告 1 个待删会话及 turns/messages/tool_calls/sandbox_runs/provider_calls 计数与 2 条过期幂等键；会话/子表/幂等键/audit/lease 均无变化，不写审计 |
| `gc.session_purge` | 实际运行只删除过期的验收会话并按外键级联清理 5 类子表；未过期的受保护会话保留 |
| `gc.idempotency` | 过期 complete/pending 幂等键被删除，未过期键保留 |
| `gc.compliance_retention` | `audit_events` 与 `credential_leases` 不裁剪；追加 `session.delete`（含 retention/cutoff 与子行计数）和 `gc.run`（`audit_events_retained=true`、`credential_leases_retained=true`）审计 |
| `gc.audit_chain` | `gc` 追加事件后重新校验审计哈希链，`ok=true` 且检查条数为原条数 + 2 |

详细语义见 [`docs/recovery.md`](../../docs/recovery.md) §3 与
[`docs/config.md`](../../docs/config.md) 的 `gc` 小节。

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
- `Sandbox` / `Credential proxy` / `MCP adapter` / `Data retention / gc` 模式标记
- session 与 turn id
- SSE 首个事件 id、断线前事件数、重连回放事件数、重建文本
- 检查表：`/v1/healthz`、`/v1/version`、I2 标准接口（`standard.healthz`、
  `standard.version`、`standard.metrics`、`standard.trace_tail`、
  `standard.methods`、`standard.metrics_aliases`、`standard.trace_validation`）、
  session、turn、SSE 首 delta、断线、完成、重连、消息落盘、工作区文件、审计动作、
  审计哈希链；凭据代理模式另含 `credential.inject`、`credential.scope_denied`、
  `credential.lease_denied`、`credential.private_target_denied`、
  `credential.audit`、`credential.secret_safe`；MCP 模式另含 `mcp.tool_call`、
  `mcp.error`、`mcp.resources_list`、`mcp.resource_read`、`mcp.prompts_list`、
  `mcp.prompt_get`、`mcp.list_changed`、`mcp.catalog_replace`、`mcp.audit`；离线阶段追加
  `gc.dry_run`、`gc.session_purge`、`gc.idempotency`、
  `gc.compliance_retention`、`gc.audit_chain`

失败时脚本退出码非 0，并打印 server/mock 日志尾部；报告仍会尽量写出。

## 覆盖的路径

```text
examples/acceptance/run.sh
  ├─ go build ./cmd/agent-runtime      （真实发布二进制）
  ├─ go build ./examples/demo/mock-openai
  ├─ go build ./examples/acceptance/mock-cred（ACCEPTANCE_CREDENTIALS=1）
  ├─ go build ./examples/acceptance/mock-mcp（ACCEPTANCE_MCP=1）
  ├─ go build ./examples/acceptance/client
  ├─ go build ./examples/acceptance/gc-check
  ├─ mock-cred -vault-addr ... -target-addr ... -vault-home ...（凭据模式）
  ├─ mock-mcp（stdio MCP fixture，由 serve 按 mcp_servers 拉起）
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
       ├─ 凭据模式：http_request allowed/forbidden/missing/private 目标与
       │  vault/target 统计、lease/use/deny 审计、秘密值不外泄检查
       ├─ MCP 模式：ping/fail 调用、isError 归一化、resources 列表/读取
       │  （文本 + base64 blob）、prompts 列表/读取（参数替换 + 图片/嵌入资源）、
       │  list_changed 触发热刷新（新增 fresh、移除 mutate、保留 helpers）、
       │  8 个 MCP 工具 tool.start/finish 审计
       └─ SIGTERM 停止 serve（等待退出）
            └─ gc-check
                 ├─ agent-runtime gc --config ... --session-retention 24h --dry-run --json
                 ├─ agent-runtime gc --config ... --session-retention 24h --json
                 └─ SQLite 行/级联/保留/幂等键 + audit hash chain 校验
```

## MCP client roots 验收补充（P59，P58 roots 能力）

P59 在既有 MCP 场景中补齐 P58 客户端 roots 能力黑盒验收。`mock-mcp` fixture 在
`initialize` 中记录客户端是否声明 `capabilities.roots` 及其 `listChanged` 字段，并在
`notifications/initialized` 之后向运行时发送服务端发起的 `roots/list` 请求；响应结果
由新增 `roots` 工具（注册名 `mcp_acceptance_roots`）以
`{"advertised":...,"listChanged":...,"response":...}` JSON 返回。`mcp` mock 场景在
`mcp_acceptance_mutate` 触发的 list_changed 目录刷新与 `mcp_acceptance_fresh` 之后
调用 `mcp_acceptance_roots`，校验运行时声明的 `roots` 能力（`listChanged=false`）、
`roots/list` 应答以及配置的 `workspace_root` 被转换为唯一 `file://` 根（名称
`workspace`）。MCP 模式由 33 项增至 **34 项**：

| 检查 | 覆盖契约 |
|---|---|
| `mcp.roots_list` | `mcp_acceptance_roots` 返回 `advertised=true`、`listChanged=false` 与 `roots/list` 响应：单个根名称为 `workspace`，URI 为 `workspace_root` 的转义绝对 `file://` URI（目录刷新后仍可应答） |

`mcp.audit` 同步扩展为检查 9 个 MCP 工具（在原有 8 个工具上新增
`mcp_acceptance_roots`，outcome=`ok`）。当前验收计数：默认 **24 项**、沙箱
**27 项**、凭据代理 **30 项**、MCP 模式 **34 项**（P55 MCP 工具阶段 27 项、P56
resources 阶段 29 项、P57 prompts 阶段 31 项、P58 list_changed 阶段 33 项，均含 5 项
数据保留/`gc` 检查）。
