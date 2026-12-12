# 配置与 CLI

`agent-runtime` 的 `serve` / `run` / `replay` / `doctor` 读取同一份 JSON 配置。配置来源的
优先级是：

```text
内置默认值  <  配置文件  <  AGENT_RUNTIME_* 环境变量
```

- 用 `--config path/to/config.json` 指定文件；不指定时使用内置默认值。
- 文件使用严格 JSON：未知字段会直接报错，大小写敏感。
- 配置在启动时一次性校验；非法值会阻止启动。
- `--allow-remote` 是 `serve` 的命令行开关，不属于配置文件。
- 完整可复制样例见仓库根目录的 [`config.example.json`](../config.example.json)。

最小可用配置：

```json
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "provider": {
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-4o-mini",
    "api_key": { "source": "env", "env": "OPENAI_API_KEY" }
  }
}
```

> `provider.base_url` 为空时，服务仍会启动并执行恢复，但不会执行 turn；提交的 turn 会
> 留在队列里。这是“未配置模型时不误调用”的安全默认。

## 1. 完整示例

```json
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "workspace_root": "~/.agent-runtime/workspaces",
  "provider": {
    "type": "openai",
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-4o-mini",
    "api_key": {
      "source": "env",
      "env": "OPENAI_API_KEY",
      "vault_secret": ""
    },
    "timeout": "120s",
    "max_retries": 4,
    "retry_backoff": "500ms",
    "retry_max_backoff": "8s"
  },
  "sandbox": {
    "enabled": true,
    "max_timeout": "120s",
    "memory_bytes": 536870912,
    "cpu_seconds": 60,
    "max_processes": 64,
    "max_open_files": 256,
    "max_output_bytes": 1048576,
    "max_file_bytes": 16777216,
    "landlock": "auto",
    "command_allowlist": ["ls", "/bin/cat"],
    "env_allowlist": ["PATH", "LANG"]
  },
  "vault": {
    "type": "nexus",
    "nexus_home": "~/.nexus",
    "timeout": "3s"
  },
  "credentials": {
    "github": {
      "vault_secret": "nexus://github-token",
      "header": "Authorization",
      "prefix": "Bearer ",
      "ttl": "60s",
      "allow_ambient": false,
      "allow_private_ip": false,
      "allow": [
        {
          "tool": "http_request",
          "hosts": ["api.github.com"],
          "methods": ["GET"],
          "paths": ["/repos/*"]
        }
      ]
    }
  },
  "limits": {
    "max_turns_per_session": 20,
    "max_concurrent_sessions": 8,
    "max_context_bytes": 1048576,
    "max_tool_result_bytes": 65536,
    "max_request_body_bytes": 1048576
  }
}
```

> `credentials.*` 与 `vault.*` 会被解析和校验，但当前 `serve` 还没有把凭据代理接入工具；
> `provider.api_key.source=vault` 会在启动时返回 “not wired yet”。保留这些字段是为了
> 配置格式稳定与后续实现。

## 2. 顶层字段

| JSON key | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `listen` | string | `127.0.0.1:7419` | HTTP 监听地址。必须是 `host:port`。非 loopback 需要 `--allow-remote`。 |
| `data_dir` | string | `~/.agent-runtime` | 数据目录；存放 `agent.db` 与 `api-token`。支持 `~`。 |
| `workspace_root` | string | `~/.agent-runtime/workspaces` | 默认工作区根目录。当前只用于 `doctor` 展示，`serve` 不为会话自动创建/分配工作区。 |

## 3. `provider`

| JSON key | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `type` | string | `openai` | 目前只支持 `openai`（OpenAI 兼容 Chat Completions）。 |
| `base_url` | string | 空 | 模型服务地址；必须带 `http`/`https` scheme。为空则不构造 provider，turn loop 不执行。 |
| `model` | string | 空 | `run` 的默认模型（可被 `--model` 覆盖）；`serve` 使用创建会话时的 `model`。 |
| `api_key.source` | string | 空（等同 `env`） | `env` 或 `vault`。`vault` 尚未接线。 |
| `api_key.env` | string | 空 | `source=env` 时读取的环境变量名；该变量为空会导致启动失败。 |
| `api_key.vault_secret` | string | 空 | `source=vault` 时必填；当前未实现。 |
| `timeout` | duration | `120s` | 单次 provider HTTP 请求上限，包含流式 body。必须 `> 0`。 |
| `max_retries` | int | `4` | 首次尝试之外的重试次数；`0` 禁用。只对首个 delta 之前的 429/5xx/连接错误/超时重试。 |
| `retry_backoff` | duration | `500ms` | 指数退避基数，必须 `> 0`。 |
| `retry_max_backoff` | duration | `8s` | 单次退避上限，必须 `>= retry_backoff`。 |

