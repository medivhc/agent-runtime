# 故障排查手册

> 按“症状 → 诊断 → 处理”组织。先跑 `agent-runtime doctor` 获取 config、
> data_dir、SQLite schema 与沙箱能力四项基线；再按错误码查阅
> [`API.md`](API.md) 的错误表。常见问题速查见 [`faq.md`](faq.md)。
>
> 所有 `/v1/*` 端点都要 `Authorization: Bearer <token>`，下文示例默认已带 token。

## 1. 启动失败或配置校验不通过

**症状**：`serve` 立即退出，stderr 出现 `config:` 前缀；或 `doctor` 打印
`[fail] config`。

**诊断**：

```bash
agent-runtime doctor --config ./config.json
cat ./config.json | head -40
```

- 配置文件是 JSON，不是 TOML；未知字段会被严格拒绝。
- 明文 API key 写入配置文件会拒绝启动，应改用 `provider.api_key.env`。
- `listen` 必须是回环地址，除非显式传 `--allow-remote`。

**处理**：对照 [`config.md`](config.md) 修正字段后重跑 `doctor`。环境变量
`AGENT_RUNTIME_*` 优先级高于 JSON 文件，排查时确认没有残留覆盖。

## 2. 401 unauthorized

**症状**：任意端点返回
`{"error":{"code":"unauthorized","message":"missing or invalid bearer token","retryable":false}}`。

**诊断**：`healthz` 与 `version` 同样要求鉴权。检查请求头是否为
`Authorization: Bearer <token>`，并确认 token 属于当前 `data_dir`：

```bash
agent-runtime token list
cat <data_dir>/api-token | head -c 8   # 仅看前缀定位，勿外传
```

**处理**：从正确的 `data_dir` 取 token；若刚执行过 `token rotate`，调用方需换成
新 token。401 响应带 `WWW-Authenticate: Bearer`。

## 3. 404 与 405

**症状**：`404 session_not_found`、`404 not_found`，或
`405 method_not_allowed`。

**诊断**：

- `session_not_found`：`GET /v1/sessions/{id}`、turn/message/audit 列表、
  `cancel`、`complete` 都会先校验会话存在；会话 id 前缀是 `ses_`。
- `not_found`：路径不在 13 条路由中，注意 `/v1` 前缀与复数形式。
- `method_not_allowed`：看响应 `Allow` 头确认该路径允许的方法。

**处理**：`GET /v1/sessions?limit=50` 找到正确 id；方法错误时改用 `Allow` 中列出
的方法。`GET /v1/sessions?after=<不存在>` 也会按契约返回 `404 session_not_found`。

## 4. 400 invalid_request 与 413 payload_too_large

**症状**：创建会话返回 400；或大请求返回 413。

**诊断**：

- 400 常见原因：JSON 语法错误、未知字段、`limit`/`after_seq`/`status` 不是合法值。
- 413：请求体超过 `limits.max_request_body_bytes`（默认 1 MiB）。

**处理**：用 `json` 校验器确认 body；列表参数用整数；裁剪过大的 `system_prompt`
或 metadata。错误体均包含可读的 `message`，不要只依据状态码判断。

## 5. Provider 超时、重试与 5xx

**症状**：turn 停在 `running` 很久后失败，`error_code` 为
`provider_timeout`/`internal_error`/`unavailable`；或 `doctor` 的网络检查警告。

**诊断**：

- 会话详情的 `usage` 无增长、审计里 provider 调用失败，说明请求未到达模型。
- 检查 `provider.base_url`、`provider.timeout`、`provider.max_retries` 与
  `retry_backoff`。
- 终端直连 `curl <base_url>/models`（带同样的密钥）判断网络与凭据。

**处理**：修正 base_url/密钥；对 `unavailable` 与超时可重试（响应
`retryable=true`）。`internal_error` 重试无益，需查服务端日志与 trace。

## 6. SSE 断流、重复或事件缺口

**症状**：`message.delta` 停止、重连后重复收到事件，或 `turn.finished` 缺失。

**诊断**：确认客户端实现了 `Last-Event-ID` 续传；服务端事件窗口是有界的，长期
断线会收到截断标记。检查是否经过会缓冲的代理，以及是否多个客户端争用同一会话。

**处理**：带最后事件 id 重连：

```text
GET /v1/sessions/{id}/events
Last-Event-ID: <last event id>
```

