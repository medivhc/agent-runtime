# agent-runtime

**个人 Agent 执行引擎（Go 单二进制）。**

把"运行一个可靠的 AI agent"所需的一切打包成一个跨平台二进制：工具沙箱、凭据代理、
会话持久化、审计日志。可跑在任意设备上，被 nexus 网络编排（`nexus publish` 直接发布）。

## 设计目标

1. **单二进制**：无 Python/Node 依赖，scp 过去就能跑
2. **工具沙箱**：工具调用跑在受控环境（工作区白名单、命令过滤、资源限额）
3. **凭据代理**：agent 永远拿不到明文密钥——通过本地 vault 代理按授权取用（对接 nexus vault）
4. **会话持久化**：会话/工具调用历史落盘，可续跑、可回放（借鉴 platoon 的录制回放思想）
5. **审计**：每次工具调用、凭据取用都有结构化日志
6. **编排**：暴露 HTTP API，接受上层（nexus/人）派发的任务

## 技术选型（W-01 复核）

- Go 1.22+，依赖最小化
- 模型调用层抽象 LLMProvider 接口（OpenAI 兼容协议起步）
- 本地存储 SQLite（modernc.org/sqlite 纯 Go 驱动，免 cgo）

## 快速开始（无需 API key）

```bash
bash examples/demo/run.sh
```

该 demo 在本机启动一个确定性的 OpenAI 兼容 mock provider，走完整的
`HTTP API → engine → provider 流式 → write_file 工具 → 审计/SSE` 链路，最后在临时
工作区生成 `hello.txt`。说明与可配置项见 [`examples/demo/README.md`](examples/demo/README.md)。

接入真实模型：

```bash
export OPENAI_API_KEY=sk-...
cat > config.json <<'JSON'
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "workspace_root": "~/.agent-runtime/workspaces",
  "provider": {
    "type": "openai",
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-4o-mini",
    "api_key": { "source": "env", "env": "OPENAI_API_KEY" },
    "timeout": "120s",
    "max_retries": 4,
    "retry_backoff": "500ms",
    "retry_max_backoff": "8s"
  }
}
JSON
go run ./cmd/agent-runtime serve --config ./config.json
TOKEN=$(cat ~/.agent-runtime/api-token)
curl -sS -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7419/v1/healthz
```

Provider 超时、重试次数和指数退避均可通过配置文件或
`AGENT_RUNTIME_PROVIDER_*` 环境变量调整；流式中断、取消和工具调用补全的语义见
[`docs/streaming.md`](docs/streaming.md)。

## 工具沙箱与 `run_command`

`run_command` 默认关闭。配置非空 allowlist 后才会注册：

```json
{
  "sandbox": {
    "enabled": true,
    "max_timeout": "30s",
    "max_output_bytes": 1048576,
    "command_allowlist": ["ls", "/bin/cat"],
    "env_allowlist": ["PATH", "LANG"],
    "landlock": "auto"
  }
}
```

或使用环境变量：

```bash
export AGENT_RUNTIME_SANDBOX_ENABLED=true
export AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST="ls,/bin/cat"
```

命令以 argv 数组执行，不经过 shell；工作区外的路径、符号链接逃逸、未授权命令都会
被拒绝。Linux 上另有独立进程组、rlimit、清理后的环境变量和 Landlock 文件视图。
能力与限制见 [`docs/sandbox.md`](docs/sandbox.md)。

检查本机能力：

```bash
go run ./cmd/agent-runtime doctor
```

离线演示允许和拒绝两条路径：

```bash
DEMO_SANDBOX=1 bash examples/demo/run.sh
```

## 工作包

见 docs/coordinator/00-overview.md 与 issues。

## 文档与契约

- 总体设计：[`docs/DESIGN.md`](docs/DESIGN.md)
- HTTP API：[`docs/API.md`](docs/API.md)
- 流式响应与取消：[`docs/streaming.md`](docs/streaming.md)
- 工具沙箱：[`docs/sandbox.md`](docs/sandbox.md)
- 会话恢复与并发：[`docs/recovery.md`](docs/recovery.md)
- 可观测性（tracekit）：[`docs/tracing.md`](docs/tracing.md)
- 端到端集成联调：[`docs/e2e.md`](docs/e2e.md)
- API 契约测试：[`internal/api/contract_test.go`](internal/api/contract_test.go)
- 契约与实现差距：[`docs/api-contract-gaps.md`](docs/api-contract-gaps.md)
