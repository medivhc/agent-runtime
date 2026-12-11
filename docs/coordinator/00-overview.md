# agent-runtime 协调者总览

> 2026-12-11 建仓。目标：Go 单二进制个人 Agent 执行引擎。

## 阶段与门槛

**阶段 0**：W-01 设计评审 ─▶ W-02 骨架

**阶段 1（串行）**
- W-10 会话与持久化（SQLite schema、会话生命周期、续跑）
- W-11 LLMProvider 抽象 + OpenAI 兼容客户端（流式、重试、计费统计）
- W-12 工具框架（注册、调用协议、JSON schema 校验）
- W-13 工具沙箱（工作区白名单、命令过滤、超时/内存限额）
- W-14 凭据代理（对接 nexus vault、按授权取用、无明文落盘）
- W-15 HTTP API + 审计日志 + e2e

**门槛 G1**：e2e 场景（派任务→agent 跑工具→产出）全绿。

## 决策记录

- D1：Go；SQLite 用 modernc.org/sqlite（纯 Go）
- D2：MVP 先 OpenAI 兼容协议一种 Provider
- D3：沙箱 MVP 用进程级隔离（子进程+限额），不做容器