以 `turn.finished` 为终态信号，再回读消息列表校验完整性。语义见
[`streaming.md`](streaming.md)。

## 7. 409 idempotency_conflict、queue_full 与 session_terminal

**症状**：提交返回 409，`code` 为三者之一。

**诊断**：

- `idempotency_conflict`：同一 `Idempotency-Key` 配了不同请求体（key 保留 24h）。
- `queue_full`：会话待处理 turn 已达上限（8）。
- `session_terminal`：会话已 `completed`/`cancelled`/`failed`，不能再提交。

**处理**：每次新操作使用新 key；同一操作重试沿用原 key 与原 body。清空队列后再
提交；需要继续对话时新建会话。若刚重启后冲突仍在，等待 key TTL 或更换 key。

## 8. SQLite 繁忙、锁定或磁盘满

**症状**：启动或写入报 `database is locked`、`disk I/O error`、`no space left`。

**诊断**：

```bash
df -h <data_dir>
ls -l <data_dir>/agent.db*
agent-runtime doctor --config ./config.json
```

**处理**：释放磁盘；确认没有外部进程长时间占用数据库；WAL 模式下允许并发读，
但写入仍串行化，避免在外部工具里开长事务。损坏时先停机备份
`agent.db`/`-wal`/`-shm`，再按 [`recovery.md`](recovery.md) 恢复。不要手工删除
`-wal` 文件。

## 9. 工具调用 `denied` 或工作区越界

**症状**：`tool.finished` 的 outcome 为 `denied`，或文件工具返回路径拒绝。

**诊断**：

- 路径必须落在会话 `workspace` 之内，`..`、绝对路径越界都会被拒绝。
- `run_command` 必须命中 `sandbox.command_allowlist`，且环境变量受
  `env_allowlist` 限制。

**处理**：调整会话 `workspace` 与 `sandbox` 配置；不要用放宽权限掩盖越界调用。
限额（内存、CPU、进程数、输出字节）触发时同样表现为 denied。见
[`sandbox.md`](sandbox.md)。

## 10. 取消不生效或恢复后 turn 状态异常

**症状**：`POST /cancel` 后 turn 仍 `running`；或重启后未完成 turn 未继续。

**诊断**：取消需要 provider context 能及时返回；长时间阻塞的 provider 会延迟
落盘。重启恢复依赖 SQLite 中 `queued`/`running` 记录与启动日志。

**处理**：确认 `cancel` 响应里的 `cancelled_turns` 数量；检查服务端是否收到
SIGTERM 正常退出。恢复语义与手工重放见 [`recovery.md`](recovery.md)。不要手工改
数据库状态字段。

## 11. `version` 显示 `-dev` / `unknown`

**症状**：`./bin/agent-runtime version` 显示 `0.8.0-dev (unknown)`。

**诊断**：直接 `go build` 不会注入元数据；`GET /v1/version` 应返回同一组值。

**处理**：用 `make build` 或 `make release` 构建，确认 `VERSION` 与环境变量
`RELEASE_VERSION`/`RELEASE_COMMIT` 未被误设。发布归档内的二进制必须显示真实
版本与 commit；机制见 [`release.md`](release.md)。

## 12. 发布门禁或归档校验失败

**症状**：`make release-gate` 某阶段 FAIL；或 `SHA256SUMS`/`release.json` 校验
不通过。

**诊断**：打开 `out/release-gate/release-gate-report.md`，按阶段名（fmt、build、
vet、test、contract、modules、quickstart、acceptance、release-demo、release）
定位；归档阶段会解包并执行 `version`/`doctor`。

**处理**：先修复根因再重跑，不要跳过失败阶段。发布清单与产物检查见
[`../RELEASE.md`](../RELEASE.md)，门禁细节见 [`release-gate.md`](release-gate.md)。
平台相关的打包差异见 [`PLATFORMS.md`](PLATFORMS.md)。

## 13. Windows 服务无法启动

**症状**：`agent-runtime service start` 失败，或服务启动后立即停止。

**诊断**：查看 Windows 事件日志与应用 stderr；确认配置路径为绝对路径、数据目录
对服务账户可写、`listen` 为回环地址。服务模式下没有交互式终端，路径不会展开 `~`。

**处理**：用 `agent-runtime service status` 确认状态，按
[`PLATFORMS.md`](PLATFORMS.md) 的 Windows 章节核对服务账户与 Job Object 限制；
先用前台 `serve --config <绝对路径>` 验证配置，再安装服务。
