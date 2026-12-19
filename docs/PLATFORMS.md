# 平台支持（W-40，v0.8.0）

本文记录 agent-runtime 在 Linux、Windows 与 Android 上的安装方式、平台差异和
安全边界。当前发布版本为 `0.8.0`，数据库 schema 为 `3`。总体设计见
[`DESIGN.md`](./DESIGN.md)，沙箱实现细节见 [`sandbox.md`](./sandbox.md)，配置
字段见 [`config.md`](./config.md)，发布工程见 [`release.md`](./release.md)。

## 1. 支持矩阵

| 平台 | 架构 | 发布归档 / 构建目标 | 运行方式 | 进程隔离 | 状态 |
|---|---|---|---|---|---|
| Linux | amd64 / arm64 | `agent-runtime_0.8.0_linux_{amd64,arm64}.tar.gz` | 单二进制、systemd | 进程组 + rlimit + Landlock | 一级交付 |
| Windows | amd64 / arm64 | `agent-runtime_0.8.0_windows_{amd64,arm64}.tar.gz`（`.exe`） | 单二进制、SCM 服务 | Job Object + 受限令牌 | 一级交付 |
| Android | arm64 | `agent-runtime_0.8.0_linux_arm64.tar.gz`（Termux） | Termux 单二进制 | 继承 Linux/Termux 能力 | 一级交付 |
| Android | arm64 | `GOOS=android GOARCH=arm64`（不单独归档） | gomobile 绑定（嵌入 app） | 由宿主 app 决定 | 评估中，见 [`android.md`](./android.md) |
| macOS | amd64 / arm64 | `agent-runtime_0.8.0_darwin_{amd64,arm64}.tar.gz` | 单二进制 | 进程组（无 rlimit/Landlock） | 构建支持 |

`GOOS=windows`、`GOOS=android`（arm64）与 Linux 一样参与 CI 交叉编译矩阵；
核心模块始终使用 `CGO_ENABLED=0`（SQLite 使用纯 Go 的 modernc.org/sqlite），
因此单个二进制即可部署，不需要 C 工具链或 NDK。

### 1.1 归档与元数据核对

发布产物由 `make release` 生成，默认目标见 [`release.md`](./release.md) §3：

```bash
sha256sum -c SHA256SUMS --ignore-missing
./agent-runtime version     # 0.8.0 (<commit>) built <UTC timestamp>
./agent-runtime doctor
curl -H "Authorization: Bearer $(head -n1 ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/version
# {"version":"0.8.0", ..., "schema_version":3}
```

Android/Termux 使用 `linux_arm64` 归档；`android/arm64` 只在 CI 中编译和
交叉编译测试二进制，不作为独立归档发布。Windows 归档解压后的可执行文件为
`agent-runtime.exe`。

## 2. 构建与 CI

```bash
# 本机构建
CGO_ENABLED=0 go build -o agent-runtime ./cmd/agent-runtime

# 三个平台交叉编译（CI 同款）
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build ./...
CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build ./...
```

`.github/workflows/ci.yml` 包含：

- `ubuntu-latest` 与 `windows-latest` 上的 `build` / `vet` / `go test ./...`；
- Windows、Android、Linux-arm64 的交叉编译与测试二进制编译；
- 显式的“无 cgo”检查（`CGO_ENABLED=0 go list -deps ./...` 不得出现 `C`）。

仓库的 `go.mod` 把同组织的 tracekit 固定到 `v0.5.0`：由于
`medivhc/tracekit` 的模块路径没有域名，使用
`replace medivhc/tracekit => github.com/medivhc/tracekit v0.5.0` 从 GitHub
模块代理解析。单独 clone 本仓库即可构建，CI 不再需要额外克隆 tracekit。

发布归档仍由 `make release` / [`release.md`](./release.md) 生成；Windows 目标
产出 `agent-runtime.exe`。

## 3. 安装矩阵