`api_key` 对象可以省略；省略且 `base_url` 非空时不会附带凭据（适合本地 mock/网关）。

## 4. `sandbox`

| JSON key | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 为 `false` 时不构造沙箱 runner，`run_command` 不会注册。 |
| `max_timeout` | duration | `120s` | 命令默认/最大超时；必须 `> 0`。`run_command` 的 `timeout_ms` 也受此上限约束。 |
| `memory_bytes` | int64 | `536870912`（512 MiB） | 单个命令地址空间限制；`0` 表示不限制。 |
| `cpu_seconds` | int64 | `60` | CPU 时间限制；`0` 表示不限制。 |
| `max_processes` | int | `64` | 进程数限制；`0` 表示不限制。 |
| `max_open_files` | uint64 | `256` | 打开文件数限制；必须 `> 0`。 |
| `max_output_bytes` | int64 | `1048576`（1 MiB） | stdout/stderr 各自的有界缓冲上限；必须 `> 0`。 |
| `max_file_bytes` | int64 | `16777216`（16 MiB） | `write_file` 单文件上限；必须 `> 0`。 |
| `landlock` | string | `auto` | `off` / `auto` / `require`。`require` 在宿主不支持 Landlock 时启动失败。 |
| `command_allowlist` | string[] | `[]` | 允许 `run_command` 执行的命令；支持命令名或绝对路径，精确匹配。为空则 `run_command` 不注册。 |
| `env_allowlist` | string[] | `[]` | 额外允许透传的环境变量名；默认只保留固定的 `PATH/HOME/TMPDIR/LANG`。 |

`run_command` 的注册条件是：`sandbox.enabled=true` **且** `command_allowlist` 非空。
具体执行边界见 [`docs/sandbox.md`](sandbox.md)。

## 5. `vault` 与 `credentials`

当前 `serve` 不消费凭据配置。以下字段仍会被解析和校验，以便配置格式稳定。

`vault`：

| JSON key | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `type` | string | `nexus` | 凭据来源类型；当前未实现。 |
| `nexus_home` | string | `~/.nexus` | nexus 配置目录；支持 `~`。 |
| `timeout` | duration | `3s` | 访问 vault 的超时。 |

`credentials.<id>`：每个 key 是凭据 ID。

| JSON key | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `vault_secret` | string | 必填 | vault 中的 secret 标识。 |
| `header` | string | 空 | 注入请求时的 header 名。 |
| `prefix` | string | 空 | header 值前缀，例如 `Bearer `。 |
| `ttl` | duration | `60s` | lease 有效期，必须在 `(0, 5m]`。 |
| `allow_ambient` | bool | `false` | 是否允许使用进程环境中的同名凭据。 |
| `allow_private_ip` | bool | `false` | 是否允许访问私网地址。 |
| `allow[]` | object[] | `[]` | 授权范围列表。 |

`allow[]` 的元素：

| JSON key | 类型 | 说明 |
|---|---|---|
| `tool` | string | 允许使用该凭据的工具名。 |
| `hosts` | string[] | 允许的 host 列表。 |
| `methods` | string[] | 允许的 HTTP 方法。 |
| `paths` | string[] | 允许的路径模式。 |

## 6. `limits`

| JSON key | 类型 | 默认值 | 运行期行为 |
|---|---|---|---|
| `max_turns_per_session` | int | `20` | **仅校验 > 0；当前未强制执行。** |
| `max_concurrent_sessions` | int | `8` | 同时运行的会话 worker 上限；必须 `> 0`。超出的会话保持 queued。 |
| `max_context_bytes` | int | `1048576` | 构造 provider 上下文时的字节上限；必须 `> 0`。 |
| `max_tool_result_bytes` | int | `65536` | 单个工具结果回填上限；超出写 artifact。必须 `> 0`。 |
| `max_request_body_bytes` | int64 | `1048576` | HTTP 请求体上限；必须 `> 0`。 |

> 每会话 queued turn 上限固定为 8（`internal/store.DefaultQueueLimit`），当前没有配置项。
> 超限返回 `409 queue_full`。

## 7. 环境变量

环境变量在配置文件之后应用，空字符串视为“未设置”（字符串列表除外）。

