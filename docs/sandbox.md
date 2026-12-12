# 工具沙箱（W-15）

本文记录 W-15 对 `internal/sandbox`、`run_command` 工具和 demo 的产品化补记。
总体设计见 [`DESIGN.md`](./DESIGN.md) §6；实现边界以本文为准。

## 1. 范围与边界

W-15 交付的是**进程级工具沙箱**，不是容器或 VM：

- 同一内核、同一 UID，不能对抗已经取得同用户权限的恶意代码。
- 目标是把模型/提示注入造成的破坏限制在：允许的命令、workspace 路径、受限资源、
  清理过的环境变量和（Linux）Landlock 文件视图内。
- 不入表的能力：user/mount/pid/net namespace、cgroup、gVisor、Firecracker。
  运行不可信代码仍应使用外层隔离。

`run_command` 默认关闭：只有 `sandbox.enabled=true` 且
`sandbox.command_allowlist` 非空时才注册并暴露给模型。

## 2. 分层策略

| 层 | 实现 | 说明 |
|---|---|---|
| L0 策略 | `Policy.CheckArgv` / `ResolveCommand` / `ResolvePath` | 空 allowlist 拒绝；无 shell；argv 上限 64 KiB / 64 项；命令名或绝对路径精确匹配 |
| L0 策略 | `Policy.filterEnv` | 默认清空环境；额外变量必须列入 `env_allowlist` |
| L1 进程 | 独立进程组 | 超时/取消先 `SIGTERM`，宽限期后 `SIGKILL` 整个进程组，正常退出后清理残留子进程 |
| L2 资源 | Linux helper + `setrlimit` | CPU、地址空间、进程数、打开文件数、单文件大小；core=0 |
| L3 文件 | workspace 路径校验 | 绝对路径、`..`、符号链接逃逸全部拒绝；`cwd` 必须在 workspace 内 |
| L4 内核 | Landlock（Linux） | `off` / `auto` / `require`；工作区可写，系统路径只读可执行 |
| 输出 | 有界 buffer | stdout/stderr 各自上限，超出继续排空但丢弃，标记 `truncated` |

### 2.1 命令匹配

- allowlist 条目是**名字**（如 `ls`）时，只匹配不含路径分隔符的 `argv[0]`，并通过固定
  `PATH=/usr/local/bin:/usr/bin:/bin` 解析成绝对路径。
- allowlist 条目是**绝对路径**（如 `/bin/cat`）时，只匹配完全相同的绝对路径。
- 禁止相对路径、`..`、NUL、空 argv、超长 argv。
- 因此 `["sh","-c","..."]` 只有在显式允许 `sh` 时才能运行；默认 allowlist 里不应出现
  `sh`、`bash`、`python` 这类通用解释器。

### 2.2 环境变量

子进程环境最终固定为：

```text
PATH=/usr/local/bin:/usr/bin:/bin
HOME=<workspace>
TMPDIR=<workspace>/.tmp（不可创建时退回 workspace）
LANG=C.UTF-8
+ env_allowlist 中列出的变量
```

`LD_PRELOAD`、`LD_LIBRARY_PATH`、`BASH_ENV` 等不会从父进程继承，除非显式列入
`env_allowlist`。凭据值不应进入子进程环境，仍应通过凭据代理按需注入。

## 3. helper 协议

Linux 上 runtime 通过同一二进制的隐藏子命令启动目标进程：

```text
agent-runtime __sandbox-exec --spec-fd=3 --error-fd=4
```

- spec 只从继承的 pipe（fd 3）读取，不经过 argv，避免命令行泄露/伪造。
- helper 在 `exec` 前完成：Landlock 探测与规则、`setrlimit`、
  `PR_SET_NO_NEW_PRIVS`、`chdir`、`umask 0077`。
- setup 失败写到 fd 4，父进程读到后 fail closed（不执行目标命令）。
- helper 会再次校验：`argv[0]` 绝对且命中父进程解析后的 allowlist、`dir` 在
  workspace 内、环境变量格式合法。
- 成功时 `syscall.Exec` 替换自身，不额外留下进程。

非 Linux 平台不启用 helper。Windows 改用 Job Object（进程树/内存/CPU/进程数）
和受限令牌（`CreateRestrictedToken`），仍保留 allowlist、路径校验、超时和输出上限；
Android/Termux 继承 Linux 能力。rlimit/Landlock/Job Object 的实际可用性由
`sandbox.Capabilities` 明确报告。平台安装与差异见 [`PLATFORMS.md`](./PLATFORMS.md)。

## 4. Landlock

`applyLandlock` 在 Linux 上安装路径规则：

| 路径 | 权限 |
|---|---|
| workspace | 读、写、创建、删除、重命名、执行 |
| `/usr`、`/bin`、`/sbin`、`/lib`、`/lib64`、`/etc`、`/proc`、`/sys` | 只读 + 执行 |
| 目标可执行文件所在目录 | 只读 + 执行 |
| `/dev/null`、`/dev/zero`、`/dev/full`、`/dev/random`、`/dev/urandom`、`/dev/tty` | 读写 |