| 平台 | 获取 | 安装 / 启动 | 后台运行 |
|---|---|---|---|
| Linux | `agent-runtime_<ver>_linux_amd64.tar.gz` | `tar xzf ... && ./agent-runtime doctor` | systemd unit 或 `nohup` |
| Windows | `agent-runtime_<ver>_windows_amd64.tar.gz` | 解压后 `.\agent-runtime.exe doctor` | `agent-runtime service install`（SCM） |
| Android/Termux | `linux_arm64` 归档 | `pkg install tar`，解压后 `./agent-runtime doctor` | `termux-wake-lock` + `nohup` / Termux:Boot |

三端默认都只监听回环地址 `127.0.0.1:7419`。除非显式传入 `--allow-remote`，
`serve` 会拒绝绑定 `0.0.0.0`、局域网地址或公网地址；这条检查在 Windows 与
Android 上同样生效，并由 `cmd/agent-runtime/main_test.go` 覆盖。

API token 文件位于 `<data_dir>/api-token`：

- Linux / Android：POSIX 权限必须为 `0600`，否则拒绝加载；
- Windows：权限由 ACL 继承，运行时不检查 POSIX mode（见
  [`../internal/auth/auth.go`](../internal/auth/auth.go) 的 `validateFileInfo`）。

## 4. 平台差异

| 能力 | Linux | Windows | Android / Termux |
|---|---|---|---|
| 进程树清理 | 独立进程组，`SIGTERM` → `SIGKILL` | Job Object，`TerminateJobObject` | 同 Linux（Termux） |
| 内存 / CPU / 进程数限额 | `setrlimit` | Job Object（`ProcessMemoryLimit`、`PerJobUserTimeLimit`、`ActiveProcessLimit`） | 取决于内核与 Termux 权限 |
| 单文件大小 / 打开文件数 | `RLIMIT_FSIZE` / `RLIMIT_NOFILE` | 无 Job Object 等价项，由外层或窄 allowlist 约束 | 同 Linux |
| 文件视图 | Landlock（`off` / `auto` / `require`） | 受限令牌 + workspace 路径校验 | 内核支持时可用 Landlock，否则自动降级 |
| 令牌权限 | 不变 | `CreateRestrictedToken(DISABLE_MAX_PRIVILEGE)`，禁用特权（`SeChangeNotifyPrivilege` 除外） | 不变 |
| 路径分隔符 | `/` | `\`，盘符与 UNC；大小写不敏感 | `/` |
| 裸命令解析 | 固定 `/usr/local/bin:/usr/bin:/bin` | 固定 `%SystemRoot%\System32` 等目录 + `PATHEXT`（`.exe/.com/.bat/.cmd`） | 同 Linux |
| 环境变量 | 大小写敏感 | 大小写不敏感，统一注入 `USERPROFILE`、`TEMP`、`TMP` | 大小写敏感 |
| 信号 | `SIGINT` / `SIGTERM` | SCM Stop/Shutdown 或 `TerminateJobObject` | `SIGINT` / `SIGTERM`（Termux） |
| 后台服务 | systemd / OpenRC | Windows 服务（SCM） | Termux:Boot |

### 4.1 路径与权限

- `data_dir`、`workspace_root` 与 `api-token` 统一通过 `filepath` 处理，不手写
  `/`；`~` 在 Unix 使用 `HOME`，在 Windows 使用 `USERPROFILE`。
- 路径中的空格与 Unicode（例如 `C:\Users\张三\My Documents`）在三端都支持，
  测试见 `internal/config/platform_test.go` 与 `internal/tools/platform_test.go`。
- SQLite 的 `file:` DSN 在 Windows 上会规范化为 `file:///C:/...`，避免把盘符
  误解析成 host；审计与状态数据库因此可以放在任意用户目录。
- workspace 内的绝对路径、盘符路径、UNC、根路径和 `..` 逃逸都会被拒绝；
  Windows 的盘符比较使用大小写不敏感规则。

## 5. Windows

### 5.1 进程沙箱

Windows 没有 `rlimit` / Landlock，`internal/sandbox` 使用以下组合：

1. **Job Object**：整个命令树加入同一个 Job，`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`
   保证父进程异常退出时子进程被回收；同时设置内存、CPU 与活动进程数上限。
2. **受限令牌**：通过 `CreateRestrictedToken` + `DISABLE_MAX_PRIVILEGE` 去掉
   调试、备份、取得所有权等特权，子进程仍以当前用户身份访问 workspace。
