# agent-runtime 总体设计（W-01 定稿草案）

> 状态：2026-12-11 W-01 设计评审产出，作为 W-02 骨架及 W-10～W-15 的实现依据。
> 对应 issue：<https://github.com/medivhc/agent-runtime/issues/1>
> 最后同步：2026-12-13（P22 文档同步，对齐 v0.8.0 实现）。
>
> 本文是**实现设计**，不是对外契约。对外行为以 issue、本文件的接口/HTTP 章节和后续 e2e 为准。
> 实现若偏离本文，必须在同一个 PR 里说明理由并更新本文。

---

## 0. 结论摘要

1. **单进程、单二进制、SQLite 持久化。** 一个 `agent-runtime` 进程同时承担 HTTP API、agent 循环、
   工具执行和审计；不引入 broker、消息队列、容器运行时等外部服务。
2. **七个核心模块**：`session`、`provider`、`tools`、`sandbox`、`cred`、`api`、`audit`，
   外加 `engine`（编排循环）、`store`（SQLite）、`config` 等基础设施。依赖方向单向，
   `engine` 是唯一同时依赖 provider/tools/cred/audit 的编排层。
3. **Provider 先做 OpenAI 兼容 Chat Completions**，完整支持流式文本、多个 tool call、
   `tool_call_id` 回填、重试与计费统计；Responses API 以后以 adapter 形式增加。
4. **沙箱是进程级隔离，不是强安全边界。** MVP 采用：命令/路径白名单、独立进程组、
   rlimit、超时、输出上限、环境变量白名单；Linux 上可选叠加 Landlock。明确不承诺
   "运行任意恶意二进制仍安全"。
5. **凭据永远不进模型上下文、不落盘、不进日志。** runtime 通过 nexus vault 的本地
   Connect API 取密文对应的明文，只在内存中短暂持有；工具拿到的是 lease/egress 能力，
   默认由 runtime 代注入 HTTP 头，而不是拿到密钥。
6. **审计是追加式哈希链。** 每次工具调用、凭据 lease、会话状态变化都记录事件；
   只记录凭据名/lease ID，不记录值。
7. **D1/D2/D3 复核：均维持**，但补充了明确约束：SQLite 单写连接 + WAL、
   Chat Completions 优先、进程沙箱威胁模型与跨平台降级策略。详见第 11 节。

---

## 1. 目标、非目标与威胁模型

### 1.1 目标

- 在任意一台设备上 scp 一个二进制即可运行个人 agent。
- 会话可持久化、可续跑、可回放；工具调用有完整审计。
- 模型只能通过声明式工具触达外部世界；凭据由 runtime 代理。
- 工具执行有工作区约束、超时、资源上限和可读的失败信息。
- 暴露简单 HTTP API，供 nexus 或人派发任务。

### 1.2 非目标（MVP）

- 多租户、分布式调度、跨设备会话迁移。
- 在单进程内运行不可信插件；工具必须是编译进二进制的可信代码。
- 容器/VM 级隔离；不依赖 Docker、Kubernetes、gVisor、Firecracker。
- 完整的 MCP 客户端/服务端；P54 已提供最小 stdio tools 客户端适配器（`initialize` +
  `tools/list` + `tools/call`，配置项 `mcp_servers`，工具以 `mcp_<server>_<tool>` 注册），
  P55 增加 resources 能力（`resources/list`、`resources/templates/list`、
  `resources/read` 及 `mcp_<server>_list_resources` / `mcp_<server>_read_resource`
  辅助工具），P56 增加 prompts 能力（`prompts/list`、`prompts/get` 及
  `mcp_<server>_list_prompts` / `mcp_<server>_get_prompt` 辅助工具），P57 增加
  `list_changed` 通知合并与目录原子刷新（刷新失败保留上一版目录），P58 增加客户端
  roots 能力（`initialize` 声明静态 `roots`，以 `workspace_root` 响应 `roots/list`），
  不含 sampling、roots 动态更新、`resources/subscribe`、SSE/HTTP 传输或 MCP 服务端。
- 通用工作流 DSL；agent 循环就是"模型 → 工具 → 模型"。

### 1.3 威胁模型

**要防的：**

- 模型幻觉/提示注入导致越界读写、删除工作区外文件、执行未授权命令。
- 模型或工具把密钥写进会话、工具结果、日志、错误信息。
- 工具进程失控：死循环、内存暴涨、fork 炸弹、输出刷屏、超时后残留子进程。
- 本地其他进程/网页调用 loopback HTTP API 控制 runtime。
- 崩溃/重启后重复执行有副作用的工具调用。

**MVP 不承诺防的：**

- 已经能在本机以同一 UID 执行任意代码的攻击者。
- 恶意二进制利用内核漏洞、ptrace 同 UID 进程、读取同 UID 的其他文件。
- 被白名单允许的命令自身的逃逸能力（例如 `git` hooks、`python -c`）。
- 网络层强制隔离：进程沙箱不提供 network namespace；shell 工具默认关闭。

**部署建议：** 用专用低权限系统用户运行 `agent-runtime`；数据目录 0700；工作区独立；
不要把个人主目录直接作为 workspace root。需要对抗不可信代码时，应改用 gVisor/Firecracker
或至少 bubblewrap（见第 6.6 节），这属于对 D3 的重新评估。

---

## 2. 总体架构

### 2.1 运行形态

```
┌──────────────────────────────────────────────────────────────────┐
│                        agent-runtime (single binary)             │
│                                                                  │
│  nexus / human                                                   │
│      │  HTTP JSON + SSE (loopback, bearer token)                 │
│      ▼                                                           │
│  ┌─────────┐      ┌──────────────────────────────────────────┐   │
│  │  api    │─────▶│                engine                    │   │
│  └─────────┘      │  per-session actor / turn state machine  │   │
│                   └───┬──────────┬──────────┬──────────┬─────┘   │
│                       │          │          │          │         │
│                 ┌─────▼───┐ ┌────▼────┐ ┌───▼────┐ ┌───▼─────┐   │
│                 │ session │ │provider │ │ tools  │ │  audit  │   │
│                 └────┬────┘ └────┬────┘ └───┬────┘ └───┬─────┘   │
│                      │           │          │          │         │
│                 ┌────▼───────────▼──────────▼──────────▼─────┐   │
│                 │              store (SQLite/WAL)           │   │
│                 └────────────────────────────────────────────┘   │
│                                    │                             │
│                              ┌─────▼─────┐   ┌───────────────┐   │
│                              │  sandbox  │   │     cred      │   │
│                              │ process   │   │ lease/egress  │   │
│                              └───────────┘   └───────┬───────┘   │
└──────────────────────────────────────────────────────┼───────────┘
                                                       │ Connect/h2c
                                                       ▼
                                             nexus daemon (VaultService)
```

### 2.2 进程与并发模型

- 一个 `agent-runtime serve` 进程；内部 goroutine：
  - HTTP server（net/http，Go 1.22 的 method-aware `ServeMux`）。
  - 每个活跃 session 一个 actor goroutine，串行处理该 session 的 turn。
  - 工具调用默认在 turn 内**顺序执行**（按模型返回的 index 顺序），保证确定性；
    W-12 可在不改变接口的前提下增加有界并发。
  - 审计写、SQLite 写通过单连接/单 writer 串行化。
- 同一 session 同时最多一个 running turn；后续消息进入 queued turn（默认队列上限 8）。
- 进程崩溃后不自动重放有副作用的工具调用；running 状态统一标记为 `interrupted`。

### 2.3 包布局

```
agent-runtime/
  cmd/agent-runtime/
    main.go                        # 子命令分发: serve / run / replay / doctor / token /
                                   #   service / version / help / __sandbox-exec
    cli.go                         # run / replay / doctor / token / service 实现
  internal/
    config/                        # 配置加载、默认值、校验
    domain/                        # 纯领域类型，无外部依赖
    id/                            # ID 生成（可注入，测试确定性）
    clock/                         # Clock 接口
    errs/                          # 统一错误分类/包装
    buildinfo/                     # version / commit / build_date 注入
    store/                         # SQLite open/migrate/tx + repository
      migrations/0001_init.sql
      migrations/0002_client_quota.sql
      migrations/0003_idempotency_state.sql
    session/                       # 会话/轮次生命周期、消息持久化、续跑
    provider/                      # LLMProvider 接口 + OpenAI 兼容实现
      openai/                      # Chat Completions 客户端、SSE、重试
    tools/                         # 工具注册、JSON Schema 校验、内置工具
    mcp/                           # stdio MCP 客户端、能力适配器、roots 与目录刷新（P54-P58）
    sandbox/                       # Runner 接口 + 进程级实现 + 策略 + 平台降级
    cred/                          # Broker、lease、egress、redaction（骨架）
      nexusvault/                  # nexus VaultService 的 Connect 客户端
    audit/                         # 追加式审计、哈希链、查询
    auth/                          # 多 token / 客户端身份 / 热轮换
    tracing/                       # tracekit 适配与 NDJSON 事件
    engine/                        # agent 循环、turn 状态机、恢复
    api/                           # HTTP handlers、SSE、鉴权、幂等
    docs/                          # 文档一致性测试
  docs/DESIGN.md
```

**依赖方向（只允许向下）：**

```
cmd → config, store, engine, api
api → engine, session, audit
engine → session, provider, tools, sandbox, cred, audit, domain
tools → sandbox, cred, domain
sandbox → domain
cred → domain
provider → domain
session → store, domain
audit → store, domain
store → domain
domain → (stdlib only)
```

禁止：`provider → session`、`tools → engine`、`store → 业务模块`、`sandbox → cred`。
工具需要凭据时通过 `tools.Call.Credentials`（由 engine 注入）使用，不直接依赖 `cred` 的
nexus 实现。

### 2.4 一次 turn 的时序

```
api.Submit
  └─ session.EnqueueTurn(input)                     [turn=queued, audit]
       └─ engine worker claim                       [turn=running, session=running]
            ├─ append user message
            ├─ build context (system + history + tool schemas)
            ├─ provider.ChatStream                      [provider_calls 记录]
            ├─ text delta → SSE + message 增量
            ├─ if tool_calls:
            │    ├─ 逐个校验 schema/策略
            │    ├─ cred.Acquire（规划；当前不执行）
            │    ├─ sandbox.Run / tool.Call
            │    ├─ append role=tool message（tool_call_id）
            │    └─ audit tool.start / tool.finish
            └─ loop until no tool_calls / finish_reason != tool_calls
       └─ turn finished                              [session=idle, audit]
```

---

## 3. 配置与运行

### 3.1 子命令

