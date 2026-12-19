# GA 发布检查清单（P7）

本清单是 `p7-ga-hardening` 阶段的准入门槛。所有项必须在候选 commit 上执行并留下
结果（CI 日志、验收报告或发布记录）。任何一项失败都不应打 GA 标签。

## 1. 代码与依赖

- [ ] `git status` 干净，分支基于最新 `main`，且 `main` 未被直接修改
- [ ] `go build ./...`
- [ ] `go vet ./...`
- [ ] `gofmt -l` 无输出（`make fmt`）
- [ ] `go test ./... -count=1`
- [ ] `go test -race ./... -count=1`（至少覆盖 `internal/api`、`internal/engine`）
- [ ] `AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run Contract -count=1`
- [ ] 依赖审计：`make release-gate` 的 `modules` 阶段通过（含 tracekit 重定向
      校验和比对），且 `go mod tidy` 后无 diff。`go mod verify` 对重定向模块的
      已知限制见 [`release-gate.md`](./release-gate.md) §4
- [ ] 无新增 `TODO` / `FIXME` 阻塞项；已知限制写入文档

## 2. 鉴权与多客户端

- [ ] 首次启动生成 `<data_dir>/api-token`，权限为 `0600`
- [ ] 单行裸 token 向后兼容（`default` 客户端）
- [ ] `client_id:token` 多客户端可同时鉴权，`client_id` 写入会话
- [ ] token 文件热加载：`token rotate` 后无需重启，旧 token 在 `-keep` 窗口内仍有效
- [ ] 权限过宽、符号链接、重复 token、空文件时失败关闭（全部 401）
- [ ] I2 公开标准接口 `GET /healthz`、`GET /version`、`GET /metrics?format=json`、
      `GET /api/trace/tail?lines=N` 无需 Bearer token，字段、`lines/limit` 边界、
      `Cache-Control: no-store` / `X-Content-Type-Options: nosniff`、统一
      `405 method_not_allowed` + `Allow: GET` 符合 [`docs/API.md`](./API.md) §1.5
      （`make acceptance` 覆盖 `standard.healthz`、`standard.version`、
      `standard.metrics`、`standard.trace_tail`、`standard.methods`、
      `standard.metrics_aliases`、`standard.trace_validation` 7 项检查）
- [ ] `agent-runtime token list` 不输出明文 token
- [ ] MCP stdio 适配器：`mcp_servers` 配置的服务器完成 `initialize` 后按能力注册
      `tools/list` 工具（`mcp_<server>_<tool>`）、`resources` 辅助工具
      （`mcp_<server>_list_resources`、`mcp_<server>_read_resource`）与 `prompts`
      辅助工具（`mcp_<server>_list_prompts`、`mcp_<server>_get_prompt`）；工具调用、
      `isError` 归一化（`error_code=mcp_tool_error`）、resource 文本/二进制 blob 渲染、
      prompt 参数替换与图片/嵌入资源渲染以及 `tool.start`/`tool.finish` 审计符合
      [`config.md`](./config.md) §2.6；`notifications/tools/list_changed`、
      `notifications/resources/list_changed`、`notifications/prompts/list_changed`
      通知合并并异步原子替换该服务器目录（新增/更新/移除，保留辅助工具，刷新失败
      保留上一版）。`ACCEPTANCE_MCP=1 make acceptance` 覆盖 `mcp.tool_call`、
      `mcp.error`、`mcp.resources_list`、`mcp.resource_read`、`mcp.prompts_list`、
      `mcp.prompt_get`、`mcp.list_changed`、`mcp.catalog_replace`、`mcp.audit` 9 项
      检查；P56 resources 阶段为 29 项，P57 prompts 阶段为 31 项，P58 list_changed
      起为 33 项）
- [ ] 审计只记录 `client_id` 与状态，不记录 Authorization / token / body
- [ ] `Last-Event-ID` 与 SSE 请求同样要求鉴权

## 3. 并发与配额

- [ ] 全局 `limits.max_concurrent_sessions` 超限时会话排队而非丢弃
- [ ] `limits.max_concurrent_sessions_per_client` 独立生效，一个客户端不影响其他客户端
- [ ] `limits.max_concurrent_requests_per_client` 返回 `429 client_quota_exceeded`，
      带 `Retry-After` 与可重试错误体
- [ ] SSE 断开/取消后 HTTP 配额立即释放
- [ ] 排队 turn 在 worker 释放后自动继续，最终状态为 `completed`/`failed`
- [ ] 取消 running + queued turn 不会泄漏 worker、配额槽或 SQLite 锁
- [ ] 压测：多客户端并发提交，观察无死锁、无重复执行、无事件乱序
- [ ] 长稳：目标部署按运维周期运行 ≥24h soak，无请求错误、工作区/审计链校验通过、
      优雅退出，并归档报告与原始样本（默认入口见 §6，工具说明见
      [`bench/soak/README.md`](../bench/soak/README.md)）

## 4. SSE 断点续传边界

- [ ] 无 `Last-Event-ID`：只订阅实时事件
- [ ] `Last-Event-ID` 等于最新 id：不重复回放
- [ ] 窗口内断线：按 id 升序、恰好一次回放，文本无缺口/重复
- [ ] 窗口外断线：返回 `X-SSE-Replay-Truncated: true`，客户端改用 `/messages?after_seq=`
- [ ] 未来 id / 未知会话：标记截断，不静默卡住
- [ ] 负数、非整数 id：`400 invalid_request`
- [ ] 回放与实时注册在同一临界区，重连期间发布的事件不丢失
- [ ] 慢客户端不会阻塞 turn；被丢弃事件可通过重连回放或消息接口补齐