3. **CREATE_SUSPENDED + 先入 Job 再恢复线程**：消除“子进程在被加入 Job 之前
   派生子进程”的竞态。

`agent-runtime doctor` 会输出：

```text
platform=windows process_group=true rlimits=false landlock=false job_object=true restricted_token=true
```

Windows 不提供 `MaxOpenFiles` / `MaxFileBytes` 的 Job Object 等价能力；请使用
较窄的 `command_allowlist`，或在需要强隔离时把 runtime 放进容器 / 专用账户。

### 5.2 回环与凭据路径

- `serve` 默认绑定 `127.0.0.1:7419`；`isLoopbackListen` 在 Windows 上同样接受
  `localhost`、`127.0.0.1` 与 `[::1]`，拒绝 `0.0.0.0` / `[::]`。
- 凭据文件、SQLite 数据库和审计链都在 `data_dir` 下，使用与 Linux 相同的
  `filepath.Join` 规则；Windows 上不依赖 POSIX mode，而是继承目录 ACL。
- 若使用 nexus vault，建议把 `vault.nexus_home` 指向服务账户可读的绝对路径。
- 凭据代理（`internal/cred` 的 Broker）、nexus vault 客户端与 `http_request` 已实现，
  lease 元数据走同一 SQLite 数据库，明文密钥只保留在受控进程内存中并随工具调用撤销；
  Windows 上控制 token 不检查 POSIX mode（沿用目录 ACL），nexus 控制面仍强制 loopback。

### 5.3 安装为 Windows 服务

内置 SCM 管理（推荐）：

```powershell
# 先准备绝对路径的配置，data_dir / workspace_root 也用绝对路径
.\agent-runtime.exe service install -config C:\agent-runtime\config.json
.\agent-runtime.exe service start
.\agent-runtime.exe service status
.\agent-runtime.exe service stop
.\agent-runtime.exe service uninstall
```

服务默认以 LocalSystem 启动并随开机启动。生产环境建议使用专用低权限账户，并把
`data_dir` / `workspace_root` 的 ACL 授予该账户：

```powershell
sc.exe config agent-runtime obj= ".\svc-agent" password= "<password>"
```

也可以用 `sc.exe` 达到同样效果：

```powershell
sc.exe create agent-runtime binPath= "C:\agent-runtime\agent-runtime.exe service run -config C:\agent-runtime\config.json" start= auto
sc.exe start agent-runtime
```

若不允许注册服务，也可以用计划任务在开机时启动普通 `serve`（不会获得 SCM 的
停止/关机回调，需自行处理进程退出）：

```powershell
schtasks /create /tn agent-runtime /sc onstart /ru SYSTEM /rl HIGHEST `
  /tr "\"C:\agent-runtime\agent-runtime.exe\" serve --config C:\agent-runtime\config.json"
