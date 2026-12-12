# 一键验收（P6）

`examples/acceptance/run.sh` 用**真实二进制 + 真实 HTTP/SSE + 真实 SQLite**
完成 `serve → API → SSE → audit` 验收，并在 SSE 流中途注入一次断线，验证
`Last-Event-ID` 重连能无缺口补齐事件。脚本不需要 API key 或外网。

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

沙箱运行是 15 项检查，默认（关闭沙箱）是 12 项；完整记录见
[`docs/sandbox-acceptance.md`](../../docs/sandbox-acceptance.md)。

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
- session 与 turn id
- SSE 首个事件 id、断线前事件数、重连回放事件数、重建文本
- 检查表：healthz、version、session、turn、SSE 首 delta、断线、完成、
  重连、消息落盘、工作区文件、审计动作、审计哈希链

失败时脚本退出码非 0，并打印 server/mock 日志尾部；报告仍会尽量写出。

## 覆盖的路径

```text
examples/acceptance/run.sh
  ├─ go build ./cmd/agent-runtime      （真实发布二进制）
  ├─ go build ./examples/demo/mock-openai
  ├─ go build ./examples/acceptance/client
  ├─ mock-openai -delay 1500ms
  ├─ agent-runtime serve --config ...
  └─ acceptance-client
       ├─ GET /v1/healthz
       ├─ GET /v1/version
       ├─ POST /v1/sessions
       ├─ GET /v1/sessions/{id}/events   （SSE 连接 #1）
       ├─ POST /v1/sessions/{id}/turns
       ├─ 读取首个 message.delta 后断开连接
       ├─ GET /v1/sessions/{id}/turns    （等待 completed）
       ├─ GET /v1/sessions/{id}/events   （Last-Event-ID 重连）
       ├─ GET /v1/sessions/{id}/messages
       ├─ 读取工作区 hello.txt
       ├─ GET /v1/sessions/{id}/audit
       └─ GET /v1/audit/verify
```
