# 升级与回滚（v0.8.0）

本文给出从 0.7.x（或 0.6.x）升级到 0.8.0、以及升级失败时回滚的完整步骤。
0.8.0 的数据库变更只有一条**增量迁移**（`0003_idempotency_state.sql`：给
`idempotency_keys` 增加 `state` 列，默认 `complete`）。从 0.6.x 直接升级时还会
应用 0.7.0 的 `0002_client_quota.sql`。生产升级仍应先备份、再验证、最后切换流量。

## 1. 升级前检查

1. 确认当前版本与数据目录：

   ```bash
   ./agent-runtime version
   ./agent-runtime doctor
   ```

2. 停止旧进程（Ctrl-C、`systemctl stop` 或按你的进程管理方式），确保没有正在
   写入的 turn：

   ```bash
   # 如果由 systemd 管理：
   systemctl stop agent-runtime
   # 如果是前台进程：Ctrl-C，并确认进程已退出
   pgrep -af agent-runtime || true
   ```

3. 备份数据目录（SQLite、WAL、API token 和配置）：

   ```bash
   cp -a ~/.agent-runtime ~/.agent-runtime.backup-before-0.8.0
   cp -a config.json config.json.backup-before-0.8.0
   ```

   也可以在停服后用 SQLite 在线备份命令生成单文件快照：

   ```bash
   sqlite3 ~/.agent-runtime/agent.db ".backup 'agent-backup-before-0.8.0.db'"
   ```

4. 记录旧二进制的路径或副本，回滚时需要：

   ```bash
   cp ./agent-runtime ./agent-runtime-before-0.8.0
   ```

## 2. 安装 0.8.0

1. 下载对应的归档并校验：

   ```bash
   sha256sum -c SHA256SUMS --ignore-missing
   tar -xzf agent-runtime_0.8.0_linux_amd64.tar.gz
   ```

   Windows 归档内是可执行文件 `agent-runtime.exe`；Android/Termux 使用
   `linux_arm64` 归档，详见 [`PLATFORMS.md`](./PLATFORMS.md)。

2. 验证构建元数据：

   ```bash
   ./agent-runtime version
   # 0.8.0 (<commit>) built <UTC timestamp>
   ./agent-runtime doctor
   ```

3. 启动新版本：

   ```bash
   ./agent-runtime serve --config config.json
   ```

   启动时会自动执行 `0003_idempotency_state.sql`；从 0.6.x 直接升级时先执行
   `0002_client_quota.sql`。迁移在 `BEGIN IMMEDIATE` 事务中完成，重复启动是幂等的。

4. 验证 schema 与版本：

   ```bash
   TOKEN=$(head -n1 ~/.agent-runtime/api-token)
   curl -fsS -H "Authorization: Bearer $TOKEN" \
     http://127.0.0.1:7419/v1/version
   ```

   期望 `version` 为 `0.8.0`，`schema_version` 为 `3`。

5. 验证旧数据：用 `agent-runtime replay` 或 API 读取一个旧会话。从 0.6 升级的
   会话 `client_id` 为 `default`，状态、消息与审计链保持可读，审计哈希链校验
   应为 `ok: true`：

   ```bash
   curl -fsS -H "Authorization: Bearer $TOKEN" \
     http://127.0.0.1:7419/v1/audit/verify
   ```

## 3. 幂等状态迁移（0.8.0）

`0003_idempotency_state.sql` 只新增一列：

```sql
ALTER TABLE idempotency_keys ADD COLUMN state TEXT NOT NULL DEFAULT 'complete';
```

- 升级前的幂等记录都是已完成的响应，因此默认值 `complete` 可以直接回放，不需要
  数据重写。
- 新请求会先写入 `pending` 预留，handler 完成后改为 `complete`；同 key 同 body 的
  并发请求等待并复用首个响应，同 key 不同 body 返回 `409 idempotency_conflict`。
- 若进程在 handler 执行中崩溃，`pending` 预留会保留到 24 小时 TTL 过期；立即重试
  请换一个新的 `Idempotency-Key`，或等待过期后再复用旧 key。
