# 常见问题（FAQ）

> 12 条高频问题，按“安装/配置 → 鉴权 → 流式与幂等 → 数据与工具 → 发布”排列。
> 逐条排障步骤见 [`troubleshooting.md`](troubleshooting.md)；发版流程见
> [`../RELEASE.md`](../RELEASE.md)；完整字段见 [`API.md`](API.md)。

## Q1. 怎样在五分钟内确认程序能跑？

运行仓库自带的确定性 demo，它不需要 API key：

```bash
bash examples/demo/run.sh
```

脚本会构建二进制、启动 mock provider 与真实 `serve`，创建会话、订阅 SSE、
提交 turn，并打印消息、审计链和工具产物。跨进程的取消/崩溃恢复见
`bash examples/lifecycle/run.sh`。细节见 [`quickstart.md`](quickstart.md)。

## Q2. 如何配置真实模型与 API key？

复制 [`../config.example.json`](../config.example.json) 为 `config.json`，设置
`provider.base_url`、`provider.model`，并让 `provider.api_key.env` 指向保存
密钥的环境变量（例如 `OPENAI_API_KEY`）。配置优先级为：

```text
内置默认值 < --config JSON < AGENT_RUNTIME_* 环境变量
```

明文 API key 不允许写进配置文件。字段与环境变量对照见
[`config.md`](config.md)。

## Q3. 为什么 `serve` 拒绝监听 `0.0.0.0`？

默认只允许回环地址，防止把未鉴权的服务暴露到网络。确需对外监听时显式加
`--allow-remote`，并确保 token、防火墙与 TLS 终止层都已就绪：

```bash
agent-runtime serve --config ./config.json --allow-remote
```

## Q4. API token 如何生成、查看和轮换？

token 文件位于 `<data_dir>/api-token`，权限为 `0600`：

```bash
agent-runtime token list                    # client_id + 指纹，不显示明文
agent-runtime token add -client ops         # 生成并打印一次新 token
agent-runtime token rotate -client default -keep 2
agent-runtime token remove -client ops
```

轮换后用新 token 发一次 `GET /v1/version` 验证。`token add` 打印的明文只出现
一次，请立即写入调用方密钥库。

## Q5. 为什么连 `healthz` 也返回 401？

所有 `/v1/*` 端点（包括 `healthz` 与 `version`）都要求
`Authorization: Bearer <token>`，`healthz` 不豁免鉴权。检查请求头是否拼写正确、
token 是否来自正确的 `data_dir`，以及是否在轮换后仍使用旧 token。错误体为
`{"error":{"code":"unauthorized",...}}`。

## Q6. SSE 断线后如何只补发缺失事件？

客户端携带最后收到的事件 id 重连：

```text
GET /v1/sessions/{id}/events
Last-Event-ID: <last event id>
```

服务端从该 id 之后继续推送；如果 id 已滑出内存窗口，会先发送截断标记，再补发
窗口内可见事件。不要从头重放整个会话。事件字段与顺序见
[`streaming.md`](streaming.md)。

## Q7. 同一请求重试会不会创建两个会话或两个 turn？

不会。对 `POST /v1/sessions` 与 `POST /v1/sessions/{id}/turns` 携带相同的
`Idempotency-Key` 且请求体一致时，会返回首次响应；不同请求体复用同一 key 返回
`409 idempotency_conflict`。key 在 SQLite 中保留 24 小时。客户端应保证“同一次
业务操作复用同一 key，新操作换新 key”。

## Q8. 数据存在哪里？如何备份和迁移？

默认在 `~/.agent-runtime/agent.db`（可用 `data_dir` 修改），包含会话、turn、
消息、审计链、幂等 key 与 provider 计费记录。备份时停机或使用 SQLite 在线备份，
并一并复制 `-wal` / `-shm` 文件。迁移到新机器时整个 `data_dir` 一起复制；
schema 升级由启动时的迁移自动完成，详见 [`recovery.md`](recovery.md)。

## Q9. 工具调用返回 `denied` 是什么意思？

表示请求被沙箱策略拒绝，而不是工具执行失败：路径越出工作区、命令不在
`command_allowlist`、或资源限额（内存/CPU/进程数/输出字节）被触发。审计与 SSE
会把 outcome 标为 `denied`。检查 `sandbox` 配置与工作区根目录；策略与限额说明见
[`sandbox.md`](sandbox.md)。

## Q10. 如何取消正在运行的 turn，或正常结束会话？

```text
POST /v1/sessions/{id}/cancel     # 取消 queued/running turn，返回 cancelled_turns
POST /v1/sessions/{id}/complete   # 将会话置为 completed
```

取消会通过 provider context 传播到正在进行的模型调用，并等待 worker 落盘
`cancelled`；已流出的 assistant 文本会保留为部分消息。对 `completed` 会话再提交
turn 会得到 `409 session_terminal`。

## Q11. `version` 里的 `0.8.0-dev`、`unknown` 是正常的吗？

是。`go build ./cmd/agent-runtime` 不注入元数据，默认显示 `0.8.0-dev` 且
commit/build_date 为 `unknown`。发布构建由 `Makefile` / `scripts/release.sh` 用
`-ldflags` 注入真实值。用 `make build` 后执行 `./bin/agent-runtime version`
应看到 `0.8.0 (<commit>) built <date>`。机制见 [`release.md`](release.md)。

## Q12. 如何升级到新版本，失败时怎么回滚？

按 [`upgrade.md`](upgrade.md)：备份 `data_dir`，替换二进制，启动后确认迁移成功、
会话与未完成 turn 可恢复。回滚时先恢复数据库备份再换回旧二进制——旧版本遇到更高
的 schema 版本会拒绝启动。发布侧的完整清单见 [`../RELEASE.md`](../RELEASE.md)。