- `landlock=off`：不安装。
- `landlock=auto`（默认）：内核支持则安装；安装失败则继续运行（仍有 allowlist、
  进程组、rlimit），不静默假装已隔离。
- `landlock=require`：启动时探测不到 ABI 直接拒绝启动；helper 安装失败则拒绝执行。

Landlock 不限制 `stat/chdir/chmod` 等全部元数据操作，也不替代 allowlist。

## 5. 配置

```json
{
  "sandbox": {
    "enabled": true,
    "max_timeout": "30s",
    "memory_bytes": 536870912,
    "cpu_seconds": 60,
    "max_processes": 64,
    "max_open_files": 256,
    "max_output_bytes": 1048576,
    "max_file_bytes": 16777216,
    "landlock": "auto",
    "command_allowlist": ["ls", "/bin/cat"],
    "env_allowlist": ["PATH", "LANG"]
  }
}
```

环境变量：

| 变量 | 对应字段 |
|---|---|
| `AGENT_RUNTIME_SANDBOX_ENABLED` | `enabled` |
| `AGENT_RUNTIME_SANDBOX_MAX_TIMEOUT` | `max_timeout` |
| `AGENT_RUNTIME_SANDBOX_MEMORY_BYTES` | `memory_bytes` |
| `AGENT_RUNTIME_SANDBOX_CPU_SECONDS` | `cpu_seconds` |
| `AGENT_RUNTIME_SANDBOX_MAX_PROCESSES` | `max_processes` |
| `AGENT_RUNTIME_SANDBOX_MAX_OPEN_FILES` | `max_open_files` |
| `AGENT_RUNTIME_SANDBOX_MAX_OUTPUT_BYTES` | `max_output_bytes` |
| `AGENT_RUNTIME_SANDBOX_MAX_FILE_BYTES` | `max_file_bytes` |
| `AGENT_RUNTIME_SANDBOX_LANDLOCK` | `landlock` |
| `AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST` | 逗号分隔的 `command_allowlist` |
| `AGENT_RUNTIME_SANDBOX_ENV_ALLOWLIST` | 逗号分隔的 `env_allowlist` |

配置校验会拒绝空 allowlist 条目、NUL、非法 duration、非正输出/文件上限和未知
Landlock 模式。

## 6. `run_command` 工具

参数 schema：

```json
{
  "argv": ["ls", "-1"],
  "cwd": ".",
  "stdin": "",
  "timeout_ms": 5000
}
```

- `argv` 必填，数组，不经过 shell。
- `cwd` 相对 workspace，默认 workspace 根目录。
- `timeout_ms` 会被配置的 `sandbox.max_timeout` 截断。
- 返回 JSON：`exit_code`、`stdout`、`stderr`、`duration_ms`、`timed_out`、
  `killed`、`truncated`。
- 非零退出码是**工具执行成功但结果失败**：`is_error=true`、`error_code=exit_status`。
- 超时为 `error_code=timeout`；策略拒绝走 `denied` 审计结果，不会启动进程。
- 结果超过 `limits.max_tool_result_bytes` 时由工具注册表写入
  `<workspace>/.agent/artifacts/<call-id>`。

## 7. 可观测性与 doctor

- 审计 outcome 区分 `ok` / `denied` / `error` / `cancelled`。
- 工具 trace 事件包含 tool、call、outcome、duration、truncated、error_code。
- `agent-runtime doctor` 报告平台能力、Landlock 可用性、数据目录可写性和
  `run_command` 是否因空 allowlist 而关闭。

产品级沙箱验收（真实二进制 + allowlist 命中/拒绝 + 审计）见
[`sandbox-acceptance.md`](./sandbox-acceptance.md)。

## 8. 测试

| 测试 | 覆盖 |
|---|---|
| `internal/sandbox/sandbox_test.go` | allowlist 名字/绝对路径匹配、NUL/超长 argv、路径逃逸、符号链接、环境过滤、capabilities |
| `internal/sandbox/process_test.go` | helper 执行、退出码、超时杀组、ctx 取消、输出截断、环境隔离、cwd 逃逸、Landlock 越界读 |
| `internal/tools/command_test.go` | 拒绝、成功、非零退出、超时、cwd 逃逸、环境过滤、runner 错误、大结果 artifact |
| `internal/config/sandbox_test.go` | 文件/环境变量配置、默认值、非法值 |

## 9. 已知限制

1. `RLIMIT_NPROC` 按真实 UID 统计；同 UID 下其他进程多时可能误伤。无法使用专用用户时
   可将 `max_processes` 设为 `0`，依赖进程组和超时。
2. Landlock 是纵深防御，不是完整文件沙箱；`stat/chdir/chmod` 等元数据操作仍可见。
3. 没有网络命名空间；`Spec.Network` 目前是策略意图，不是强制隔离。需要网络隔离时
   使用外层容器或后续引入 namespace。
4. 非 Linux 平台没有 rlimit/Landlock；`doctor` 会明确报告能力差异。
5. 进程沙箱不能运行不可信代码；该场景应使用 gVisor/Firecracker 等外层边界。
