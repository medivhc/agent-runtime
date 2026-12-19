# 配置与 CLI

agent-runtime 是单二进制。所有可调参数都能写进一个 JSON 配置文件，也能用
`AGENT_RUNTIME_*` 或组合标准前缀 `PLTN_*` 环境变量覆盖（环境变量优先）。完整的可复制样例见
[`config.example.json`](../config.example.json)。

## 1. 配置来源与优先级

```text
内置默认值  <  --config 指定的 JSON 文件  <  AGENT_RUNTIME_* 环境变量  <  PLTN_* 环境变量
```

- 配置文件严格解析：未知字段会让进程直接报错，避免拼写错误被静默忽略。
- `agent-runtime doctor` 会加载同一份配置并逐项检查，建议先跑它。
- 所有路径都支持 `~` 展开。
- I2 组合标准使用 `PLTN_`（platoon-native）前缀，并兼容历史 `AGENT_RUNTIME_*` 与
  `AGENT_TRACE*`；同名设置同时存在时 `PLTN_` 优先。
  `AGENT_RUNTIME_<NAME>` 对应 `PLTN_<NAME>`（共享短名）和
  `PLTN_AGENT_RUNTIME_<NAME>`（模块作用域名），例如 `PLTN_LISTEN` /
  `PLTN_AGENT_RUNTIME_LISTEN` 都覆盖 `listen`。追踪变量为
  `PLTN_TRACE`、`PLTN_TRACE_DIR`（也接受 `PLTN_TRACE_PATH`）、`PLTN_TRACE_LEVEL`、
  `PLTN_TRACE_CAPACITY`，优先于 `AGENT_TRACE*`。

## 2. 字段说明

### 2.1 顶层

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `listen` | string | `127.0.0.1:7419` | HTTP 监听地址。非回环地址必须加 `--allow-remote` |
| `data_dir` | string | `~/.agent-runtime` | SQLite（`agent.db`）与 API token 所在目录 |
| `workspace_root` | string | `~/.agent-runtime/workspaces` | 会话工作区的默认根目录 |

### 2.2 `provider`

模型适配器。`base_url` 为空时 `serve` 进入**仅恢复模式**：不调用模型，只做启动恢复与
API/审计，适合排查问题；`run` 会拒绝启动。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `type` | string | `openai` | 目前仅支持 `openai`（OpenAI 兼容协议） |
| `base_url` | string | 空 | 例如 `https://api.openai.com/v1` 或本地 mock |
| `model` | string | 空 | 默认模型；创建会话时可被请求体覆盖 |
| `api_key.source` | string | `env` | `env` 或 `vault`（启动时经 nexus vault 读取，不落盘） |
| `api_key.env` | string | 空 | `source=env` 时读取的变量名，如 `OPENAI_API_KEY` |
| `api_key.vault_secret` | string | 空 | `source=vault` 时的密钥名 |
| `timeout` | duration | `120s` | 单次模型请求超时 |
| `max_retries` | int | `4` | 首次之外的额外重试次数；`0` 关闭重试 |
| `retry_backoff` | duration | `500ms` | 指数退避基数 |
| `retry_max_backoff` | duration | `8s` | 退避上限 |

### 2.3 `sandbox`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 是否启用进程隔离 |
| `max_timeout` | duration | `120s` | 单个工具调用的超时上限 |
| `memory_bytes` | int64 | `536870912` | 子进程内存上限（512 MiB） |
| `cpu_seconds` | int64 | `60` | 子进程 CPU 时间上限 |
| `max_processes` | int | `64` | 子进程/线程数上限 |
| `max_open_files` | uint64 | `256` | 子进程打开文件数上限 |
| `max_output_bytes` | int64 | `1048576` | stdout/stderr 保留上限 |
| `max_file_bytes` | int64 | `16777216` | 读写文件大小上限 |
| `landlock` | string | `auto` | `off` / `auto` / `require`（Linux Landlock） |
| `command_allowlist` | []string | `[]` | 非空时才注册 `run_command`；列出允许的可执行文件 |
| `env_allowlist` | []string | `[]` | 允许透传进沙箱子进程的环境变量名 |