```text
agent-runtime serve   --config ~/.config/agent-runtime/config.json [--allow-remote]
agent-runtime run     --workspace ./ws "做一个 X"      # 一次性会话，便于调试
agent-runtime replay  --session ses_... --out transcript.json
agent-runtime doctor                                  # 检查 DB、vault、sandbox 能力
agent-runtime token   list|add|rotate|remove           # 多客户端 token 管理
agent-runtime service install|uninstall|start|stop|status  # Windows 服务
agent-runtime version
agent-runtime help
```

`__sandbox-exec` 是沙箱 helper 的隐藏子命令，由 runtime 自行拉起，不属于用户接口。

### 3.2 目录

| 路径 | 用途 | 权限 |
|---|---|---|
| `$AGENT_RUNTIME_HOME`（默认 `~/.agent-runtime`） | 数据根目录 | 0700 |
| `<home>/agent.db` | SQLite | 0600 |
| `<home>/api-token` | loopback API bearer token，首次启动生成 | 0600 |
| `<home>/workspaces/<session-id>/` | 默认 workspace | 0700 |
| `~/.nexus/daemon.json` | nexus control_addr（只读） | 由 nexus 管理 |
| `~/.nexus/control-token` | nexus loopback token（只读） | 0600 |

### 3.3 配置（MVP 用 JSON，stdlib 解析）

```json
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "workspace_root": "~/.agent-runtime/workspaces",
  "provider": {
    "type": "openai",
    "base_url": "https://api.openai.com/v1",
    "model": "gpt-5.6-terra",
    "api_key": { "source": "vault", "vault_secret": "openai-api-key" },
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
    "max_output_bytes": 1048576,
    "max_file_bytes": 16777216,
    "landlock": "auto",
    "command_allowlist": []
  },
  "credentials": {
    "github": {
      "vault_secret": "github-token",
      "header": "Authorization",
      "prefix": "Bearer ",
      "ttl": "60s",
      "allow": [
        { "tool": "http_request", "hosts": ["api.github.com"], "methods": ["GET", "POST"] }
      ]
    }
  },
  "vault": {
    "type": "nexus",
    "nexus_home": "~/.nexus",
    "timeout": "3s"
  },
  "limits": {
    "max_turns_per_session": 20,
    "max_concurrent_sessions": 8,
    "max_concurrent_sessions_per_client": 4,
    "max_concurrent_requests_per_client": 16,
    "max_context_bytes": 1048576,
    "max_tool_result_bytes": 65536,
    "max_request_body_bytes": 1048576
  }
}
```

> **实现状态**：`credentials` / `vault` 已接通：`internal/cred` 的 Broker 负责 lease
> 生命周期、scope 校验、审计与 `Grants` 注入，`nexusvault` 提供 nexus Connect 客户端，
> engine 在工具调用前自动 `Acquire` / `Grants` 并在调用结束后 `Close` / `Revoke`。
> `http_request` 已注册（默认拒绝 loopback/私网目标），Provider 的
> `api_key.source=vault` 也在启动时通过同一 vault 读取（见 §4.4、§4.6、§7）。

优先级：命令行 flag > 环境变量（`AGENT_RUNTIME_*`）> 配置文件 > 默认值。
`api_key` 支持 `env` / `vault` 两种来源；**不支持把明文 key 写进配置文件**（若出现则拒绝启动）。

Provider 超时与重试策略同样可配置，且会做范围校验：

| JSON 字段 | 环境变量 | 默认 | 语义 |
|---|---|---|---|
| `provider.timeout` | `AGENT_RUNTIME_PROVIDER_TIMEOUT` | `120s` | 单次 HTTP 请求（含流式 body）上限，必须 `> 0` |
| `provider.max_retries` | `AGENT_RUNTIME_PROVIDER_MAX_RETRIES` | `4` | 首次尝试之外的重试次数；`0` 表示禁用 |
| `provider.retry_backoff` | `AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF` | `500ms` | 指数退避基数，必须 `> 0` |
| `provider.retry_max_backoff` | `AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF` | `8s` | 单次退避上限，必须 `>= retry_backoff` |

`Retry-After` 响应头优先于本地退避；一旦流式响应已经产出 delta，则不再重试整个请求。

---

## 4. 模块与 Go 接口草案

以下签名用于 W-02 建骨架，具体字段可在不破坏语义的前提下增补。

### 4.1 `internal/domain`：纯领域类型

```go
package domain

type Role string

const (
    RoleSystem    Role = "system"
    RoleUser      Role = "user"
    RoleAssistant Role = "assistant"
    RoleTool      Role = "tool"
)

type Message struct {
    ID         string
    SessionID  string
    TurnID     string
    Seq        int64
    Role       Role
    Content    string
    Name       string          // role=tool 时的工具名
    ToolCallID string          // role=tool 时回填
    ToolCalls  []ToolCall      // role=assistant 时可能有多个
    CreatedAt  time.Time
}

type ToolCall struct {
    ID        string          // provider 的 call id
    Name      string
    Arguments json.RawMessage // 原始 JSON，未校验前不可信
}

type ToolSpec struct {
    Name        string
    Description string
    Parameters  json.RawMessage // JSON Schema (draft 2020-12 子集)
    Strict      bool
}

type FinishReason string

const (
    FinishStop          FinishReason = "stop"
    FinishToolCalls     FinishReason = "tool_calls"
    FinishLength        FinishReason = "length"
    FinishContentFilter FinishReason = "content_filter"
    FinishError         FinishReason = "error"
)

type Usage struct {
    PromptTokens     int
    CompletionTokens int
    CachedTokens     int
    ReasoningTokens  int
    TotalTokens      int
    CostUSD          float64
}
```

### 4.2 `internal/session`：会话与轮次

```go
package session

type Status string

const (
    StatusIdle      Status = "idle"
    StatusRunning   Status = "running"
    StatusPaused    Status = "paused"
    StatusCompleted Status = "completed"
    StatusFailed    Status = "failed"
    StatusCancelled Status = "cancelled"
)

type TurnStatus string

const (
    TurnQueued      TurnStatus = "queued"
    TurnRunning     TurnStatus = "running"
    TurnCompleted   TurnStatus = "completed"
    TurnFailed      TurnStatus = "failed"
    TurnCancelled   TurnStatus = "cancelled"
    TurnInterrupted TurnStatus = "interrupted"
)

type Session struct {
    ID             string
    Title          string
    Status         Status
    Provider       string
    Model          string
    SystemPrompt   string
    Workspace      string
    ParentSession  string
    Metadata       map[string]any
    CreatedAt      time.Time
    UpdatedAt      time.Time
    CompletedAt    *time.Time
}

type Turn struct {
    ID         string
    SessionID  string
    Seq        int64
    Status     TurnStatus
    Input      string
    Finish     domain.FinishReason
    ErrorCode  string
    ErrorMsg   string
    QueuedAt   time.Time
    StartedAt  *time.Time
    FinishedAt *time.Time
}

type CreateOptions struct {
    Title        string
    Provider     string
    Model        string
    SystemPrompt string
    Workspace    string
    ParentID     string
    Metadata     map[string]any
}

type Manager struct { /* repo, ids, clock */ }

func NewManager(repo Repository, ids id.Generator, clk clock.Clock) *Manager

func (m *Manager) Create(ctx context.Context, opts CreateOptions) (*Session, error)
func (m *Manager) Get(ctx context.Context, sessionID string) (*Session, error)
func (m *Manager) List(ctx context.Context, after string, limit int) ([]*Session, error)
func (m *Manager) SetStatus(ctx context.Context, sessionID string, st Status) error

func (m *Manager) EnqueueTurn(ctx context.Context, sessionID, input string) (*Turn, error)
func (m *Manager) ClaimNextTurn(ctx context.Context, sessionID string) (*Turn, error)
func (m *Manager) FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string) error
func (m *Manager) CancelQueued(ctx context.Context, sessionID, reason string) (int, error)

func (m *Manager) AppendMessage(ctx context.Context, msg domain.Message) (int64, error)
func (m *Manager) Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error)
func (m *Manager) Context(ctx context.Context, sessionID string, maxBytes int) ([]domain.Message, error)

// 启动时把上次异常退出的 running turn 标为 interrupted；不自动重放。
func (m *Manager) RecoverInterrupted(ctx context.Context) (int, error)
```

`Repository` 是 `store` 实现的窄接口（会话、turn、消息的 CRUD）；测试用内存实现。
关键不变量：

- `messages.seq` 在 session 内单调递增，插入与 turn 状态更新在同一事务。
- `turn.status=queued` 时 `input_text` 已持久化；消息在 turn 真正开始时才追加，
  避免多条排队用户消息被同一轮上下文提前看到。
- 同一 session 至多一个 running turn；由 `ClaimNextTurn` 的
  `UPDATE ... WHERE status='queued' ORDER BY seq LIMIT 1` 保证。

### 4.3 `internal/provider`：模型调用

```go
package provider

type Provider interface {
    Name() string
    Capabilities() Capabilities

    // Chat 是非流式调用；ChatStream 在收到增量时回调，返回最终聚合结果。
    Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
    ChatStream(ctx context.Context, req ChatRequest, yield func(StreamEvent) error) (ChatResponse, error)
}

type Capabilities struct {
    Streaming          bool
    ToolCalls          bool
    ParallelToolCalls  bool
    StrictJSONSchema   bool
    UsageInStream      bool
    MaxContextTokens   int
}

type ChatRequest struct {
    Model             string
    Messages          []domain.Message
    Tools             []domain.ToolSpec
    ToolChoice        string // "auto" | "none" | "required"
    Temperature       *float64
    MaxOutputTokens   int
    ParallelToolCalls *bool
    Metadata          map[string]string
}

type ChatResponse struct {
    Message           domain.Message
    ToolCalls         []domain.ToolCall
    FinishReason      domain.FinishReason
    Usage             domain.Usage
    ProviderRequestID string
}

type StreamEvent struct {
    Type          StreamEventType // text_delta | tool_call_delta | usage | done
    TextDelta     string
    ToolCallDelta *ToolCallDelta
    Usage         *domain.Usage
}

type ToolCallDelta struct {
    Index     int
    ID        string
    Name      string
    Arguments string // 分片，按 Index 拼接
}

type ErrorKind string

const (
    ErrAuth        ErrorKind = "auth"
    ErrRateLimit   ErrorKind = "rate_limit"
    ErrServer      ErrorKind = "server"
    ErrTimeout     ErrorKind = "timeout"
    ErrBadRequest  ErrorKind = "bad_request"
    ErrContext     ErrorKind = "context_length"
    ErrUnavailable ErrorKind = "unavailable"
)

type Error struct {
    Kind       ErrorKind
    StatusCode int
    RetryAfter time.Duration
    RequestID  string
    Message    string // 已脱敏，可直接给用户/模型
    Err        error
}

func (e *Error) Error() string
func (e *Error) Unwrap() error
```

