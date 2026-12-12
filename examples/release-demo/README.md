# v0.7.0 发布演示

`run.sh` 是一键、可复现的 v0.7.0 GA 演示：用**真实二进制、真实 HTTP/SSE 和真实
SQLite**，在临时目录里跑完发布验收的主要路径，不需要 API key 或外网。
它输出的摘要会与 [`expected-output.txt`](expected-output.txt) 对比，因此可以用作
CI/发布门禁。

## 运行

```bash
bash examples/release-demo/run.sh
# 或
make release-demo

# 额外校验输出与 expected-output.txt 完全一致
bash examples/release-demo/run.sh --check
```

默认端口：runtime `127.0.0.1:17519`，mock provider `127.0.0.1:17520`。冲突时：

```bash
RELEASE_DEMO_AGENT_PORT=18519 RELEASE_DEMO_MOCK_PORT=18520 \
  bash examples/release-demo/run.sh
```

保留临时目录（SQLite、日志、workspace）排障：

```bash
RELEASE_DEMO_KEEP=1 bash examples/release-demo/run.sh
```

## 演示内容

```text
examples/release-demo/run.sh
  ├─ go build ./cmd/agent-runtime       （注入 VERSION/commit/build_date）
  ├─ go build ./examples/demo/mock-openai
  ├─ agent-runtime version              （0.7.0 (<commit>) built <date>）
  ├─ agent-runtime serve --config ...   （临时 data_dir，token 0600）
  ├─ GET  /v1/healthz                   （无 token → 401）
  ├─ GET  /v1/version                   （version=0.7.0, schema_version=2）
  ├─ agent-runtime token add -client ci
  ├─ POST /v1/sessions                  （client_id=ci）
  ├─ GET  /v1/sessions/{id}/events      （SSE 连接 #1）
  ├─ POST /v1/sessions/{id}/turns       （write_file → hello.txt）
  ├─ GET  /v1/sessions/{id}/messages    （assistant 回复落盘）
  ├─ GET  /v1/sessions/{id}             （usage 记账）
  ├─ GET  /v1/audit/verify              （哈希链完整）
  ├─ GET  /v1/sessions/{id}/events      （SSE #2 占满每客户端请求配额）
  ├─ GET  /v1/healthz                   （同客户端 → 429 + Retry-After）
  ├─ GET  /v1/healthz                   （另一客户端 → 200）
  ├─ 断开 SSE #2                        （配额槽释放 → 200）
  ├─ agent-runtime token rotate -keep 2 （新旧 token 同时有效）
  └─ agent-runtime token rotate -keep 1 （旧 token 淘汰 → 401）
```

## 输出

摘要（stdout）固定为 18 个检查项，最后一行是：

```text
RESULT: PASS (18 checks)
```

报告写入：

```text
out/release-demo/release-demo.json
out/release-demo/release-demo.md
```

JSON 报告包含 version/commit/build_date/schema_version、session/turn id 和检查
列表；Markdown 报告内嵌同一份摘要。失败时脚本退出码非 0，打印 server/mock 日志
尾部，并保留临时目录。

## 与 acceptance 的区别

- [`examples/acceptance/run.sh`](../acceptance/README.md) 是 P6 的全面验收：SSE 断线
  重连、`Last-Event-ID` 回放、消息补齐、完整 acceptance 报告。
- 本演示聚焦 **v0.7.0 GA 新增能力**：多客户端 token、热轮换、每客户端请求配额、
  版本/schema 元数据、审计链和可比较的期望输出。

两者互补，发布前都建议跑。