### 2.4 `vault` 与 `credentials`

`credentials` 把名字映射到 vault 中的密钥，并限制它只能注入到指定工具的请求里。
密钥永远不会出现在模型上下文、工具结果、审计或日志中；运行时按工具调用发放短期 lease，
工具只拿到受 scope 限制的 `Grants`，调用结束立即撤销。`http_request` 已注册并支持
`credential` 参数；`api_key.source=vault` 也会在启动时通过同一 vault 读取。

```json
{
  "credentials": {
    "github": {
      "vault_secret": "nexus/github-token",
      "header": "Authorization",
      "prefix": "Bearer ",
      "ttl": "2m",
      "allow": [
        {"tool": "http_request", "hosts": ["api.github.com"], "methods": ["GET", "POST"], "paths": ["/repos/*"]}
      ],
      "allow_ambient": false,
      "allow_private_ip": false
    }
  },
  "vault": {"type": "nexus", "nexus_home": "~/.nexus", "timeout": "3s"}
}
```

| 字段 | 说明 |
|---|---|
| `credentials.<name>.vault_secret` | vault 中的密钥路径（必填） |
| `.header` / `.prefix` | 注入到出站请求的头与前缀 |
| `.ttl` | lease 有效期，必须在 `(0, 5m]` |
| `.allow` | 允许的工具 / 主机 / 方法 / 路径范围；为空表示不授权 |
| `.allow_ambient` | 是否允许 ambient 凭据 |
| `.allow_private_ip` | 是否允许访问私网地址 |

| 字段 | 默认 | 说明 |
|---|---|---|
| `vault.type` | `nexus` | 凭据来源；目前支持 `nexus` |
| `vault.nexus_home` | `~/.nexus` | nexus vault 数据目录（读取 `daemon.json` 与 `control-token`） |
| `vault.timeout` | `3s` | 访问 vault 的超时 |

### 2.5 `limits`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `max_turns_per_session` | int | `20` | 单会话最多执行多少个 turn |
| `max_concurrent_sessions` | int | `8` | 全局同时运行的会话 worker 上限，超出排队 |
| `max_concurrent_sessions_per_client` | int | `4` | 单客户端同时运行的会话 worker 上限；`0` 禁用 |
| `max_concurrent_requests_per_client` | int | `16` | 单客户端 in-flight HTTP 请求上限（含 SSE）；`0` 禁用 |
| `max_context_bytes` | int | `1048576` | 送进模型的历史上下文上限 |
| `max_tool_result_bytes` | int | `65536` | 单个工具结果回填上限 |
| `max_request_body_bytes` | int64 | `1048576` | HTTP 请求体上限（超出返回 413） |

### 2.6 `mcp_servers`

可选的外部工具适配器：启动 stdio MCP（Model Context Protocol）服务器进程，完成
`initialize` 握手后按服务器声明的能力注册工具，并监听 `list_changed` 通知刷新目录：

- `tools` 能力：分页拉取 `tools/list`，把每个工具注册为
  `mcp_<server>_<tool>`（非法字符替换为 `_`，超长或改写时追加 8 位哈希后缀）。
- `resources` 能力：分页拉取 `resources/list` 与 `resources/templates/list`，并注册
  两个保留辅助工具 `mcp_<server>_list_resources`（返回 `resources` 与
  `resourceTemplates` 的 JSON）和 `mcp_<server>_read_resource`（参数
  `{"uri":"..."}`，调用 `resources/read`）。`resources/templates/list` 返回
  JSON-RPC `-32601` 时视为没有模板；辅助工具与远端工具重名会阻止启动。
- `prompts` 能力：分页拉取 `prompts/list` 并注册两个保留辅助工具
  `mcp_<server>_list_prompts`（返回 `prompts` 数组）与
  `mcp_<server>_get_prompt`（参数 `{"name":"...","arguments":{...}}`，调用
  `prompts/get`）。返回消息按 `role: content` 渲染，文本直接回填，图片/音频输出
  类型与 base64 长度标记，嵌入 resource 按文本或二进制 blob 回填，完整结果保留在
  structured JSON 中；辅助工具与远端工具重名会阻止启动。