OpenAI 兼容实现：

```go
package openai

type Config struct {
    BaseURL    string
    APIKey     string        // 由 config/cred 在启动时解析，不落盘
    HTTPClient *http.Client
    MaxRetries int
}

func New(cfg Config) (*Client, error)
func (c *Client) Name() string
func (c *Client) Capabilities() provider.Capabilities
func (c *Client) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error)
func (c *Client) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error)
```

实现要点（对应 OpenAI function calling / Chat Completions）：

- 请求 `POST {base_url}/chat/completions`，`tools` 形状为
  `{"type":"function","function":{"name","description","parameters","strict"}}`。
- 响应读取 `choices[].message.tool_calls[]`，每个含 `id`、`function.name`、
  `function.arguments`（JSON 字符串）；`finish_reason=="tool_calls"` 时继续循环。
- 工具结果以 `{"role":"tool","tool_call_id":"...","content":"..."}` 回填；多个调用必须每个都回填。
- 流式：解析 `data: {...}` SSE 帧，`choices[].delta.tool_calls[]` 按 `index` 聚合 ID/name/arguments；
  `arguments` 可能被任意切开，必须等 `finish_reason` 后再解析。
- 严格模式不是所有兼容实现都支持：`Strict` 只在该 Provider 的 `Capabilities.StrictJSONSchema`
  为真时置 true；否则仍发 `parameters`，由 runtime 二次校验。
- 重试：仅对 `429`、`5xx`、连接错误和超时重试；`400/401/403/404/context_length` 不重试。
  指数退避 0.5s/1s/2s/4s + 抖动，尊重 `Retry-After`，总时长受 turn context 限制。
- 计费：优先用响应 `usage`；缺失时按 `chars/4` 估算并标记 `estimated=true`（落库 detail）。
- 上下文超限：返回 `ErrContext`，engine 可执行一次裁剪重试（保留 system + 最近 N 轮 +
  所有 tool 结果摘要），裁剪策略记录审计。裁剪必须以"消息组"为单位：assistant 的
  `tool_calls` 与其全部 `role=tool` 回填必须一起保留或一起删除，不能拆散，否则下一次
  请求会被 Provider 以 400 拒绝。

### 4.4 `internal/tools`：工具框架

```go
package tools

type Call struct {
    ID          string
    SessionID   string
    TurnID      string
    Name        string
    Arguments   json.RawMessage
    Workspace   string
    Credentials cred.Grants // 零值表示无凭据；由 engine 按需注入
}

type Result struct {
    Content    string          // 回填给模型的文本/JSON 字符串
    IsError    bool            // 工具执行失败但对模型可恢复
    Structured json.RawMessage // 可选，便于测试/前端
    Truncated  bool
    Meta       map[string]string // 如 exit_code、sandbox_id、artifact_path
}

type Tool interface {
    Spec() domain.ToolSpec
    Call(ctx context.Context, call Call) (Result, error)
}

// 工具声明本次调用需要哪些配置中的 credential id（不是 vault 名）。
type Credentialed interface {
    RequiredCredentials(call Call) ([]string, error)
}

type Registry struct { /* schemas, tools */ }

func NewRegistry(v SchemaValidator) *Registry
func (r *Registry) Register(t Tool) error
func (r *Registry) Lookup(name string) (Tool, bool)
func (r *Registry) Specs(allowed []string) []domain.ToolSpec

type SchemaValidator interface {
    Compile(schema json.RawMessage) (CompiledSchema, error)
}

type CompiledSchema interface {
    Validate(doc json.RawMessage) error
}
```

内置工具（MVP）：

| 名称 | 作用 | 默认 | 关键约束 |
|---|---|---|---|
| `read_file` | 读工作区文件 | 开 | 路径必须在 workspace 内；`max_bytes<=1MiB` |
| `write_file` | 写工作区文件 | 开 | 原子写；禁止符号链接逃逸；单文件 `max_file_bytes` |
| `list_dir` | 列目录 | 开 | 深度/条目上限 |
| `run_command` | 执行 argv | **关** | 需显式配置 allowlist；无 shell；沙箱执行 |
| `http_request` | 受控 HTTP 请求 | 开 | 仅 http(s)、不跟随重定向；默认拒绝 loopback/私网；凭据由 §4.6 的 egress 注入 |

当前实际注册 5 个内置工具：`read_file`、`write_file`、`list_dir`、`run_command`（需
allowlist）与 `http_request`。`http_request` 声明可选 `credential` 参数，engine 按 §4.6
为本次工具调用创建短期 lease 并注入 `Grants`；未配置 broker 或缺少授权时 fail closed。

工具调用规则：

1. 工具名必须匹配 `^[A-Za-z0-9_-]{1,64}$`（OpenAI function name 约束）；注册时校验，
   重名拒绝。
2. 参数上限 64 KiB；JSON 必须能解析；按注册时编译的 schema 校验；失败返回
   `is_error=true` 的 tool 结果，让模型自行修正，不终止会话。
3. 工具返回内容上限 `max_tool_result_bytes`（默认 64 KiB）；超出部分写入
   `<workspace>/.agent/artifacts/<call-id>`，结果中返回路径、大小、sha256。
4. 工具 panic 必须被 recover 成 error 结果；不得带崩进程。
5. 策略拒绝（路径越界/命令未授权）标记 `denied`，与执行失败区分；审计 outcome 不同。
6. 工具结果回填前经过 redaction；任何 `error` 文本也不得包含凭据值。

### 4.5 `internal/sandbox`：进程隔离

```go
package sandbox

type Runner interface {
    Run(ctx context.Context, spec Spec) (Result, error)
}

type Spec struct {
    Argv    []string
    Dir     string
    Env     []string          // 只允许配置中的白名单变量
    Stdin   []byte
    Timeout time.Duration
    Limits  Limits
    Network NetworkMode       // "none" | "inherit"（MVP 仅 inherit 可保证）
}

type Limits struct {
    MemoryBytes    int64
    CPUSeconds     int64
    MaxProcesses   int
    MaxOpenFiles   uint64
    MaxFileBytes   int64
    MaxOutputBytes int64
}

type Result struct {
    ExitCode  int
    Stdout    []byte
    Stderr    []byte
    Truncated bool
    TimedOut  bool
    Killed    bool
    Duration  time.Duration
}

type ProcessRunner struct { /* policy, capabilities */ }

func NewProcessRunner(p Policy, opts Options) *ProcessRunner
func (r *ProcessRunner) Run(ctx context.Context, spec Spec) (Result, error)

type Policy struct {
    WorkspaceRoot   string
    CommandAllow    []string // 绝对路径或 PATH 名字
    EnvAllow        []string
    RequireLandlock bool
}

func (p Policy) CheckArgv(argv []string) error
func (p Policy) ResolvePath(rel string, forWrite bool) (string, error)
```

`ResolvePath` 的实现要求：

- 拒绝绝对路径、`..`、NUL、超长路径；用 `filepath.Clean` 后再判断。
- Linux 优先 `openat2(2)` + `RESOLVE_BENEATH|RESOLVE_NO_MAGICLINKS`；跨平台回退
  `EvalSymlinks` + `filepath.Rel` 前缀校验，并承认回退方案有 TOCTOU 窗口。
- 写入先写同目录临时文件再 rename；拒绝目标是目录或现有符号链接（除非目标是工作区内常规文件）。

### 4.6 `internal/cred`：凭据代理

```go
package cred

type Vault interface {
    GetSecret(ctx context.Context, name string) ([]byte, error)
    ListSecrets(ctx context.Context) ([]string, error)
}

type Broker interface {
    Acquire(ctx context.Context, req LeaseRequest) (Lease, error)
    Revoke(ctx context.Context, leaseID string) error
    Grants(ctx context.Context, leaseIDs []string) (Grants, error)
}

type LeaseRequest struct {
    SessionID    string
    TurnID       string
    ToolCallID   string
    CredentialID string // 配置里的逻辑名，如 "github"
    Purpose      string // 如 "tool:http_request"
    TTL          time.Duration
}

type Lease struct {
    ID           string
    CredentialID string
    ExpiresAt    time.Time
    Scopes       []Scope
}

type Scope struct {
    Tool    string
    Hosts   []string
    Methods []string
    Paths   []string // 可选前缀匹配
}

// Grants 是给工具的能力，不暴露 secret。
type Grants interface {
    Do(ctx context.Context, req *http.Request) (*http.Response, error)
    // Env 是 opt-in 的 ambient 注入；默认配置下可用性为 false。
    Env(ctx context.Context, name string) (string, error)
    Close() error
}
```

配置：

```go
type CredentialConfig struct {
    ID             string
    VaultSecret    string
    Header         string // 默认 Authorization
    Prefix         string // 如 "Bearer "
    TTL            time.Duration
    Allow          []Scope
    AllowAmbient   bool   // 默认 false；开启后 Env 才能返回值
    AllowPrivateIP bool   // 默认 false，拒绝 loopback/私网/link-local
}
```

> **实现状态**：`internal/cred` 已实现 `Broker.Acquire` / `Revoke` / `Grants` 与
> `Grants.Do` / `Env` / `Close`，`nexusvault` 实现 `GetSecret` / `ListSecrets`，lease 元数据
> 写入 `credential_leases`（不含 secret），engine 在每次工具调用前后自动发放与撤销 lease。
> `http_request` 已注册并接入 egress 注入。§7 描述的 lease 生命周期、scope 校验、默认拒绝
> 私网/loopback、失败关闭与审计均已交付。

### 4.7 `internal/audit`：审计

```go
package audit

type Event struct {
    Time       time.Time
    SessionID  string
    TurnID     string
    ToolCallID string
    Actor      string // runtime | engine | tool | cred | api | sandbox
    Action     string // session.create / tool.start / cred.lease.issued / ...
    Outcome    string // ok | denied | error | cancelled
    Target     string // 工具名/credential id/路径摘要，绝不含 secret
    Detail     json.RawMessage
}

type Logger interface {
    Emit(ctx context.Context, ev Event) error
}

type Reader interface {
    List(ctx context.Context, f Filter) ([]Event, error)
    Verify(ctx context.Context) (VerifyResult, error)
}

type Filter struct {
    SessionID string
    AfterSeq  int64
    Limit     int
}

type VerifyResult struct {
    OK        bool
    Checked   int64
    BrokenSeq int64
    Reason    string
}

type Redactor interface {
    Redact(in []byte) []byte
}

type LoggerImpl struct { /* store, redactor, mu */ }

func NewLogger(st *store.Store, red Redactor) *LoggerImpl
```