- 回滚到 0.7 时，旧代码不读取 `state` 列，通常可以直接运行，但推荐使用第 6 节的
  快照恢复。

## 4. Token 文件迁移

0.6 的单行 token 文件可以直接使用，第一行裸 token 代表 `default` 客户端：

```text
<legacy-token>
```

需要多客户端时，用 CLI 追加命名 token（不会重启服务）：

```bash
agent-runtime token add -client nexus
agent-runtime token list          # 只显示 client_id 与指纹，从不打印明文
```

滚动轮换推荐保留一个重叠窗口，让客户端有时间切换：

```bash
agent-runtime token rotate -client nexus -keep 2   # 新 token 与旧 token 同时有效
agent-runtime token rotate -client nexus -keep 1   # 客户端切换完成后淘汰旧 token
```

注意：

- 文件必须是 `0600` 的普通文件；权限过宽、符号链接、空文件、重复 token 或非法
  `client_id` 会让服务**失败关闭**（所有请求 401）。
- 修改文件后无需重启；服务按 mtime/size 热加载。
- 如果多客户端文件的第一行不是裸 token，`cat api-token` 将不再等于单个 token；
  脚本应使用 `head -n1` 或 `token list` 读取 `default` 客户端。

## 5. 配额配置

0.7.0 引入、0.8.0 继续支持的两个可选限制，默认值分别为 4 和 16：

```json
{
  "limits": {
    "max_concurrent_sessions_per_client": 4,
    "max_concurrent_requests_per_client": 16
  }
}
```

- `max_concurrent_requests_per_client`：单客户端 in-flight HTTP 请求上限（含 SSE）。
  超出返回 `429 client_quota_exceeded`，带 `Retry-After: 1` 与
  `X-Client-Limit`。设为 `0` 表示禁用该限制。
- `max_concurrent_sessions_per_client`：单客户端同时运行的会话 worker 上限。超出
  的 turn 留在 SQLite 队列，worker 释放后自动继续。设为 `0` 表示禁用。

升级后如果上层编排器会并发打开很多 SSE 连接，请把每客户端请求配额调到大于
预期并发数，或把 SSE 分配给不同客户端。

## 6. 回滚

### 6.1 推荐：恢复快照 + 旧二进制

```bash
# 停止当前 0.8.0 进程（Ctrl-C、systemctl 或你的进程管理器）
rm -rf ~/.agent-runtime
cp -a ~/.agent-runtime.backup-before-0.8.0 ~/.agent-runtime

cp config.json.backup-before-0.8.0 config.json
./agent-runtime-before-0.8.0 serve --config config.json
```

启动后验证：

```bash
./agent-runtime-before-0.8.0 version
curl -fsS -H "Authorization: Bearer $(head -n1 ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/version
```

### 6.2 仅回退二进制

`0003_idempotency_state.sql` 只新增带默认值的列，0.7 代码不引用 `state` 时通常可以
直接运行（旧代码读到的是 `complete` 语义）。但这属于**尽力兼容**，不是受支持的
回滚路径：0.8 写入的 pending 行、审计和 schema 版本可能超出 0.7 的预期。生产环境
请使用 6.1 的快照恢复。

### 6.3 回滚后检查

1. `agent-runtime doctor` 通过；
2. 版本号回到 0.7.x，`schema_version` 可用 `GET /v1/version` 核对；
3. 能读取至少一个旧会话与审计链；
4. 旧 token（`head -n1 api-token`）可正常鉴权；
5. 观察一轮真实 turn，确认 provider 与工作区路径正常。

## 7. 升级验收清单

- [ ] 备份目录存在且可读
- [ ] `sha256sum -c SHA256SUMS` 通过
- [ ] `agent-runtime version` 为 `0.8.0`
- [ ] `GET /v1/version` 返回 `schema_version: 3`
- [ ] 旧会话可读，从 0.6 升级的会话 `client_id` 为 `default`
- [ ] `GET /v1/audit/verify` 返回 `ok: true`
- [ ] 新客户端 token 可用，旧 token 仍可用（轮换重叠期）
- [ ] `make release-demo` 或 `examples/release-demo/run.sh --check` 通过
- [ ] 回滚快照与旧二进制已保留到观察期结束