连接时客户端在 `initialize` 中声明 `roots` 能力（`listChanged=false`），并把配置的
`workspace_root` 转为唯一 `file://` 根（名称 `workspace`）；服务器发起的
`roots/list` 请求会收到该根列表。未配置根时不声明 `roots` 能力，此类请求返回
JSON-RPC `-32601`。

注册完成后客户端监听 `notifications/tools/list_changed`、
`notifications/resources/list_changed` 与 `notifications/prompts/list_changed`，合并
短时间内的多次通知并异步重新拉取工具、资源与提示列表，再原子替换该服务器的全部
目录条目（包括新增、更新与删除）；刷新失败时向 stderr 记录错误并保留上一版目录，
后续刷新成功时恢复。`serve` 与 `run` 启动时连接所有列出的服务器；连接、握手或初始
能力列表失败会阻止启动并清理已启动的子进程，退出时停止监听并移除该服务器注册的
工具与辅助工具。服务器进程是运维配置的可信本地进程，命令以 argv 直接执行，不经过
shell；子进程继承当前环境，`env` 中的键值会覆盖或追加。

```json
{
  "mcp_servers": {
    "fs": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp/ws"],
      "env": {"MCP_LOG": "debug"},
      "timeout": "30s"
    }
  }
}
```

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `mcp_servers.<name>` | object | 空 | 服务器名，`[A-Za-z0-9][A-Za-z0-9_-]{0,31}`；用于工具名前缀 |
| `mcp_servers.<name>.command` | string | 必填 | 要执行的服务器可执行文件；不以 shell 解析 |
| `mcp_servers.<name>.args` | []string | `[]` | 传给 `command` 的参数数组 |
| `mcp_servers.<name>.env` | map[string]string | `{}` | 附加/覆盖的子进程环境变量；建议优先用继承环境，避免把密钥写进配置文件 |
| `mcp_servers.<name>.timeout` | duration | `30s` | 单次 MCP 请求（`initialize`、`tools/*`、`resources/*`、`prompts/*` 及通知触发的目录刷新）超时，必须 `> 0` |

工具参数按服务器返回的 `inputSchema` 经统一 JSON Schema 校验后转发到
`tools/call`；文本内容回填模型，`isError=true` 归一化为 `error` 结果
（`error_code=mcp_tool_error`）。`read_resource` 的文本内容直接拼接回填，二进制
`blob` 校验 base64 后保留原文并以可读头标记，同时把完整 `contents` 放入
structured 结果；`get_prompt` 只保留消息格式化文本，完整消息内容在 structured 结果。
工具、资源与提示结果仍受全局 redaction 与 `max_tool_result_bytes` 截断/artifact 规则
约束；MCP 支持 tools、resources、prompts 能力、`roots/list` 根目录暴露与
`list_changed` 目录刷新；未实现 `resources/subscribe` 后的事件推送、roots 动态更新/
变更通知、sampling、SSE/HTTP 传输或 MCP 服务端。

## 3. 环境变量覆盖