事件动作（最小集合）：

- `session.create` / `session.status` / `turn.queued` / `turn.start` / `turn.finish`
- `provider.call` / `provider.retry`
- `tool.start` / `tool.finish` / `tool.denied` / `tool.timeout`
- `sandbox.start` / `sandbox.finish` / `sandbox.kill`
- `cred.lease.issued` / `cred.use` / `cred.lease.revoked` / `cred.lease.denied`
- `api.request`（只记 method/path/status，不记 body）

哈希链：

```
hash_n = SHA-256( prev_hash || "\n" || canonical_json(event_without_hash) )
genesis prev_hash = 64 个 '0'
```

`canonical_json` 使用固定字段顺序/排序 key/`RFC3339Nano` UTC；redaction 在哈希前完成。
`audit_events` 表加 UPDATE/DELETE 触发器拒绝修改。哈希链只能证明"未被原地篡改"，
不能发现尾部截断；W-15 可增加定期把 head 写到只追加文件/外部锚点。

### 4.8 `internal/engine`：编排循环

```go
package engine

type Deps struct {
    Sessions *session.Manager
    Provider provider.Provider
    Tools    *tools.Registry
    Sandbox  sandbox.Runner
    Cred     cred.Broker
    Audit    audit.Logger
    Clock    clock.Clock
    Config   Config
}

type Config struct {
    MaxStepsPerTurn    int
    MaxTurnsPerSession int
    MaxContextBytes    int
    MaxToolResultBytes int
    DefaultToolTimeout time.Duration
}

type Engine struct { /* deps, actors, cancel funcs */ }

func New(d Deps) (*Engine, error)

// Start 启动 worker 与恢复流程；阻塞直到 ctx 取消。
func (e *Engine) Start(ctx context.Context) error

type SubmitOptions struct {
    IdempotencyKey string
}

type SubmitResult struct {
    TurnID string
    Queued bool
}

func (e *Engine) Submit(ctx context.Context, sessionID, input string, opts SubmitOptions) (SubmitResult, error)
func (e *Engine) Cancel(ctx context.Context, sessionID, reason string) error
func (e *Engine) Close(ctx context.Context) error
```

turn 循环（伪代码）：

```go
for turn := range claimed {
    for step := 0; step < maxSteps; step++ {
        resp, err := provider.ChatStream(ctx, req, emitDelta)
        if err != nil { classify/retry or fail turn; break }

        appendAssistant(resp.Message, resp.ToolCalls)
        if len(resp.ToolCalls) == 0 || resp.FinishReason != FinishToolCalls {
            finishTurn(completed); break
        }

        for _, tc := range resp.ToolCalls { // 顺序执行，确定性优先
            result := executeTool(ctx, tc) // schema → policy → lease → tool/sandbox
            appendToolMessage(tc.ID, result)
        }
    }
}
```

`executeTool` 的固定顺序：

1. 查注册表；未知工具 → tool error（不 panic）。
2. 校验 schema；失败 → tool error。
3. 若工具实现 `Credentialed`，取 credential IDs；对每个 ID 调 `Broker.Acquire`。
4. `Broker.Grants` 注入 `Call.Credentials`。
5. 以 `tool_call.timeout`（默认 120s）和 turn ctx 执行；`defer Grants.Close()`。
6. 结果 redaction、截断、落库、审计。
7. 任何一步失败都生成 `role=tool` 结果，保证 provider 的每个 tool_call 都有回填。

### 4.9 `internal/api`：HTTP

```go
package api

type Deps struct {
    Engine      *engine.Engine
    Sessions    *session.Manager
    Audit       Audit
    Idempotency IdempotencyStore
    Token       string          // 兼容旧版单 token
    Auth        *auth.Manager   // 多客户端身份 + 热轮换
    MaxRequestsPerClient int
    MaxBody     int64
    Version     string
    Commit      string
    BuildDate   string
    SchemaVersion int
    Now         func() time.Time
}

type Server struct { /* deps, mux */ }

func New(d Deps) *Server
func (s *Server) Handler() http.Handler
func (s *Server) Serve(ctx context.Context, ln net.Listener) error
```

- 默认只监听 loopback；`Bearer <api-token>` 常量时间比较。
- 非 loopback 监听必须显式 `--allow-remote` 且配置 token；MVP 不内置 TLS，建议 nexus
  通过 loopback/隧道访问。
- 请求体上限 1 MiB；JSON 严格解码（`DisallowUnknownFields`）。
- 统一错误：

```json
{"error":{"code":"session_not_found","message":"session not found","retryable":false}}
```

HTTP 契约见第 8 节。

---

## 5. SQLite schema

### 5.1 连接与迁移

- 驱动：`modernc.org/sqlite`（纯 Go，无 cgo）。
- DSN 建议：

```text
file:<path>?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)
```

- `db.SetMaxOpenConns(1)`：MVP 用单连接串行化写，避免 `SQLITE_BUSY`；WAL 下读不阻塞写。
  后续若读放大，再拆只读连接池。
- 迁移：`schema_migrations` + `embed` 的 `migrations/*.sql`；启动时在事务内按 version 升序执行。
- 时间：全部 `RFC3339Nano` UTC 文本，固定格式保证可排序。
- JSON 列由应用层校验；不依赖 SQLite JSON 扩展。
- 数据库文件、目录权限 0600/0700；不支持 NFS/SMB 上的数据目录。

```go
package store

type Store struct { /* *sql.DB, path */ }

func Open(ctx context.Context, path string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Migrate(ctx context.Context) error
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error

// 业务模块只依赖自己需要的窄接口（由 *Store 实现），例如：
type SessionRepo interface {
    InsertSession(ctx context.Context, s SessionRow) error
    GetSession(ctx context.Context, id string) (SessionRow, error)
    SetSessionStatus(ctx context.Context, id, status, updatedAt string) error
}
```

### 5.2 DDL（`0001_init.sql`）

> DDL 以 `internal/store/migrations/*.sql` 为准。除下方 `0001_init.sql` 外还有两个增量迁移：
> `0002_client_quota.sql` 为 `sessions` 增加 `client_id`（默认 `default`）和
> `idx_sessions_client_status`；`0003_idempotency_state.sql` 为 `idempotency_keys` 增加
> `state`（`pending`/`complete`，默认 `complete`）。下方保留 0001 的原始形态。

```sql
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id                TEXT PRIMARY KEY,
    title             TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'idle'
        CHECK (status IN ('idle','running','paused','completed','failed','cancelled')),
    provider          TEXT NOT NULL,
    model             TEXT NOT NULL,
    system_prompt     TEXT NOT NULL DEFAULT '',
    workspace         TEXT NOT NULL,
    parent_session_id TEXT REFERENCES sessions(id) ON DELETE SET NULL,
    metadata_json     TEXT NOT NULL DEFAULT '{}',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    completed_at      TEXT
);

CREATE INDEX IF NOT EXISTS idx_sessions_status_updated
    ON sessions(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS turns (
    id            TEXT PRIMARY KEY,
    session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    seq           INTEGER NOT NULL,
    status        TEXT NOT NULL
        CHECK (status IN ('queued','running','completed','failed','cancelled','interrupted')),
    input_text    TEXT NOT NULL DEFAULT '',
    input_json    TEXT NOT NULL DEFAULT '{}',
    finish_reason TEXT,
    error_code    TEXT,
    error_message TEXT,
    queued_at     TEXT NOT NULL,
    started_at    TEXT,
    finished_at   TEXT,
    UNIQUE (session_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_turns_session_status
    ON turns(session_id, status, seq);

CREATE TABLE IF NOT EXISTS messages (
    id              TEXT PRIMARY KEY,
    session_id      TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    turn_id         TEXT REFERENCES turns(id) ON DELETE SET NULL,
    seq             INTEGER NOT NULL,
    role            TEXT NOT NULL CHECK (role IN ('system','user','assistant','tool')),
    content         TEXT NOT NULL DEFAULT '',
    tool_calls_json TEXT NOT NULL DEFAULT '[]',
    tool_call_id    TEXT,
    name            TEXT,
    created_at      TEXT NOT NULL,
    UNIQUE (session_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_messages_session_seq
    ON messages(session_id, seq);

CREATE TABLE IF NOT EXISTS tool_calls (
    id                  TEXT PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    turn_id             TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    message_id          TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    arguments_json      TEXT NOT NULL,
    status              TEXT NOT NULL
        CHECK (status IN ('pending','running','succeeded','failed','denied','cancelled','interrupted')),
    result_text         TEXT,
    result_json         TEXT,
    error_code          TEXT,
    error_message       TEXT,
    exit_code           INTEGER,
    duration_ms         INTEGER,
    sandbox_id          TEXT,
    credential_lease_id TEXT,
    created_at          TEXT NOT NULL,
    started_at          TEXT,
    finished_at         TEXT
);

CREATE INDEX IF NOT EXISTS idx_tool_calls_session_created
    ON tool_calls(session_id, created_at);
CREATE INDEX IF NOT EXISTS idx_tool_calls_status
    ON tool_calls(status);

CREATE TABLE IF NOT EXISTS sandbox_runs (
    id           TEXT PRIMARY KEY,
    tool_call_id TEXT NOT NULL REFERENCES tool_calls(id) ON DELETE CASCADE,
    pid          INTEGER NOT NULL,
    pgid         INTEGER NOT NULL,
    status       TEXT NOT NULL
        CHECK (status IN ('running','exited','killed','lost')),
    started_at   TEXT NOT NULL,
    ended_at     TEXT,
    exit_code    INTEGER
);

CREATE INDEX IF NOT EXISTS idx_sandbox_runs_tool
    ON sandbox_runs(tool_call_id);

CREATE TABLE IF NOT EXISTS provider_calls (
    id                  TEXT PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    turn_id             TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    provider            TEXT NOT NULL,
    model               TEXT NOT NULL,
    request_json        TEXT NOT NULL,
    response_json       TEXT,
    status              TEXT NOT NULL CHECK (status IN ('running','succeeded','failed')),
    prompt_tokens       INTEGER NOT NULL DEFAULT 0,
    completion_tokens   INTEGER NOT NULL DEFAULT 0,
    cached_tokens       INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens    INTEGER NOT NULL DEFAULT 0,
    cost_usd            REAL NOT NULL DEFAULT 0,
    estimated_usage     INTEGER NOT NULL DEFAULT 0 CHECK (estimated_usage IN (0,1)),
    latency_ms          INTEGER NOT NULL DEFAULT 0,
    provider_request_id TEXT,
    error_code          TEXT,
    error_message       TEXT,
    created_at          TEXT NOT NULL,
    finished_at         TEXT
);

CREATE INDEX IF NOT EXISTS idx_provider_calls_session_created
    ON provider_calls(session_id, created_at);

CREATE TABLE IF NOT EXISTS credential_leases (
    id                TEXT PRIMARY KEY,
    session_id        TEXT NOT NULL,
    turn_id           TEXT,
    tool_call_id      TEXT,
    credential_id     TEXT NOT NULL,
    vault_secret_name TEXT NOT NULL,
    purpose           TEXT NOT NULL,
    status            TEXT NOT NULL
        CHECK (status IN ('active','used','revoked','expired','denied')),
    issued_at         TEXT NOT NULL,
    expires_at        TEXT NOT NULL,
    revoked_at        TEXT,
    use_count         INTEGER NOT NULL DEFAULT 0,
    last_used_at      TEXT
);

CREATE INDEX IF NOT EXISTS idx_credential_leases_session
    ON credential_leases(session_id, status);
CREATE INDEX IF NOT EXISTS idx_credential_leases_expiry
    ON credential_leases(status, expires_at);

CREATE TABLE IF NOT EXISTS audit_events (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id    TEXT NOT NULL UNIQUE,
    ts          TEXT NOT NULL,
    session_id  TEXT,
    turn_id     TEXT,
    tool_call_id TEXT,
    actor       TEXT NOT NULL,
    action      TEXT NOT NULL,
    outcome     TEXT NOT NULL CHECK (outcome IN ('ok','denied','error','cancelled')),
    target      TEXT NOT NULL DEFAULT '',
    detail_json TEXT NOT NULL DEFAULT '{}',
    prev_hash   TEXT NOT NULL,
    hash        TEXT NOT NULL UNIQUE
);

CREATE INDEX IF NOT EXISTS idx_audit_events_session
    ON audit_events(session_id, seq);
CREATE INDEX IF NOT EXISTS idx_audit_events_ts
    ON audit_events(ts);

CREATE TRIGGER IF NOT EXISTS audit_events_no_update
BEFORE UPDATE ON audit_events
BEGIN
    SELECT RAISE(ABORT, 'audit_events is append-only');
END;

CREATE TRIGGER IF NOT EXISTS audit_events_no_delete
BEFORE DELETE ON audit_events
BEGIN
    SELECT RAISE(ABORT, 'audit_events is append-only');
END;

CREATE TABLE IF NOT EXISTS idempotency_keys (
    key           TEXT PRIMARY KEY,
    method        TEXT NOT NULL,
    path          TEXT NOT NULL,
    request_hash  TEXT NOT NULL,
    response_code INTEGER NOT NULL,
    response_body TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    expires_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_idempotency_expiry
    ON idempotency_keys(expires_at);
```