## 5. 数据与恢复

- [ ] 从 0.6 数据库升级：`0002_client_quota.sql` 幂等执行，旧会话归入 `default`
- [ ] 启动恢复幂等：重复执行不会重复 turn / 重复审计
- [ ] 进程崩溃后 running turn 标记为 interrupted，重启可续跑
- [ ] 工作区路径约束、沙箱 allowlist、rlimit 与 Landlock 行为符合文档
- [ ] 备份/恢复演练：复制 `agent.db` 后 `doctor` 与 `replay` 正常
- [ ] 数据保留与离线 `gc`：停止 `serve` 后执行；`--dry-run` 只读不写审计；
      `--session-retention` 只删除过期且无 queued/running turn 的非活动会话并级联 5 类子表；
      `audit_events` 与 `credential_leases` 永久保留；`session.delete`/`gc.run` 后哈希链
      仍可验证（`make acceptance` 覆盖 `gc.dry_run`、`gc.session_purge`、
      `gc.idempotency`、`gc.compliance_retention`、`gc.audit_chain` 5 项检查；
      语义见 [`recovery.md`](./recovery.md) §3）

## 6. 验收与发布产物

- [ ] `make release-gate` 全绿，报告 `out/release-gate/release-gate-report.md`
      已归档（含验收、demo、归档校验和与解包 `version`/`doctor` 证据）。
- [ ] `make quickstart`
- [ ] `make acceptance`（serve → API → I2 公开标准接口加固矩阵 → SSE 断线重连 →
      audit → 停止 serve → 离线数据保留/`gc`，报告无失败项；当前默认 24 项检查，
      `ACCEPTANCE_SANDBOX=1` 为 27 项，`ACCEPTANCE_CREDENTIALS=1` 为 30 项并覆盖
      凭据注入/越权与内网拒绝/lease 审计/秘密不外泄，`ACCEPTANCE_MCP=1` 为 33 项并
      覆盖 MCP 工具、resources、prompts 与 list_changed 目录刷新注册/调用/错误
      归一化/审计（P56 resources 阶段为 29 项、P57 prompts 阶段为 31 项）；四种模式
      都追加 5 项 `gc.*` 检查）
- [ ] `make soak`（有界长稳：RSS/SQLite WAL 采样、审计链验证、I2 标准接口/加固
      响应头/405 检查与 SIGTERM 优雅退出；JSON 报告记录
      `load_avg_start`/`load_avg_end` 负载上下文）
- [ ] 目标环境按运维周期执行 ≥24h 长稳并归档报告：
      `SOAK_TURNS=0 SOAK_DURATION=24h SOAK_WORKERS=4 SOAK_SAMPLE_INTERVAL=1m SOAK_OUT=out/soak-24h bash scripts/soak-smoke.sh`
      → `out/soak-24h/soak-report.{json,md}`；若使用回归集成入口
      `bench/soak/run.sh`，同时归档 `$OUT/soak.json`（逐样本序列）与
      `$OUT/soak-report.md`（分工与参数见 [`bench/soak/README.md`](../bench/soak/README.md)）
- [ ] `make release-demo`（多客户端鉴权、配额、轮换与端到端 turn，输出与
      `examples/release-demo/expected-output.txt` 一致）
- [ ] `make release` 生成所有目标平台归档、`SHA256SUMS`、`release.json`
- [ ] 解压每个归档，运行 `agent-runtime version` 与 `agent-runtime doctor`
- [ ] `GET /v1/version` 的 version/commit/build_date/schema_version 与产物一致
- [ ] `VERSION` 与 `CHANGELOG.md` 已更新，日期正确
- [ ] README、`docs/API.md`、`docs/config.md`、`docs/release.md` 与实现一致
- [ ] 发布说明（`RELEASE_NOTES.md`）列出破坏性变更、升级步骤与回滚步骤
- [ ] 回滚路径已按 `docs/upgrade.md` 演练，并保留升级前快照与旧二进制
- [ ] 可执行证据归档：`make acceptance` / `make release-demo` 报告、
      [`docs/benchmarks.md`](./benchmarks.md) 与
      [`docs/product-acceptance.md`](./product-acceptance.md) 一并附在发布记录中

## 7. 运行与安全

- [ ] 默认只监听 loopback；远程监听需要显式 `--allow-remote`
- [ ] 反向代理/隧道场景强制 TLS，文档给出配置示例
- [ ] 日志、审计、错误消息不含 token、API key、请求体或工具输出中的秘密
- [ ] 429/401/5xx 不泄露客户端列表或内部路径
- [ ] 资源上限（body、context、tool result、sandbox）均有回归测试

## 8. 签字

| 角色 | 姓名 | 日期 | 结果 |
|---|---|---|---|
| 实现 | | | |
| 评审 | | | |
| 发布 | | | |

发布记录附：候选 commit、`make check` 日志、验收报告路径、`release.json` 路径、
`SHA256SUMS` 摘要。

## 9. MCP client roots 验收补充（P59）

- [ ] MCP 客户端 roots 能力可被服务端验证：`initialize` 在配置 `workspace_root` 时
      声明 `roots`（`listChanged=false`），服务端发起的 `roots/list` 返回唯一
      `workspace` 根（转义绝对 `file://` URI），目录刷新后仍可应答；`ACCEPTANCE_MCP=1
      make acceptance` 覆盖 `mcp.roots_list` 并将 `mcp.audit` 扩展到 9 个 MCP 工具
      （P56 resources 阶段为 29 项，P57 prompts 阶段为 31 项，P58 list_changed 阶段为 33 项，
      P59 roots 起为 34 项）