| 环境变量 | 覆盖字段 |
|---|---|
| `AGENT_RUNTIME_LISTEN` | `listen` |
| `AGENT_RUNTIME_DATA_DIR` | `data_dir` |
| `AGENT_RUNTIME_WORKSPACE_ROOT` | `workspace_root` |
| `AGENT_RUNTIME_PROVIDER_TYPE` | `provider.type` |
| `AGENT_RUNTIME_PROVIDER_BASE_URL` | `provider.base_url` |
| `AGENT_RUNTIME_PROVIDER_MODEL` | `provider.model` |
| `AGENT_RUNTIME_PROVIDER_API_KEY_SOURCE` | `provider.api_key.source` |
| `AGENT_RUNTIME_PROVIDER_API_KEY_ENV` | `provider.api_key.env` |
| `AGENT_RUNTIME_PROVIDER_TIMEOUT` | `provider.timeout` |
| `AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF` | `provider.retry_backoff` |
| `AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF` | `provider.retry_max_backoff` |
| `AGENT_RUNTIME_PROVIDER_MAX_RETRIES` | `provider.max_retries` |
| `AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS` | `limits.max_concurrent_sessions` |
| `AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS_PER_CLIENT` | `limits.max_concurrent_sessions_per_client` |
| `AGENT_RUNTIME_MAX_CONCURRENT_REQUESTS_PER_CLIENT` | `limits.max_concurrent_requests_per_client` |
| `AGENT_RUNTIME_MAX_REQUEST_BODY` | `limits.max_request_body_bytes` |
| `AGENT_RUNTIME_SANDBOX_ENABLED` | `sandbox.enabled` |
| `AGENT_RUNTIME_SANDBOX_MAX_TIMEOUT` | `sandbox.max_timeout` |
| `AGENT_RUNTIME_SANDBOX_MEMORY_BYTES` | `sandbox.memory_bytes` |
| `AGENT_RUNTIME_SANDBOX_CPU_SECONDS` | `sandbox.cpu_seconds` |
| `AGENT_RUNTIME_SANDBOX_MAX_PROCESSES` | `sandbox.max_processes` |
| `AGENT_RUNTIME_SANDBOX_MAX_OPEN_FILES` | `sandbox.max_open_files` |
| `AGENT_RUNTIME_SANDBOX_MAX_OUTPUT_BYTES` | `sandbox.max_output_bytes` |
| `AGENT_RUNTIME_SANDBOX_MAX_FILE_BYTES` | `sandbox.max_file_bytes` |
| `AGENT_RUNTIME_SANDBOX_LANDLOCK` | `sandbox.landlock` |
| `AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST` | `sandbox.command_allowlist`（逗号分隔） |
| `AGENT_RUNTIME_SANDBOX_ENV_ALLOWLIST` | `sandbox.env_allowlist`（逗号分隔） |

每个 `AGENT_RUNTIME_<NAME>` 都支持 `PLTN_<NAME>` 与 `PLTN_AGENT_RUNTIME_<NAME>`
别名（例如 `PLTN_LISTEN`、`PLTN_DATA_DIR`、`PLTN_PROVIDER_BASE_URL`、
`PLTN_PROVIDER_MODEL`、`PLTN_MAX_CONCURRENT_SESSIONS`、
`PLTN_SANDBOX_ENABLED`）；同时设置多个前缀时按 `PLTN_<NAME>` →
`PLTN_AGENT_RUNTIME_<NAME>` → `AGENT_RUNTIME_<NAME>` 取第一个非空值。追踪配置
`PLTN_TRACE`、`PLTN_TRACE_DIR`、`PLTN_TRACE_LEVEL`、`PLTN_TRACE_CAPACITY`
优先于对应的 `AGENT_TRACE*` 变量。

示例：

```bash
export AGENT_RUNTIME_PROVIDER_BASE_URL="https://api.openai.com/v1"
export AGENT_RUNTIME_PROVIDER_API_KEY_ENV="OPENAI_API_KEY"
export OPENAI_API_KEY="sk-..."
export AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST="ls,/bin/cat"
export AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS=4
go run ./cmd/agent-runtime serve
```

> 注意：`OPENAI_API_KEY` 本身不是 agent-runtime 的配置项，它只是
> `provider.api_key.env` 指向的变量。两者不要混淆。

## 3.1 API token 文件

`<data_dir>/api-token` 必须是 `0600` 的普通文件（拒绝符号链接和更宽的权限）。格式：

```text
# 裸 token = default 客户端；用于兼容旧版本
0123456789abcdef...（至少 32 字节）

# 其他客户端：client_id:token；同一 client_id 可有多行用于轮换
nexus:abcdef0123456789...
ops:fedcba9876543210...
```

- 文件为空、token 少于 32 字节、重复 token、非法 `client_id` 或权限过宽时，
  服务**失败关闭**（所有请求 401），并在 `doctor` / 日志中报告原因。