schtasks /run /tn agent-runtime
```

脚本封装见 [`../scripts/install-windows-service.ps1`](../scripts/install-windows-service.ps1)。
安装后检查：

```powershell
Invoke-RestMethod http://127.0.0.1:7419/v1/healthz -Headers @{ Authorization = "Bearer $env:AGENT_RUNTIME_TOKEN" }
```

## 6. Android / Termux

### 6.1 Termux 单二进制

Termux 运行标准 Linux 用户态，推荐使用 `linux/arm64` 归档；`GOOS=android` 构建
用于 NDK / gomobile 嵌入，二者都在 CI 中编译验证。`GOOS=android` 构建不启用
Linux helper，因此 rlimit / Landlock 由宿主进程决定；需要内核限额时请使用 Termux
的 `linux/arm64` 归档。

```bash
pkg install tar curl
curl -LO https://github.com/medivhc/agent-runtime/releases/download/v0.8.0/agent-runtime_0.8.0_linux_arm64.tar.gz
tar xzf agent-runtime_0.8.0_linux_arm64.tar.gz
./agent-runtime doctor
./agent-runtime serve --config config.json
```

注意：

- Android 的 `data_dir` / workspace 必须在 Termux 可写目录（通常是
  `$HOME/.agent-runtime`），不要指向 `/sdcard` 等受 SELinux 限制的位置；
- Termux 没有 systemd，使用 `termux-wake-lock` 保持进程，或 Termux:Boot 启动；
- Landlock 是否可用取决于内核；`landlock=auto` 会自动降级，`require` 会在不可用
  时拒绝启动；
- 单二进制仍使用纯 Go SQLite，不需要 NDK。

### 6.2 gomobile 绑定评估

`gomobile bind` 需要 cgo 与 Android NDK，与“核心保持无 cgo”的约束冲突。评估结论
是把绑定放在独立的 `mobile/` 包装层（cgo），核心 `internal/*` 仍然 `CGO_ENABLED=0`。
接口草案、生命周期与限制见 [`android.md`](./android.md)。

## 7. 测试矩阵

| 测试 | Linux | Windows | Android 交叉 |
|---|---|---|---|
| `go build ./...` | ✅ | ✅ | ✅ |
| `go vet ./...` | ✅ | ✅ | ✅ |
| `go test ./...` | ✅ | ✅ | 仅交叉编译测试二进制 |
| Job Object / 受限令牌 | — | `internal/sandbox/process_windows_test.go` | — |
| 回环地址校验 | `cmd/agent-runtime/main_test.go` | 同左 | 同左 |
| 路径 / 权限 | `*_platform_test.go` | 同左 | 同左 |

POSIX 权限断言在 Windows 上自动跳过；symlink 测试在 Windows 无权限创建链接时
跳过，而不是失败。

## 8. 发布冒烟核对

发布前在每个平台至少完成下表检查。Linux 上可先用 `make check && make cross`
统一验证 build/vet/test/交叉编译，再运行平台相关命令。

| 平台 | 冒烟命令 | 期望 |
|---|---|---|
| 通用（Linux CI） | `make check` | gofmt、vet、`go test ./...` 全绿 |
| 通用（Linux CI） | `make cross` | windows amd64/arm64、android arm64、linux arm64 编译通过 |
| Linux | `make quickstart` | 构建、`version`、`doctor`、token `0600` 通过 |
| Linux | `make release-demo` | 最后一行 `RESULT: PASS (18 checks)` |
| Linux | `make acceptance` | 报告无 FAIL，SSE 断线重连与审计链通过 |
| Linux | `make release` | 生成 `dist/agent-runtime_0.8.0_*`、`SHA256SUMS`、`release.json` |
| Windows | `.\agent-runtime.exe version` / `doctor` | 版本 `0.8.0`；`job_object=true`、`restricted_token=true` |
| Windows | `Invoke-RestMethod http://127.0.0.1:7419/v1/version` | `schema_version=3`，`version=0.8.0` |
| Windows | `.\agent-runtime.exe service install -config <abs config>` | 服务可安装、启动、查询状态、停止、卸载 |
| Android/Termux | `./agent-runtime version` / `doctor` | 版本 `0.8.0`；能力标志按内核自动降级 |
| Android/Termux | `./agent-runtime serve --config config.json` + `/v1/healthz` | 200，监听 `127.0.0.1:7419` |
| Android 交叉 | `CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build ./...` | 通过，无 cgo |

`release-demo` 会显式断言 `schema_version=3`；升级 p17 之后若脚本仍断言 schema 2，
会在 `version endpoint` 一步失败，这是发布收口时需要核对的已知回归点。

## 9. 已知限制

1. Windows 的 `MaxOpenFiles` / `MaxFileBytes` 没有等价内核限额。
2. Job Object 的内存上限按进程计、CPU 上限按 Job 用户时间计，与 Linux 的
   `RLIMIT_AS` / `RLIMIT_CPU` 语义接近但不完全相同。
3. 受限令牌不移除用户对 workspace 的访问权限，也不限制网络；需要网络隔离时使用
   外层容器或 Windows Firewall 规则。
4. Android 上的 SELinux、文件访问和后台保活由系统策略决定；Termux 之外的发行
   方式需要单独验证。
5. gomobile 绑定尚未交付，仅提供接口评估。
6. Windows 上 `api-token` 的保密性依赖 `data_dir` 的目录 ACL；请把 `data_dir`
   放在服务账户私有目录，或手动收紧该目录权限。