| 环境变量 | 对应字段 |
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
| `AGENT_RUNTIME_PROVIDER_MAX_RETRIES` | `provider.max_retries` |
| `AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF` | `provider.retry_backoff` |
| `AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF` | `provider.retry_max_backoff` |
| `AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS` | `limits.max_concurrent_sessions` |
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

## 8. 数据目录与 token

| 路径 | 权限 | 说明 |
|---|---|---|
| `<data_dir>/agent.db` | 默认 umask | SQLite 数据库（迁移自动执行）。 |
| `<data_dir>/api-token` | `0600` | 首次 `serve` 自动生成；所有 `/v1/*` 请求都要带它。 |
| `<data_dir>/` | `0700` | 启动时会尝试收紧目录权限。 |

若 token 文件已存在但权限比 `0600` 更宽，启动会失败。修复：

```bash
chmod 600 ~/.agent-runtime/api-token
```

## 9. 校验规则摘要

- `listen` 必须能拆成 host:port；非 loopback 需 `--allow-remote`。
- `data_dir`、`workspace_root` 不能为空。
- `provider.base_url` 必须带 `http`/`https` scheme 和 host。
- `provider.api_key.source` 只能是 `env`/`vault`；`env` 必须给 `env`，`vault` 必须给
  `vault_secret`。
- `provider.timeout > 0`，`max_retries >= 0`，`retry_backoff > 0`，
  `retry_max_backoff >= retry_backoff`。
- `sandbox.landlock` 只能是 `off`/`auto`/`require`；
  `max_timeout`、`max_open_files`、`max_output_bytes`、`max_file_bytes` 必须 `> 0`。
- `credentials.<id>.vault_secret` 必填，`ttl` 在 `(0, 5m]`。
- `limits.max_request_body_bytes`、`max_turns_per_session`、`max_concurrent_sessions`、
  `max_context_bytes`、`max_tool_result_bytes` 必须 `> 0`。

## 10. CLI 子命令

```text
agent-runtime <serve|run|replay|doctor|version> [flags]
```

### `serve`

启动 HTTP API + engine。首次启动会在 `data_dir` 生成 `api-token`（`0600`）。

```bash
agent-runtime serve --config config.json
# 需要监听非 loopback 时：
agent-runtime serve --config config.json --allow-remote
```

> `provider.base_url` 为空时 `serve` 进入**仅恢复模式**：执行启动恢复并继续提供 API，
> 但不构造 provider、不启动 dispatcher，提交的 turn 会留在队列中。

### `run`

一次性任务：创建会话 → 执行 turn → 等待结束 → 打印最终回复。适合脚本与本地试跑。
需要一个可用的 provider（`provider.base_url` 与非空密钥），否则直接报错。

```bash
agent-runtime run --config config.json --workspace ./scratch \
  --model gpt-4o-mini "在 hello.txt 里写入一句话"
```

| flag | 默认 | 说明 |
|---|---|---|
| `--config` | 空 | 配置文件路径。 |
| `--workspace` | `.` | 工作区目录（不存在会创建）。 |
| `--model` | `provider.model`，否则 `demo-model` | 会话使用的模型。 |
| `--provider` | `provider.type`，否则 `openai` | 会话记录的 provider 名。 |
| `--title` | 空 | 会话标题。 |
| `--timeout` | `10m` | 整体超时。 |

### `replay`

读取已落盘的会话转录。不给 `--session` 时列出 `data_dir` 中的所有会话。

```bash
agent-runtime replay                                   # 列出会话
agent-runtime replay -session ses_...                  # 文本转录到 stdout
agent-runtime replay -session ses_... -format json -out transcript.json
```

| flag | 默认 | 说明 |
|---|---|---|
| `--config` | 空 | 配置文件路径（决定 `data_dir`）。 |
| `--session` | 空 | 要回放的会话 ID；为空时列出会话。 |
| `--format` | `text` | `text` 或 `json`。 |
| `--out` | 空 | 写入文件；为空时打印到 stdout。 |

### `doctor`

逐项检查配置、数据目录、SQLite schema、API token、工作区、provider 与沙箱/vault 能力。

```bash
agent-runtime doctor --config config.json
```

### `version`

打印构建元数据（版本、commit、构建时间）。发布构建由 `make build` 注入，本地


```bash
agent-runtime version     # 打印编译版本，源码默认 dev
```

## 11. 自检

```bash
agent-runtime doctor --config ./config.json
```

`doctor` 会检查：配置能否加载、数据目录是否可写、provider 类型/base_url/model、沙箱能力
（进程组 / rlimit / Landlock）、allowlist 是否为空，并在 `landlock=require` 但宿主不支持时
返回非零退出码。