- 修改文件后无需重启；每个请求按 mtime/size 热加载。
- `client_id` 允许 `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`。

## 4. CLI

```text
agent-runtime <serve|run|replay|doctor|token|service|gc|version> [flags]
```

### 退出码

| 退出码 | 场景 |
|---|---|
| `0` | 命令成功；`version`/`help`/无参数、子命令显式 `-h`/`--help`、`doctor` 全项通过、`token` 操作完成 |
| `1` | 任何被报告的错误：flag/参数错误（含 flag 缺值、`--` 后无任务、未知 action）、配置加载或校验失败、鉴权/存储/网络失败、`doctor` 有 `[fail]` 项 |

错误文本只打印一次到 stderr，前缀固定为 `agent-runtime: `；`doctor` 还会在
stdout 输出逐项检查结果。脚本用 `$?` 判断时只需区分 0 / 非 0，具体原因匹配 stderr
的固定前缀与错误码。CLI 退出码与 stderr 形状由 golden 快照
[`cmd/agent-runtime/testdata/cli-exit-contract.golden.json`](../cmd/agent-runtime/testdata/cli-exit-contract.golden.json)
固定；边界用例（子命令 `-h` 退出 0、flag 缺值、`--` 终止符、`--format` 大小写、
`token rotate --keep<=0` 等）由
[`cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json`](../cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json)
固定。有意修改后运行：

```bash
make contract-cli-update
make contract-cli-boundaries-update
```

### `serve`

启动 HTTP API + engine。首次启动会在 `data_dir` 生成 `api-token`（`0600`）。

```bash
agent-runtime serve --config config.json
# 或全部用环境变量
AGENT_RUNTIME_PROVIDER_BASE_URL=... agent-runtime serve
```

### `run`

一次性任务：创建会话、执行 turn、等待结束、打印最终回复。适合脚本和本地试跑。

```bash
agent-runtime run --workspace ./scratch "在 hello.txt 里写入一句话"
```

### `replay`

读取已落盘的会话转录。不给 `--session` 时列出所有会话。

```bash
agent-runtime replay                       # 列出会话
agent-runtime replay -session ses_...      # 文本转录
agent-runtime replay -session ses_... -format json -out transcript.json
```

### `doctor`

逐项检查配置、数据目录、SQLite schema、API token、工作区、provider 与沙箱设置。

```bash
agent-runtime doctor --config config.json
```

### `token`

管理多客户端 token，不会在 `list` 中打印明文 token：

```bash
agent-runtime token list                       # client_id + 指纹
agent-runtime token add -client nexus          # 生成并打印新 token（仅一次）
agent-runtime token rotate -client default -keep 2
agent-runtime token remove -client ops
```

`rotate` 默认保留新旧两个 token，便于客户端无中断切换；切换完成后再
`rotate -keep 1` 或手动删除旧 token。`remove` 不允许删除最后一个 token。

### `gc`

离线清理本地数据。先停止 `serve` 再执行，避免运行中的审计 logger 缓存旧链头。
默认只删除已过期的幂等键；指定 `--session-retention` 后，还会删除超过保留期且没有
queued/running turn 的 `idle` / `completed` / `failed` / `cancelled` 会话。删除会话会
级联清理其 turns、messages、tool_calls、sandbox_runs、provider_calls；**审计事件与
凭据 lease 元数据永久保留**，会话删除写 `session.delete` 审计，每次实际运行写
`gc.run` 汇总审计（`--dry-run` 不写任何内容）。

```bash
agent-runtime gc --config config.json --session-retention 720h --dry-run --json
agent-runtime gc --config config.json --session-retention 720h
agent-runtime gc --data-dir /tmp/agent-runtime-data --idempotency=false
```

| flag | 默认值 | 说明 |
|---|---|---|
| `--config` | 空 | 配置文件路径 |
| `--data-dir` | 配置的 `data_dir` | 覆盖数据目录 |
| `--session-retention` | `0` | 会话保留期；`0` 表示不删除任何会话，负值报错 |
| `--idempotency` | `true` | 删除 `expires_at <= now` 的幂等键（含过期 pending 预留） |
| `--dry-run` | `false` | 只统计将删除的数量与 session id，不删除、不写审计 |
| `--json` | `false` | 输出 JSON 报告（dry-run 下计数表示“将删除”） |

