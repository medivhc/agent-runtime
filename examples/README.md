# 上手示例集

可运行的客户端示例，从“只会 curl”到“能处理断线续传”，全部不需要 API key
或联网：每个 `run.sh` 都会在临时目录里启动确定性的 OpenAI 兼容 mock provider 和
真实的 `agent-runtime serve`，跑完自动清理。

| 示例 | 客户端 | 演示内容 | 命令 |
|---|---|---|---|
| [curl](curl/README.md) | `curl` + `jq` | 健康检查、创建会话、SSE、提交 turn、messages、usage、审计 | `bash examples/curl/run.sh` |
| [sse-client](sse-client/README.md) | Go（零依赖） | SSE 协议解析、keepalive、按 turn 过滤、工具事件、持久化消息 | `bash examples/sse-client/run.sh` |
| [resume](resume/README.md) | Go（两进程） | 断线模拟、checkpoint、`messages?after_seq=` 补齐、幂等续传 | `bash examples/resume/run.sh` |
| [release-demo](release-demo/README.md) | `curl` + `jq` | v0.7.0 GA：多客户端 token、热轮换、每客户端配额、端到端 turn、期望输出对比 | `bash examples/release-demo/run.sh --check` |

完整说明、环境要求和排障见 [`docs/examples.md`](../docs/examples.md)。

## 共同前提

- Go 1.22+
- `curl`
- `jq`（仅 curl 示例需要）
- 默认端口 `7519`（agent-runtime）和 `7520`（mock provider）；冲突时设置
  `STACK_AGENT_PORT` / `STACK_MOCK_PORT`
- 仓库需要与 `tracekit` 位于同一父目录（`go.mod` 使用
  `replace medivhc/tracekit => ../tracekit`）

所有示例都支持：

```bash
STACK_KEEP=1 bash examples/<name>/run.sh   # 保留临时目录、SQLite 和日志
STACK_AGENT_PORT=8519 STACK_MOCK_PORT=8520 bash examples/<name>/run.sh
```

## 推荐阅读顺序

1. **curl**：先把 API 请求/响应和 SSE 文本看清楚。
2. **sse-client**：把 curl 手工步骤变成可复用的 Go 客户端。
3. **resume**：处理真实网络里一定会发生的断线、丢事件和客户端重启。

每个示例也可以直接指向已经运行的 `serve`，详见各自的 README。

发布验收时额外运行 [`release-demo`](release-demo/README.md)：它把 v0.7.0 GA 的
多客户端鉴权、配额、轮换和端到端 turn 串起来，并校验固定输出。
