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

## 工作包

见 docs/coordinator/00-overview.md 与 issues。

## 文档与契约

- 总体设计：[`docs/DESIGN.md`](docs/DESIGN.md)
- HTTP API：[`docs/API.md`](docs/API.md)
- 流式响应与取消：[`docs/streaming.md`](docs/streaming.md)
- 会话恢复与并发：[`docs/recovery.md`](docs/recovery.md)
- 可观测性（tracekit）：[`docs/tracing.md`](docs/tracing.md)
- 端到端集成联调：[`docs/e2e.md`](docs/e2e.md)
- API 契约测试：[`internal/api/contract_test.go`](internal/api/contract_test.go)
- 契约与实现差距：[`docs/api-contract-gaps.md`](docs/api-contract-gaps.md)