### 5.3 设计说明

- **审计/lease 不设 session 外键**：会话删除后审计与凭据使用历史仍需保留；两者是
  独立合规记录。删除 session 时由应用层显式写 `session.delete` 审计。
- **`tool_calls.result_text` 是回填给模型的内容**；`result_json` 存结构化元数据
  （exit_code、artifact、truncated）。两者都经过 redaction。
- **`provider_calls.request_json/response_json` 用于回放与排障**。其中不应出现凭据值；
  若用户消息本身含敏感信息，属于本地数据，依赖 0600 权限保护。
- **`sandbox_runs` 只用于审计与诊断**；重启恢复不按 pid 盲杀（避免 pid 复用误杀），
  依赖 `Pdeathsig` + 进程组清理；残留标记为 `lost` 并告警。
- **`idempotency_keys`** 支持 nexus 重试：同 key + 同 request_hash 返回缓存响应；
  key 复用但 body 不同返回 409。TTL 24h，启动时清理过期项。
- **schema 演进**：只增表/加列；删除列走新表迁移。每一步迁移必须在 `BEGIN IMMEDIATE` 事务内。

---

## 6. 沙箱进程隔离方案

### 6.1 分层策略

| 层 | 机制 | MVP |
|---|---|---|
| L0 策略 | 工具白名单、命令 allowlist、路径解析、参数上限 | 必须 |
| L1 进程 | 独立进程组、`Pdeathsig`、超时杀组、父进程回收 | 必须 |
| L2 资源 | `RLIMIT_CPU/AS/NPROC/NOFILE/FSIZE/CORE`、输出上限 | Linux 必须；其他平台尽力 |
| L3 文件 | workspace 内路径 + Linux `openat2(RESOLVE_BENEATH)` | 必须 |
| L4 内核 | Landlock（文件/网络/信号范围） | Linux 可选，`auto` 探测 |
| L5 命名空间/VM | user/mount/pid/net namespace、gVisor、Firecracker | 不做（D3） |

### 6.2 执行流程

1. 工具构造 `sandbox.Spec`，`argv` 必须是数组；**不支持 shell 字符串**，从根上避免
   `; | && $()` 注入。
2. `Policy.CheckArgv`：
   - `argv[0]` 必须是绝对路径或 allowlist 中的名字；
   - allowlist 默认空，即 `run_command` 默认不可用；
   - 拒绝超长 argv、空 argv、NUL；
   - 可选地按"可执行文件绝对路径 + 参数前缀"匹配，而不是只匹配 basename。
3. `Policy.ResolvePath` 校验 cwd 与所有文件参数；cwd 固定为 session workspace。
4. runtime 通过**同一二进制的隐藏子命令**启动子进程：

```text
agent-runtime __sandbox-exec --spec-fd=3
```

   spec 通过 pipe 传入（避免 argv 泄露），helper 在 `exec` 目标前完成：
   - `prctl(PR_SET_NO_NEW_PRIVS, 1)`：禁止 setuid 提权；
   - `setrlimit`：CPU 秒数、地址空间、进程数、打开文件数、单文件大小、core=0；
   - 清空环境，只保留 `PATH`（固定最小路径）、`HOME=workspace`、`TMPDIR=workspace/.tmp`、
     `LANG=C.UTF-8`；
   - `chdir(workspace)`；
   - 可选 Landlock 规则（见 6.4）；
   - `syscall.Exec(target, argv, env)`，helper 不留在进程树中。
5. 父进程设置 `SysProcAttr{Setpgid: true, Pdeathsig: SIGKILL}`（Linux），记录 `pid/pgid`
   到 `sandbox_runs`，开始读 stdout/stderr。
6. `context` 到期或取消：
   - 先 `SIGTERM` 整个进程组，等待 2s；
   - 再 `SIGKILL` 进程组，`Wait` 回收；
   - 结果标记 `timed_out/killed`，审计 `sandbox.kill`。
7. 正常退出后也清理进程组中残留的后台子进程，防止命令留下 daemon。
8. stdout/stderr 使用有界 buffer（默认各 1 MiB）；超出继续读但丢弃并置 `truncated`，
   避免管道阻塞和内存放大。

`RLIMIT_NPROC` 按真实 UID 统计进程数，不是按进程树；同一 UID 下还有其他进程时会误伤。
因此：优先用专用系统用户；无法专用时把 `max_processes` 设为 0（不启用 NPROC 限制），
依赖超时杀组和进程组清理，并在 `doctor` 中告警。

### 6.3 为什么用 helper 而不是直接 `exec.Command` 设 rlimit

Go 的 `os/exec` 没有通用的 pre-exec hook；`SysProcAttr` 不能设置 rlimit。
helper 是同一二进制的隐藏子命令，不增加分发文件，也不依赖 cgo；它在 `exec` 前自降权限，
失败时以固定错误码退出，父进程据此拒绝执行（fail closed）。

helper 自身也必须执行与父进程相同的 allowlist/路径校验，spec 只从继承的 pipe 读取，
不接受普通命令行参数；不要把它当成通用 runner。这样即使模型诱使 `run_command`
执行 `agent-runtime __sandbox-exec`，也不能绕过策略（若 `agent-runtime` 不在 allowlist，
直接拒绝）。

### 6.4 Landlock（Linux 可选加固）

- 启动时用 `landlock_create_ruleset(NULL, 0, LANDLOCK_CREATE_RULESET_VERSION)` 探测 ABI；
  ABI >= 1 可用，>= 4 可限制 TCP connect。
- 规则建议：
  - 只读+可执行：`/usr`、`/bin`、`/lib`、`/lib64`、`/etc` 的必要子集；
  - 读写：session workspace（含 `.tmp`）；`/dev/null`、`/dev/zero` 读写；
  - 其余文件系统访问拒绝；网络 connect 默认拒绝（若 ABI >= 4，且该工具不需要网络）。
- 配置 `sandbox.landlock`：
  - `off`：不启用；
  - `auto`（默认）：可用则启用，失败记录 warning 并继续；
  - `require`：不可用则拒绝执行并报错。
- Landlock 不能限制 `chdir/stat/chmod` 等全部元数据操作（见 man page CAVEATS），
  因此它是纵深防御，不替代 allowlist。

### 6.5 跨平台降级

| 平台 | 进程组/超时 | rlimit | 文件约束 | 说明 |
|---|---|---|---|---|
| Linux | 完整 | helper + setrlimit | openat2/Landlock | 主目标平台 |
| macOS | 完整 | helper + setrlimit | EvalSymlinks 前缀校验 | 无 Landlock；建议专用用户 |
| Windows | Job Object（kill tree / 内存 / CPU） | 不适用 | 路径前缀校验 | W-13 实现；无同等文件沙箱 |

跨平台接口不变；平台能力通过 `sandbox.Capabilities()` 暴露给 `doctor` 和审计。
不支持的能力必须显式告警，而不是静默假装隔离。

### 6.6 方案对比与 D3 边界

| 方案 | 隔离边界 | 启动/开销 | 额外依赖 | 结论 |
|---|---|---|---|---|
| 进程 + rlimit + allowlist | 同内核、同 UID | 最低 | 无 | **MVP 选择** |
| + Landlock | 同 UID，内核 LSM 限制文件/网络 | 很低 | Linux 5.13+ | 可选加固 |
| bubblewrap | user/mount/pid/net namespace | 低 | `bwrap` 二进制 | 未来可选；违背"零外部依赖" |
| Docker/runc | namespaces + cgroups + capabilities | 中 | daemon/runtime | 不做（D3） |
| gVisor | 用户态内核 | 较高 | runsc | 不可信代码场景再评估 |
| Firecracker | 硬件虚拟化 microVM | 最高 | KVM/host 管理 | 多租户/强隔离场景 |

