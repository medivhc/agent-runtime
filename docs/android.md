# Android 与 gomobile 绑定评估（W-40，v0.8.0）

本文补充 [`PLATFORMS.md`](./PLATFORMS.md) 的 Android 部分：Termux 单二进制交付
已经可用（当前发布 `0.8.0`）；gomobile 绑定只做接口评估，尚未进入发布物。

## 1. Termux 交付（已支持）

Termux 是标准 Linux 用户态，直接使用 `linux/arm64` 归档：

```bash
pkg install tar
curl -LO https://github.com/medivhc/agent-runtime/releases/download/v0.8.0/agent-runtime_0.8.0_linux_arm64.tar.gz
tar xzf agent-runtime_0.8.0_linux_arm64.tar.gz
./agent-runtime doctor
```

建议把 `data_dir`、`workspace_root` 放在 `$HOME` 下：

```json
{
  "listen": "127.0.0.1:7419",
  "data_dir": "~/.agent-runtime",
  "workspace_root": "~/.agent-runtime/workspaces"
}
```

约束：

- Android 的 `/sdcard`、`/storage/emulated/0` 受 SELinux 与 scoped storage 限制，
  不作为默认 workspace；
- 没有 systemd；用 `termux-wake-lock`、`nohup` 或 Termux:Boot；
- Landlock / rlimit 取决于内核与 Termux 权限，`landlock=auto` 自动降级，
  `require` 在不可用时拒绝启动；
- 单二进制、纯 Go SQLite，无需 NDK。

## 2. gomobile 评估

### 2.1 约束

`gomobile bind` 依赖 cgo、Android NDK 和 JNI 胶水层。核心仓库承诺
`CGO_ENABLED=0`，因此不能把 `internal/*` 直接交给 gomobile 编译。推荐结构：

```text
agent-runtime/
  cmd/agent-runtime/      # 纯 Go，单二进制（Termux / Linux / Windows）
  internal/               # 纯 Go 核心
  mobile/                 # 独立 cgo 包装层（未来），仅在 gomobile 构建时启用
```

`mobile/` 只暴露字符串、字节切片和简单结构体，不把 `context.Context`、
`map`、`chan`、`error` 之外的复杂类型带过 JNI 边界。

### 2.2 接口草案

```go
// Package agentruntime is the future gomobile-facing wrapper. It is a draft:
// it is not built by default and must remain a thin adapter over internal/*.
package agentruntime

// Runtime is the lifecycle handle returned to Java/Kotlin.
type Runtime interface {
	// Start loads JSON config, opens SQLite and prepares the engine.
	Start(configJSON string) error
	// Shutdown stops workers and closes the database.
	Shutdown() error
}

// TurnResult is a JNI-friendly snapshot; no pointers or maps escape.
type TurnResult struct {
	Status    string // completed | failed | cancelled | interrupted
	Text      string
	ErrorCode string
	ErrorMsg  string
}

// Session is the per-conversation API.
type Session interface {
	// NewSession creates a session rooted at an app-private directory.
	NewSession(workspace, title string) (sessionID string, err error)
	// Submit enqueues one turn and returns its id.
	Submit(sessionID, prompt string) (turnID string, err error)
	// WaitTurn blocks until a terminal state or timeoutMS elapses.
	WaitTurn(sessionID, turnID string, timeoutMS int) (TurnResult, error)
	// Cancel requests cooperative cancellation.
	Cancel(sessionID, turnID string) error
}
```

Kotlin 侧大致对应：

```kotlin
val rt = Agentruntime.newRuntime()
rt.start(configJson)
val session = rt.newSession(filesDir.resolve("ws").path, "Android")
val turn = session.submit(sessionId, "写一个 hello.txt")
val result = session.waitTurn(sessionId, turn, 30_000)
```

### 2.3 生命周期与线程

| 事项 | 约定 |
|---|---|
| 初始化 | 由 `Application.onCreate` 或前台 Service 调用 `Start` |
| 生命周期 | 绑定层持有 `context.Context`，`Shutdown` 取消所有 turn |
| 线程 | gomobile 会为每次 Java 调用分配 goroutine；绑定层自身串行化 SQLite 写入 |
| 回调 | 第一版只提供阻塞式 `WaitTurn`；SSE 回调后续再加，避免 JNI 回调生命周期问题 |
| 凭据 | 仍走 `data_dir/api-token` 或宿主注入，禁止把明文密钥放进 `configJSON` |
| 存储 | workspace 必须是 app-private 目录；不使用 `/sdcard` |

### 2.4 结论

- **短期**：Android 以 Termux 单二进制交付，已验证可构建、可运行、无 cgo。
- **中期**：如果需要在普通 Android app 内嵌，再引入独立 `mobile/` 模块；
  核心不引入 cgo，CI 继续保证 `GOOS=android GOARCH=arm64 CGO_ENABLED=0` 可编译。
- **风险**：gomobile 的生命周期、后台限制（Doze / 前台服务）和 JNI 回调复杂度
  高于 HTTP loopback；对大多数 app，推荐直接以子进程 / loopback 方式集成。
