# 上手示例集

可运行的客户端示例，从“只会 curl”到“能处理断线续传”，全部不需要 API key
或联网：每个 `run.sh` 都会在临时目录里启动确定性的 OpenAI 兼容 mock provider 和
真实的 `agent-runtime serve`，跑完自动清理。

| 示例 | 客户端 | 演示内容 | 命令 |
|---|---|---|---|
| [curl](curl/README.md) | `curl` + `jq` | 健康检查、创建会话、SSE、提交 turn、messages、usage、审计 | `bash examples/curl/run.sh` |
| [sse-client](sse-client/README.md) | Go（零依赖） | SSE 协议解析、keepalive、按 turn 过滤、工具事件、持久化消息 | `bash examples/sse-client/run.sh` |
| [resume](resume/README.md) | Go（两进程） | 断线模拟、checkpoint、`messages?after_seq=` 补齐、幂等续传 | `bash examples/resume/run.sh` |
| [demo](demo/README.md) | Go | SSE 流式、`write_file`、审计、可选沙箱与 provider 重试 | `bash examples/demo/run.sh` |
| [lifecycle](lifecycle/README.md) | `curl` + `jq` | 正常 turn、取消、`kill -9` 崩溃恢复、原会话续跑 | `bash examples/lifecycle/run.sh` |
| [acceptance](acceptance/README.md) | Go + `curl` | serve → API → SSE 断线重连 → 工具 → 审计，生成验收报告 | `bash examples/acceptance/run.sh` |
| [release-demo](release-demo/README.md) | `curl` + `jq` | v0.8.0：多客户端 token、热轮换、每客户端配额、端到端 turn、期望输出对比 | `bash examples/release-demo/run.sh --check` |

完整说明、环境要求和排障见 [`docs/examples.md`](../docs/examples.md)。

## 共同前提

- Go 1.22+
- `curl`
- `jq`（curl / lifecycle / acceptance / release-demo 需要）
- 默认端口：curl / sse-client / resume 为 `7519`/`7520`；demo / lifecycle 为
  `7419`/`7420`；acceptance 为 `17419`/`17420`；release-demo 为 `17519`/`17520`
- 可用的 Go 模块代理；tracekit 固定为 `v0.5.0`，不需要同级 checkout

共用 `examples/lib/stack.sh` 的 curl / sse-client / resume 支持：

```bash
STACK_KEEP=1 bash examples/<name>/run.sh   # 保留临时目录、SQLite 和日志
STACK_AGENT_PORT=8519 STACK_MOCK_PORT=8520 bash examples/<name>/run.sh
```

其它示例使用各自的端口/保留变量（`DEMO_*`、`LIFECYCLE_*`、`ACCEPTANCE_*`、
`RELEASE_DEMO_*`），详见各自 README。

## 推荐阅读顺序

1. **curl**：先把 API 请求/响应和 SSE 文本看清楚。
2. **sse-client**：把 curl 手工步骤变成可复用的 Go 客户端。
3. **resume**：处理真实网络里一定会发生的断线、丢事件和客户端重启。

每个示例也可以直接指向已经运行的 `serve`，详见各自的 README。

发布验收时额外运行 [`release-demo`](release-demo/README.md)：它把 v0.8.0 的
多客户端鉴权、配额、轮换和端到端 turn 串起来，并校验固定输出。