结论：**D3 维持**。但必须在 README/`doctor` 中明确"进程沙箱不是对抗恶意代码的
安全边界"；若要运行不可信代码，单独开工作项引入 gVisor/Firecracker，而不是悄悄
把进程沙箱当容器用。

### 6.7 W-15 实现补记

W-15 落地了 §6.2–6.5 的 MVP 路径，详细配置、helper 协议、Landlock 规则和失败语义见
[`sandbox.md`](./sandbox.md)。与本节早期草案的差异：

- `Policy` 增加 `Landlock string`（`off` / `auto` / `require`），不再使用布尔开关。
- `Spec` 增加 `WorkspaceRoot`，由工具逐次传入，避免 runner 复用全局 workspace。
- helper 的 spec 额外携带父进程解析后的绝对 allowlist，helper 在 `exec` 前再次校验。
- `run_command` 仅在 `sandbox.enabled=true` 且 `command_allowlist` 非空时注册。
- `doctor` 从 stub 变为可用：检查数据目录、provider 配置、沙箱能力和 allowlist 状态。
- Landlock 在 Linux 上实际安装规则（workspace 可写、系统路径只读、常用设备可用）；
  `auto` 失败时降级，`require` 失败时 fail closed。

---

## 7. 凭据代理协议（对接 nexus vault）

### 7.1 原则

1. 模型上下文、工具参数、工具结果、日志、错误、SQLite 中都**不得出现明文密钥**。
2. 工具默认拿不到密钥，只拿到**受限 egress 能力/lease**；runtime 代注入请求头。
3. 只在内存中持有明文，作用域为一次工具调用；调用结束立即清零并撤销 lease。
4. 失败关闭（fail closed）：vault 不可用、token 错误、scope 不匹配都拒绝执行，
   不回退到环境变量（除非显式配置并审计）。
5. 配置里的逻辑 credential id（如 `github`）与 vault secret name（如 `github-token`）
   分离；模型只能引用前者，且必须在该工具允许列表内。

### 7.2 nexus vault 发现与连接

nexus 的本地控制面（参考 nexus-go `internal/control`）：

- 状态目录：`$NEXUS_HOME`，默认 `~/.nexus`。
- 地址：`<nexus_home>/daemon.json` 的 `control_addr` 字段（形如 `127.0.0.1:4434`）。
- 鉴权：`<nexus_home>/control-token`，0600，单行 64 位 hex；
  请求头 `X-Nexus-Loopback-Token`。
- 协议：Connect over h2c；服务 `nexus.v1.VaultService`，方法 `GetSecret` / `ListSecrets`。
- MVP 只用 `GetSecret`（`ListSecrets` 仅用于 `doctor` 诊断，不自动取用）。

请求（Connect unary JSON）：

```http
POST /nexus.v1.VaultService/GetSecret HTTP/1.1
Host: 127.0.0.1:4434
Content-Type: application/json
Connect-Protocol-Version: 1
X-Nexus-Loopback-Token: <64-hex>

{"name":"github-token"}
```

成功：

```json
{"secret":"<base64>"}
```

错误（Connect JSON）：

```json
{"code":"not_found","message":"vault: no secret with that name"}
```

映射：

| Connect code | runtime 错误 | 行为 |
|---|---|---|
| `not_found` | `ErrCredentialNotFound` | 工具失败，不重试 |
| `unauthenticated` / `permission_denied` | `ErrVaultUnauthorized` | 拒绝，提示检查 token |
| `unavailable` / 连接失败 | `ErrVaultUnavailable` | 最多重试 1 次（短退避），仍失败则工具失败 |
| `invalid_argument` | `ErrCredentialInvalid` | 拒绝 |

实现放在 `internal/cred/nexusvault`，只依赖 `net/http` + `golang.org/x/net/http2`（h2c），
不引入整个 nexus-go/protobuf 依赖；协议形状用集成测试锁定。若 nexus 后续改 protobuf
字段，适配器是唯一改动点。

安全约束：

- 不跟随重定向；只连 `control_addr`；地址必须是 loopback（127.0.0.0/8 或 ::1）。
- 超时 3s；响应体上限 2 MiB；secret 上限与 vault 一致（1 MiB）。
- token 只从文件读取，0600 校验；不打印、不写入 audit。
- 不在启动时缓存全部 secret；按 lease 懒加载。

### 7.3 lease 生命周期

```
tool 声明需要 credential "github"
  → Broker 校验：credential 配置存在、tool 在 scope、session/turn 允许
  → Vault.GetSecret("github-token")            [内存]
  → 生成 lease_id，写 credential_leases(active)，audit issued
  → 构造 Grants（内存中持有 header 值）
  → 工具通过 Grants.Do 发请求
       → 校验目标 host/method/path ∈ scope
       → 注入 Header: Authorization: Bearer <value>
       → 发请求；响应体上限/超时/重定向策略
       → use_count++，audit cred.use（只记 host/method/status）
  → 工具结束 / 超时 / 取消
       → clear(secret)，lease revoked，audit revoked
```

- TTL 默认 60s，最大 5min；到期后 `Do` 拒绝。
- lease 不能跨 session/tool call 复用；`Grants` 的 `Close` 幂等。
- `credential_leases` 只存 credential id、vault secret name、scope 摘要、时间；
  **没有 secret 列**。
- 进程崩溃后启动时把 `active` lease 标为 `expired`；内存中的密钥随进程消失。
- 内存清零是"尽力而为"：Go 的 string/HTTP header 可能产生运行时副本，无法保证物理擦除；
  真正的边界是"只在受控进程内存中、短 TTL、用后撤销"，而不是承诺零残留。

### 7.4 两种注入模式

**A. 代注入（默认，唯一推荐）**

- 适用于 `http_request` 及未来的 HTTP 类工具。
- 工具永远看不到密钥；只看到 `Grants.Do`。
- host/method/path 由配置 scope 限制；默认拒绝 loopback/私网/link-local，防 SSRF。
- 重定向：不自动跟随；需要时由工具显式发起并重新经过 scope 校验。
- 响应头中的 `Set-Cookie` 默认不返回给模型（只看 body）；body 经过大小限制与 redaction。
- 审计只记录 host、method、状态码、lease id，不记录 header/body。

**B. ambient 注入（opt-in，高风险）**

- 适用场景：必须由子进程自己完成认证的工具（如 `git push`、`aws` CLI）。
- 配置 `allow_ambient: true` 后，`Grants.Env(ctx, "GITHUB_TOKEN")` 才返回明文；
  或者由 runtime 把 secret 写入子进程的匿名 pipe/memfd，通过固定 FD 传递。
- 仍然要求：命令在 allowlist、scope 匹配、lease 短 TTL、审计记录环境变量名。
- 明确风险：子进程可读取/外传密钥；因此默认关闭，且必须在文档中提示。

**MVP 范围：默认只启用 A。** B 通过 `allow_ambient: true` 显式 opt-in；`Grants.Env`
在未开启时返回 `ErrScopeDenied` 并写 `cred.env` denied 审计，开启后才返回明文并记录环境
变量名。这样"agent 永远拿不到明文密钥"在默认配置下成立。

### 7.5 Provider API key 的处理

Provider 的 key 也走同一套来源解析：

- `source: env`：启动时读环境变量，只存内存；
- `source: vault`：启动时通过 `Vault.GetSecret` 读取，只存内存。

Provider 客户端不把 key 放进请求日志/错误；OpenAI 客户端错误信息在返回前经过 redaction。
运行中不轮换 key（MVP）；轮换需要重启，避免热更新带来的并发复杂度。

### 7.6 不落盘校验

测试与运行时都要保证：

- `audit_events.detail_json` 不包含 secret；
- `tool_calls.arguments_json/result_text` 不包含 secret；
- `provider_calls.request_json/response_json` 不包含 secret；
- 日志（stderr/文件）不包含 secret；
- 错误字符串不包含 secret。

redaction 规则至少覆盖：`sk-`、`ghp_`/`gho_`/`ghu_`/`ghs_`/`ghr_`、`AKIA[0-9A-Z]{16}`、
`Bearer <token>`、PEM 私钥块、常见 `password=`/`token=` 形式。redaction 不是万能的，
所以根本策略仍是"不把 secret 交给模型/工具/日志"。

---

## 8. HTTP API（MVP）

### 8.1 鉴权与通用约定

- 仅 loopback；`Authorization: Bearer <api-token>`；token 文件 0600。
- 请求/响应 `application/json; charset=utf-8`；SSE 用 `text/event-stream`。
- 时间 RFC3339Nano UTC；ID 带前缀（`ses_`、`turn_`、`call_`、`msg_`、`lease_`）。
- `Idempotency-Key` 用于 POST 创建/提交；同 key 同 body 返回首次响应。
- 错误响应见 4.9。

### 8.2 端点

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/v1/healthz` | 存活；不查 DB |
| `GET` | `/v1/version` | 版本、commit、schema version |
| `POST` | `/v1/sessions` | 创建会话 |
| `GET` | `/v1/sessions` | 列表（`status`、`limit`、`after`） |
| `GET` | `/v1/sessions/{id}` | 详情 + usage 汇总 |
| `POST` | `/v1/sessions/{id}/turns` | 提交用户输入，入队 |
| `GET` | `/v1/sessions/{id}/turns` | 轮次列表 |
| `GET` | `/v1/sessions/{id}/messages` | 消息（`after_seq`） |
| `GET` | `/v1/sessions/{id}/events` | SSE：文本增量/工具状态/turn 状态 |
| `POST` | `/v1/sessions/{id}/cancel` | 取消当前/排队 turn |
| `POST` | `/v1/sessions/{id}/complete` | 标记会话完成 |
| `GET` | `/v1/sessions/{id}/audit` | 审计分页 |
| `GET` | `/v1/audit/verify` | 校验哈希链 |

创建会话：

```json
POST /v1/sessions
{
  "title": "修一个 bug",
  "provider": "openai",
  "model": "gpt-5.6-terra",
  "system_prompt": "你是……",
  "workspace": "/home/me/ws/project",
  "metadata": {"source": "nexus", "task_id": "t-123"}
}
```

```json
201 Created
{
  "id": "ses_...",
  "status": "idle",
  "provider": "openai",
  "model": "gpt-5.6-terra",
  "workspace": "/home/me/ws/project",
  "created_at": "2026-12-11T15:00:00.123456789Z"
}
```

提交 turn：

```json
POST /v1/sessions/ses_.../turns
Idempotency-Key: nexus-task-t-123-attempt-1
{"input":"请修复 ..."}
```

```json
202 Accepted
{"turn_id":"turn_...","status":"queued","queue_position":0}
```

SSE 事件：

```text
event: turn.started
data: {"turn_id":"turn_...","at":"..."}