会话删除资格：状态为 `idle`/`completed`/`failed`/`cancelled`、`updated_at` 早于
`now - session-retention`，且没有任何 `queued`/`running` turn。`running`/`paused` 会话
以及仍有排队/运行 turn 的会话始终受保护。审计采用**永久保留、不自动裁剪**策略，以
保持哈希链可验证；详细语义与测试见 [`recovery.md`](./recovery.md) §4。

### `service`

Windows 服务管理（其它平台返回不支持）：

```bash
agent-runtime service install --config C:\agent-runtime\config.json
agent-runtime service start
agent-runtime service status
agent-runtime service stop
agent-runtime service uninstall
```

### `version`

打印构建元数据（版本、commit、构建时间）。发布构建由 `make build` 注入，本地
`go build` 显示 `0.8.0-dev`。

```bash
agent-runtime version
# 0.8.0 (abc1234) built 2026-12-12T01:23:45Z
```

## 5. 五分钟上手

```bash
# 1. 构建（发布构建用 make build，会注入 VERSION/commit/build_date）
go build -o agent-runtime ./cmd/agent-runtime
agent-runtime version

# 2. 检查环境（会自动建库、生成 token）
agent-runtime doctor

# 3. 一键验收：serve -> API -> SSE（含断线重连）-> audit，生成报告
bash examples/acceptance/run.sh

# 4. 不用 API key，跑一遍 session -> 工具调用 -> 取消 -> 崩溃恢复
bash examples/lifecycle/run.sh

# 5. 接入真实模型
export OPENAI_API_KEY=sk-...
cp config.example.json config.json     # 按需修改 base_url / model
agent-runtime serve --config config.json
```

`scripts/quickstart.sh` 会在临时 data_dir 中重跑构建、`version` 与 `doctor`，验证
README 安装路径。`examples/acceptance/run.sh` 用真实二进制、HTTP/SSE 与 SQLite 演示
`serve → API → SSE → audit`，并把验收报告写到 `out/acceptance/`；详见
[`examples/acceptance/README.md`](../examples/acceptance/README.md)。
`examples/lifecycle/run.sh` 用真实 HTTP API + SQLite + engine 演示了完整的
会话生命周期，跑完会打印审计轨迹；详见 [`examples/lifecycle/README.md`](../examples/lifecycle/README.md)。

## 6. P59 补充：MCP sampling

`mcp_servers` 连接在配置了运行时模型 provider 时（`serve` 与 `run` 启动的
stdio MCP 客户端）会额外声明客户端 `sampling` 能力，并响应服务器发起的
`sampling/createMessage` 请求：

- 请求参数经校验后转换为 `provider.ChatRequest`：`systemPrompt` 作为 system
  消息、`messages` 的 `user`/`assistant` 文本映射为对话消息，`temperature`、
  `maxTokens`、`stopSequences` 分别映射为采样温度、最大输出 token 与 `stop`。
- 仅支持文本内容（`{"type":"text","text":"..."}`）；图片/音频等非文本内容返回
  JSON-RPC `-32602`，handler 或 provider 失败返回 `-32000`。
- 响应为 `role:"assistant"`、`content:{type:"text",text:...}`、`model` 与
  `stopReason`（`finish_reason=length` 映射为 `maxTokens`，其余为 `endTurn`）。
- 未配置 provider（如仅恢复模式的 `serve`）时不声明 `sampling`，服务器请求仍按
  未知方法返回 `-32601`。请求校验上限为 256 条消息、64 个 stop sequence，
  且 `maxTokens` 必须大于 0。
- `sampling/createMessage` 在独立 goroutine 中处理，不阻塞客户端读循环；超时
  与客户端 `Close` 会取消 handler 的 context。该能力仍不含 roots 动态更新、
  `resources/subscribe`、SSE/HTTP 传输或 MCP 服务端。
