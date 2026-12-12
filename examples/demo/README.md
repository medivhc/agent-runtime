# agent-runtime 端到端 demo

这个 demo 不需要任何 API key，也不需要联网。它会在本机启动：

1. 一个确定性的 OpenAI 兼容 mock provider（`examples/demo/mock-openai`）
2. `agent-runtime serve`（真实 SQLite、session manager、engine、工具、审计、SSE）
3. 一个 HTTP 客户端（`examples/demo/client`），创建会话、提交 turn、实时消费 SSE

mock provider 第一次被调用时返回 `write_file` tool call，engine 执行工具后把结果回填给
模型；第二次调用返回最终文本。整个链路与接入真实模型时完全一致。

## 一键运行

```bash
bash examples/demo/run.sh
```

脚本会构建并启动所有组件，输出类似：

```text
session: ses_...
workspace: /tmp/agent-runtime-demo.xxxx/workspace

turn: turn_... (queued)

--- events ---

[tool.started] write_file call_demo_1

[tool.finished] write_file succeeded
已写入 hello.txt（agent-runtime demo）。
--- turn finished: completed ---

--- persisted messages ---
user      ...
assistant
tool      call_demo_1      {"bytes":30,"path":"hello.txt"}
assistant 已写入 hello.txt（agent-runtime demo）。

--- audit (last 8) ---
session.create           ok        ses_...
turn.queued              ok        turn_...
turn.start               ok        turn_...
tool.start               ok        write_file
tool.finish              ok        write_file
turn.finish              ok        turn_...

--- workspace artifact ---
-rw-r--r-- ... hello.txt
hello from agent-runtime demo
--- demo complete ---
```

## 依赖

- Go 1.22+
- `curl`（仅用于等待健康检查）
- 可用端口 `127.0.0.1:7419`（runtime）和 `127.0.0.1:7420`（mock）

端口冲突时覆盖：

```bash
DEMO_AGENT_PORT=8419 DEMO_MOCK_PORT=8420 bash examples/demo/run.sh
```

保留临时目录（含 SQLite、日志、生成的文件）便于排障：

```bash
DEMO_KEEP=1 bash examples/demo/run.sh
```

## 演示工具沙箱

默认 demo 只使用 `write_file`。打开沙箱场景后，mock provider 会依次：

1. 写入 `hello.txt`
2. 调用 `run_command` 执行 allowlist 中的 `ls -1`
3. 再次调用 `run_command` 尝试 `rm -rf hello.txt`（不在 allowlist 中，必须被拒绝）
4. 根据工具结果给出最终答复

```bash
DEMO_SANDBOX=1 bash examples/demo/run.sh
```

输出中会看到两个工具调用：

```text
[tool.started] run_command call_demo_2
[tool.finished] run_command succeeded
[tool.started] run_command call_demo_3
[tool.finished] run_command denied
```

`ls` 的真实 stdout 会作为 tool 消息写回模型；`rm` 在启动进程之前就被策略拒绝，
`hello.txt` 仍然存在。demo 使用的配置：

```json
{
  "sandbox": {
    "enabled": true,
    "command_allowlist": ["ls"],
    "env_allowlist": ["PATH"],
    "max_timeout": "10s",
    "max_output_bytes": 65536
  }
}
```

要点：

- `run_command` 默认不注册；只有 `command_allowlist` 非空且 `sandbox.enabled=true` 时才会出现在工具列表中。
- `argv` 是数组，不经过 shell，因此 `;`、`|`、`$()` 不会被解释。
- 命令在独立进程组中执行，超时会先 `SIGTERM` 再 `SIGKILL` 整个进程组。
- stdout/stderr 有上限，超出部分标记 `truncated`。
- 环境变量默认清空，只保留固定的 `PATH/HOME/TMPDIR/LANG`；额外变量必须列入 `env_allowlist`。

## 演示重试策略

mock provider 支持 `-fail-first N`：前 N 次请求返回 500，之后成功。用它可以验证
`provider.max_retries` / `retry_backoff` 配置：

```bash
DEMO_FAIL_FIRST=1 bash examples/demo/run.sh
```

provider 会在首个 delta 之前重试，turn 最终仍完成。把配置里的 `max_retries` 改成
`0` 后同一个 demo 会在第一次 500 时失败，可用于对比。重试退避由
`retry_backoff` / `retry_max_backoff` 控制。

## 换成真实模型

demo 的配置就是一个普通 `serve` 配置。接入 OpenAI 兼容服务时：

```json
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
```

```bash
export OPENAI_API_KEY=sk-...
agent-runtime serve --config ./config.json
```

然后按 [`docs/API.md`](../../docs/API.md) 调用 API，或复用 `examples/demo/client`：

```bash
TOKEN=$(cat ~/.agent-runtime/api-token)
go run ./examples/demo/client \
  -base http://127.0.0.1:7419 \
  -token "$TOKEN" \
  -workspace /path/to/workspace \
  -input "列出当前目录并总结"
```

## 文件

| 文件 | 作用 |
|---|---|
| `run.sh` | 构建 + 启动 mock/runtime/client + 清理 |
| `mock-openai/main.go` | OpenAI Chat Completions mock（流式 tool call） |
| `client/main.go` | 创建会话、SSE 消费、消息/审计打印 |

## 排障

- **端口占用**：用 `DEMO_AGENT_PORT` / `DEMO_MOCK_PORT` 覆盖。
- **看不到事件**：先确认 `GET /v1/healthz` 返回 200，再检查 `server.log`。
- **工具被拒绝**：session 的 `workspace` 必须是已存在的目录，且文件路径不能越界。
- **重试不生效**：确认 `provider.max_retries > 0`，并检查 mock 的 `-fail-first` 参数。