event: message.delta
data: {"turn_id":"turn_...","text":"正在检查"}

event: tool.started
data: {"tool_call_id":"call_...","name":"read_file"}

event: tool.finished
data: {"tool_call_id":"call_...","status":"succeeded","duration_ms":12}

event: turn.finished
data: {"turn_id":"turn_...","status":"completed","finish_reason":"stop"}
```

- SSE 只做实时推送；断线重连用 `GET /messages?after_seq=` 补齐，避免为事件流再建一张表。
- `GET /sessions/{id}` 返回累计 tokens/cost，按 `provider_calls` 聚合。
- 取消语义：取消 running turn（context cancel + 杀沙箱）和所有 queued turn；
  session 回到 `idle`；已完成的工具结果保留。
- 会话删除不在在线 API 中；离线维护用 `agent-runtime gc --session-retention <duration>`
  清理超过保留期且无 `queued`/`running` turn 的 `idle`/`completed`/`failed`/`cancelled`
  会话（级联删除 turns/messages/tool_calls/sandbox_runs/provider_calls，保留
  `audit_events` 与 `credential_leases`，并写 `session.delete` / `gc.run` 审计）。
  同时清理过期的幂等键；`--dry-run` 只读预览。必须先停服执行以避免审计链头缓存
  分叉（P53）。

### 8.3 会话状态机

```
idle ──submit──▶ running ──finish────────▶ idle
  │                 ├─turn fail（可恢复）──▶ idle（可继续新 turn）
  │                 ├─fatal（配置/鉴权）───▶ failed（通常需新会话或修配置）
  │                 └─cancel───────────────▶ idle（turn=cancelled）
  ├─complete──────────────────────────────▶ completed（不可再提交）
  └─pause（等待审批，预留）────────────────▶ paused
```

- `completed` 是显式完成的终态；`failed` 用于不可恢复的会话级错误；`cancelled` 保留给
  显式的会话级取消（MVP 的 `POST /cancel` 只取消 turn，不把会话置为 cancelled）。
- 普通 turn 失败（模型 500、工具失败）不应把整个会话置为 failed，否则用户无法重试；
  失败信息记录在 turn 上。
- `paused` 为未来人工审批预留，W-15 不实现审批 UI 时不会进入该状态。

---

## 9. 错误、重试、取消与恢复

### 9.1 错误分类

| 类别 | 例子 | 处理 |
|---|---|---|
| 用户/请求错误 | 非法 JSON、session 不存在 | 4xx + 明确 code |
| Provider 可重试 | 429、5xx、超时、连接重置 | 指数退避，次数/上限由 `provider.max_retries`、`retry_backoff`、`retry_max_backoff` 配置（默认 4 次 / 500ms / 8s） |
| Provider 不可重试 | 401、400、context_length | 失败 turn；401 提示检查 key |
| 工具可恢复 | 参数 schema 不符、文件不存在 | tool result `is_error=true`，模型继续 |
| 工具策略拒绝 | 路径越界、命令不允许 | tool result `is_error=true` + `denied` 审计 |
| 凭据失败 | vault 不可用、scope 不匹配 | 工具失败；不回退 |
| 取消 | 用户 cancel/进程退出 | turn=cancelled/interrupted |

### 9.2 取消传播

`submit → turn ctx` 派生：

```
session ctx
  └─ turn ctx (cancel on user/API/shutdown)
       ├─ provider HTTP request ctx
       ├─ tool ctx (timeout)
       └─ sandbox process group
```

- Provider 请求用 `http.NewRequestWithContext`；客户端超时兜底。
- 工具 ctx 取消后，`Runner` 必须杀进程组并等待回收。
- `Grants.Close` 在 defer 中执行，确保 lease 撤销。
- API `cancel` 后不再生成新的 assistant 文本/工具调用；已完成的消息保留，仅为已声明的
  tool call 补合成结果（§9.5）。

### 9.3 崩溃恢复

启动时（单事务）：

1. `turns.status='running'` → `interrupted`，写 `error_code=interrupted`；
2. `sessions.status='running'` → `idle`；
3. `credential_leases.status='active'` → `expired`；
4. `sandbox_runs.status='running'` → `lost`（不按 pid 盲杀）；
5. 对中断 turn 写审计 `turn.interrupted`，记录最后完成的工具调用；
6. 对中断 turn 中"assistant tool_calls 已落库、工具结果未落库"的调用补合成结果
   （§9.5），保证历史可继续使用；不重新执行工具。

**不自动重放工具调用**，因为写文件/发请求/执行命令可能有副作用。用户可以：
- 新开 turn 让模型从当前工作区状态继续；或
- 使用 `agent-runtime replay` 只读回放上下文，不执行工具。

### 9.4 幂等

- API 层 `Idempotency-Key` 防 nexus 重试重复入队。
- 工具层不承诺幂等；由模型/任务设计避免重复副作用。
- provider 重试只针对未产生响应的请求；若响应已开始流式输出，不再重试整个请求，
  避免重复计费/重复 tool call。流式中断时标记 turn failed，由用户决定是否重试。

### 9.5 工具调用消息组完整性

Provider 要求每个 `assistant.tool_calls[i].id` 都有且至少一个对应的
`role=tool`、`tool_call_id` 相同的消息。崩溃、取消、超时都可能发生在"assistant 消息已
落库、工具结果尚未落库"之间，因此：

- turn 结束（完成/失败/取消/中断）前，engine 检查该 turn 的所有 tool call；
  对缺失结果的调用补一条合成 tool 消息，内容为 `{"error":"cancelled"}` /
  `{"error":"interrupted"}` / `{"error":"result_not_persisted"}`，标记 `is_error=true`；
- 合成消息同样经过审计（`tool.finish`，outcome=`cancelled`/`error`）；
- `session.Context` 加载历史时再次校验消息组；发现孤立 tool call 时在内存中补合成结果，
  不修改历史（除非恢复流程显式修复）；
- 这样用户取消或进程崩溃后，下一条用户消息不会因历史不完整而 400。

取消时不再生成新的 assistant 文本/工具调用，但允许补上述"已声明调用的结果"，
以确保历史可继续使用。

---

## 10. 测试策略

### 10.1 原则

- 确定性：注入 `clock.Clock` 与 `id.Generator`；测试不 sleep 等墙钟，使用可控时钟/短超时。
- 不访问真实网络/真实 key/真实 nexus；所有外部依赖用 httptest 或 fake 实现。
- 每个测试用 `t.TempDir()` 独立 SQLite/workspace；`t.Cleanup` 关闭。
- 行为断言优先：断言 DB 行、HTTP 响应、审计事件、退出码，而不是内部调用次数。
- `go test ./...`、`go vet ./...`、`go test -race ./...` 必须过；Linux CI 额外跑 sandbox 测试。

### 10.2 分层测试

| 层 | 重点 | 方式 |
|---|---|---|
| `domain`/`id` | 边界、前缀、时间格式 | 表驱动单测 |
| `store` | 迁移、约束、事务、并发写、WAL | 临时 DB；并发 goroutine 写 |
| `session` | 状态机、队列、消息 seq、恢复 | fake repo + 真 SQLite 两套 |
| `provider/openai` | SSE 解析、多 tool call 分片、重试、usage | httptest SSE fixtures |
| `tools` | JSON Schema、参数上限、panic recover、截断 | 表驱动；恶意参数 |
| `sandbox` | 路径逃逸、符号链接、超时杀组、rlimit、输出上限 | Linux build tag；helper 进程 |
| `cred` | vault 发现/token、lease TTL、scope、fail closed、无明文落盘 | fake Connect server |
| `audit` | 哈希链、redaction、append-only 触发器、篡改检测 | 直接改 DB 验证 |
| `engine` | turn 循环、工具回填、重试、取消、恢复 | fake provider/tool/sandbox |
| `api` | 鉴权、幂等、SSE、错误码、状态码 | `httptest.Server` |
| e2e | 派任务→模型→工具→产出 | 假 OpenAI + 临时 workspace |

### 10.3 关键用例

**Provider / function calling**

- 流式文本：多个 `data:` 帧拼成完整文本。
- 单个 tool call：`id/name/arguments` 被拆成多帧，按 index 聚合后 JSON 合法。
- 多个 tool call：index 0/1 交错，最终顺序与 index 一致；每个都有 `tool_call_id` 回填。
- `finish_reason=tool_calls` 后继续请求；工具结果以 `role=tool` 发送。
- 非法 arguments（截断/非 JSON）→ tool error，不崩溃。
- 429 带 `Retry-After` → 重试；400/401 → 不重试；流中断 → 不整请求重试。
- usage 缺失 → estimated 标记；usage 存在 → 原样记账。

**Sandbox**

- `read_file("../../etc/passwd")`、绝对路径、symlink 指向外部 → 拒绝。
- `write_file` 到工作区外/现有 symlink → 拒绝；正常写入原子可见。
- `run_command` 未配置 allowlist → 拒绝。
- 超时命令（子进程再 fork 子进程）→ 整个进程组被杀，无残留。
- 内存超限/输出超限 → 进程失败或输出截断，父进程不 OOM。
- 正常命令退出码/ stdout/stderr/耗时正确。
- Landlock 可用/不可用/`require` 三种路径（可用性用 build tag/跳过）。

**Credential**

- fake nexus：正确 token + `GetSecret` → lease，`Grants.Do` 注入头。
- token 文件缺失/权限过宽/格式错误 → 明确错误。
- vault 404 → 不重试；unavailable → 有限重试后失败。
- scope 外 host/method → 拒绝；redirect 到 scope 外 → 拒绝。
- TTL 到期 → 拒绝；`Close` 后再用 → 拒绝。
- 审计/DB/日志无明文 secret（扫描测试）。
- 默认 `Env` 不可用；`allow_ambient=true` 才可用且审计。

**Session / Engine / API**

- 同一 session 两个 turn：第二个 queued，第一个完成后才运行；消息顺序正确。
- cancel running：provider ctx 取消、沙箱被杀、turn=cancelled、session=idle。
- 崩溃恢复：手工把 turn 置 running 后启动 → interrupted，不自动执行工具；
  已声明但未落结果的 tool call 被补合成结果。
- 崩溃/取消后继续对话：历史消息组完整，下一次 provider 请求不会被 400 拒绝。
- 幂等：同 key 同 body 返回同一 turn；同 key 不同 body → 409。
- SSE：文本 delta、tool start/finish、turn finish 顺序正确；断线后 messages 补齐。
- API token 错误/缺失 → 401；body 超限 → 413；未知字段 → 400。

**e2e（G1 门槛）**

1. 启动 fake OpenAI（SSE）返回 `write_file` tool call。
2. 创建 session → 提交 turn。
3. runtime 在临时 workspace 写文件；工具结果回填；fake 返回最终文本。
4. 断言：文件内容、messages 顺序、tool_calls 状态、provider_calls usage、audit 链完整。
5. 失败场景：工具被拒绝、provider 500 重试、vault 不可用、超时取消。

### 10.4 测试工具与门禁

- 测试辅助按包就近放置：`internal/session` 的 fake repo、`internal/provider/openai` 的 SSE
  fixture、各包自己的 `httptest` server；没有共享的 `internal/testutil` 包。
- `//go:build linux` 放 Linux 专属 sandbox 测试；其他平台只测接口与降级路径。
- 可选 fuzz：JSON Schema 校验器、SSE 解析器、路径解析器（`go test -fuzz`）。
- gold file：API JSON/审计 canonical JSON；更新必须显式 `-update`。
- CI：`go build ./...`、`go vet ./...`、`go test ./...`、`go test -race ./...`；
  不依赖 cgo；不在测试里读取真实 `~/.nexus`。

---

## 11. 决策复核（D1–D3）

### D1：Go + SQLite（modernc.org/sqlite 纯 Go）

**结论：维持。**

- Go 单二进制、跨平台交叉编译、静态部署符合项目目标；标准库足以实现 HTTP/JSON/SSE。
- modernc.org/sqlite 无 cgo，避免交叉编译工具链；SQLite 单文件便于备份/迁移。
- 约束：
  - 单写连接 + WAL + `busy_timeout`；不把 DB 放 NFS/SMB。
  - 迁移必须版本化、事务化；禁止运行时 `ALTER` 猜测。
  - 性能不是首要目标；个人 agent 的写入量很小。若未来并发读放大，再拆只读连接池。
- 风险：modernc 版本与 SQLite 特性差异、二进制体积增大；通过 pin 版本 + 迁移测试控制。

### D2：MVP 只做 OpenAI 兼容协议

**结论：维持，但明确是 Chat Completions 优先。**

- Chat Completions 是兼容面最广的接口（OpenAI、Azure 兼容层、vLLM、Ollama、各类网关），
  符合"任意设备、最小依赖"的目标。
- OpenAI function calling 的关键形状已经稳定：`tools` + `tool_calls` + `role=tool` 回填；
  流式按 `index` 聚合。实现按此协议，不绑定具体模型。
- 约束：
  - MVP 不做 Responses API；`provider.Provider` 接口保留，后续用 adapter 增加。
  - strict JSON Schema 不是所有兼容实现都支持；能力探测 + runtime 二次校验。
  - 不同 provider 的 usage/错误码差异由 adapter 归一化。
- 风险：兼容实现的 tool-call 流式细节可能不同（字段缺失、arguments 分片不规则）；
  W-11 用 fixture 覆盖主流形状，并对未知字段宽容解析。

### D3：MVP 用进程级隔离，不做容器

**结论：维持，但补充威胁模型与加固路径。**

- 单二进制目标与容器运行时冲突；个人设备上引入 Docker/gVisor 会显著提高部署成本。
- 进程级隔离足以防"模型误用工具/路径越界/失控进程"，这是 MVP 的主要风险。
- 必须明确它不是对抗恶意代码的安全边界；需要强隔离时另开工作项（第 6.6 节）。
- MVP 最低要求：
  - 独立进程组 + 超时杀组 + `Pdeathsig`；
  - 命令/路径 allowlist，`run_command` 默认关闭；
  - rlimit（Linux）+ 输出上限；
  - Linux 可选 Landlock；
  - 专用低权限用户部署建议。
- 跨平台：Linux 完整；macOS/Windows 尽力降级，并通过 `doctor` 显示能力差异。

---

## 12. 工作包映射与实现顺序

> **实现状态**：W-02～W-15 已全部交付；后续 P3 / P6 / P7 / P17 / P21 的增量见
> `CHANGELOG.md`。下表保留最初的工作包拆分，便于追溯设计来源。

| 工作包 | 依赖本文章节 | 交付 |
|---|---|---|
| W-02 骨架 | 2.3、4、5.1 | `go.mod`、包骨架、接口编译、迁移框架、`doctor` 占位 |
| W-10 会话与持久化 | 4.2、5 | SQLite schema、session/turn 状态机、续跑、恢复 |
| W-11 Provider | 4.3 | OpenAI Chat Completions、SSE、重试、usage |
| W-12 工具框架 | 4.4 | Registry、JSON Schema、内置文件工具、artifact 截断 |
| W-13 沙箱 | 4.5、6 | ProcessRunner、helper、rlimit、超时/输出、Landlock 可选 |
| W-14 凭据代理 | 4.6、7 | nexus vault 客户端、lease、egress 注入、redaction |
| W-15 API + 审计 + e2e | 4.7、4.9、8、10 | HTTP/SSE、审计链、G1 e2e |

建议顺序：W-02 → W-10 →（W-11 与 W-12 可并行）→ W-13 → W-14 → W-15。
W-14 的 `Vault` 接口在 W-02 就定义，W-10/W-12 可用 fake 实现解耦。

### 12.1 新增依赖与理由

| 依赖 | 用途 | 理由 |
|---|---|---|
| `modernc.org/sqlite` | SQLite 驱动 | D1 已定；纯 Go、无 cgo、可交叉编译 |
| `github.com/santhosh-tekuri/jsonschema/v6` | 工具参数 JSON Schema 校验 | 纯 Go、支持 draft 2020-12；避免手写不完整校验器 |
| `golang.org/x/sys` | rlimit / prctl / Landlock / Windows Job Object | 标准库未暴露这些系统调用包装；仅薄封装 |
| `medivhc/tracekit` | 结构化 tracing / NDJSON 事件 | 本地 replace；轻量、可关闭 |

不引入：Web 框架、ORM、Docker SDK、protobuf/nexus-go 全量依赖、日志框架、YAML 解析器。
新依赖的最终版本在 W-02 `go.mod` 中 pin，并在 PR/issue 里再次说明。

### 12.2 W-01 验收对照

| issue #1 要求 | 本文位置 |
|---|---|
| 模块划分（session/provider/tools/sandbox/cred/api/audit）与接口签名 | §2、§4 |
| SQLite schema | §5 |
| 沙箱进程隔离方案 | §6 |
| 凭据代理协议（对接 nexus vault） | §7 |
| 测试策略 | §10 |
| 复核 D1–D3 | §11 |
| "完整可作骨架依据" | §2.3、§4、§5.2、§12 |

---

## 13. 开放问题（不阻塞 W-02）

1. **（已解决）`run_command` 默认关闭还是给一组保守 allowlist？** 采用默认关闭：未配置
   `sandbox.command_allowlist` 时不注册该工具；显式配置后才可用。
2. **（已解决）Landlock 是否在 W-13 必须交付？** 已实现 `off` / `auto` / `require` 三种
   模式；默认 `auto`，`require` 在不可用主机上拒绝启动。
3. **（已解决）ambient 凭据注入是否进入 MVP？** 默认关闭；`Grants.Env` 已接通
   `allow_ambient` opt-in 审计路径，若要支持 `git push` 等子进程场景可按需开启。
4. **Windows/macOS 的隔离验收标准。** 本文建议只保证超时/进程组/路径约束，不承诺 rlimit 等价。
5. **Provider 是否需要在 MVP 支持 Responses API。** 本文建议不支持，先稳定 Chat Completions。
6. **审计尾部截断检测。** 哈希链不能发现删除最后 N 条；是否增加外部 head 锚点仍开放。
7. **（已解决，P53）会话删除/数据保留策略。** `agent-runtime gc` 离线执行：
   `--session-retention` 清理超过保留期且无活动 turn 的非运行会话，级联删除会话数据；
   `--idempotency` 清理过期幂等键；`--dry-run` 只读预览。**审计保留期定义为永久保留、
   `gc` 永不裁剪 `audit_events` 或 `credential_leases`**，以维持哈希链可验证与合规
   历史；每次删除写 `session.delete` 审计，实际运行写 `gc.run` 汇总审计。

---

## 14. 参考

- OpenAI, Function calling guide: <https://platform.openai.com/docs/guides/function-calling>
- OpenAI Chat Completions API（tools/tool_calls）: <https://platform.openai.com/docs/api-reference/chat>
- Linux `landlock(7)` man page: <https://man7.org/linux/man-pages/man7/landlock.7.html>
- bubblewrap（unprivileged sandbox）: <https://github.com/containers/bubblewrap>
- gVisor（用户态内核）: <https://gvisor.dev/docs/>
- Firecracker（microVM）: <https://firecracker-microvm.github.io/>
- Docker Engine security（namespace/cgroup/capabilities）: <https://docs.docker.com/engine/security/>
- nexus-go Vault（本地控制面实现，仓库内参考）: `internal/vault/vault.go`、`internal/control/vault_service.go`、
  `proto/nexus/v1/vault.proto`
- platoon 录制/回放设计（借鉴录制事件、同步回放、模型调用计数的思想）:
  `docs/DESIGN.md`（platoon 仓库）

---

## 15. P59 补充：MCP sampling

P59 在 §1.2 所述非目标之上补充了最小 sampling 能力（仍不含 roots 动态更新、
`resources/subscribe`、SSE/HTTP 传输或 MCP 服务端）：

- `mcp.ServerConfig.Sampling` 为可选 `SamplingHandler`；非 nil 时 `initialize`
  声明 `sampling`，客户端在独立 goroutine 中响应 `sampling/createMessage`，
  校验消息/角色/文本内容/`maxTokens`/`includeContext`/`stopSequences` 上限，
  超时或 `Close` 取消 context，错误映射为 JSON-RPC error；nil 时保持
  `-32601` 行为。
- `serve`/`run` 通过 `newProviderSamplingHandler` 将请求映射到
  `provider.ChatRequest`（新增 `StopSequences` 与 OpenAI wire `stop`），并把
  `finish_reason=length` 映射为 `stopReason=maxTokens`；默认 `endTurn`。
- 确定性测试覆盖 helper 子进程握手/采样/禁用/错误、请求校验、响应归一化、
  provider 映射与命令接线。
