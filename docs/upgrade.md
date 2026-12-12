# 升级与回滚（v0.7.0）

本文给出从 0.6.x 升级到 0.7.0、以及升级失败时回滚的完整步骤。0.7.0 的数据库变更
只有一条**增量迁移**（`0002_client_quota.sql`：给 `sessions` 增加 `client_id` 列
与索引），但生产升级仍应先备份、再验证、最后切换流量。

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
   cp -a ~/.agent-runtime ~/.agent-runtime.backup-0.6.0
   cp -a config.json config.json.backup-0.6.0
   ```

   也可以在停服后用 SQLite 在线备份命令生成单文件快照：

   ```bash
   sqlite3 ~/.agent-runtime/agent.db ".backup 'agent-backup-0.6.0.db'"
   ```

4. 记录旧二进制的路径或副本，回滚时需要：

   ```bash
   cp ./agent-runtime ./agent-runtime-0.6.0
   ```

## 2. 安装 0.7.0

1. 下载对应的归档并校验：

   ```bash
   sha256sum -c SHA256SUMS --ignore-missing
   tar -xzf agent-runtime_0.7.0_linux_amd64.tar.gz
   ```

2. 验证构建元数据：

   ```bash
   ./agent-runtime version
   # 0.7.0 (<commit>) built <UTC timestamp>
   ./agent-runtime doctor
   ```

3. 启动新版本：

   ```bash
   ./agent-runtime serve --config config.json
   ```

   启动时会自动执行 `0002_client_quota.sql`。迁移在 `BEGIN IMMEDIATE`
   事务中完成，重复启动是幂等的。

4. 验证 schema 与版本：

   ```bash
   TOKEN=$(head -n1 ~/.agent-runtime/api-token)
   curl -fsS -H "Authorization: Bearer $TOKEN" \
     http://127.0.0.1:7419/v1/version
   ```

   期望 `version` 为 `0.7.0`，`schema_version` 为 `2`。

5. 验证旧数据：用 `agent-runtime replay` 或 API 读取一个 0.6 时代的会话。迁移后
   这些会话的 `client_id` 为 `default`，状态、消息与审计链保持可读，审计哈希链
   校验应为 `ok: true`：

   ```bash
   curl -fsS -H "Authorization: Bearer $TOKEN" \
     http://127.0.0.1:7419/v1/audit/verify
   ```

## 3. Token 文件迁移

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

## 4. 配额配置

0.7.0 新增两个可选限制，默认值分别为 4 和 16：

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

## 5. 回滚

### 5.1 推荐：恢复快照 + 旧二进制

```bash
# 停止当前 0.7.0 进程（Ctrl-C、systemctl 或你的进程管理器）
rm -rf ~/.agent-runtime
cp -a ~/.agent-runtime.backup-0.6.0 ~/.agent-runtime

cp config.json.backup-0.6.0 config.json
./agent-runtime-0.6.0 serve --config config.json
```

启动后验证：

```bash
./agent-runtime-0.6.0 version
curl -fsS -H "Authorization: Bearer $(head -n1 ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/version
```

### 5.2 仅回退二进制

`0002_client_quota.sql` 只新增列和索引，旧版本 SELECT/INSERT 不引用该列时通常可以
直接运行（旧写入会使用列的默认值 `default`）。但这属于**尽力兼容**，不是受支持的
回滚路径：0.7 写入的会话、审计和 token 文件布局可能超出 0.6 的预期。生产环境请使用
5.1 的快照恢复。

### 5.3 回滚后检查

1. `agent-runtime doctor` 通过；
2. 版本号回到 0.6.x，`schema_version` 可用 `GET /v1/version` 核对；
3. 能读取至少一个旧会话与审计链；
4. 旧 token（`head -n1 api-token`）可正常鉴权；
5. 观察一轮真实 turn，确认 provider 与工作区路径正常。

## 6. 升级验收清单

- [ ] 备份目录存在且可读
- [ ] `sha256sum -c SHA256SUMS` 通过
- [ ] `agent-runtime version` 为 `0.7.0`
- [ ] `GET /v1/version` 返回 `schema_version: 2`
- [ ] 旧会话可读，`client_id` 为 `default`
- [ ] `GET /v1/audit/verify` 返回 `ok: true`
- [ ] 新客户端 token 可用，旧 token 仍可用（轮换重叠期）
- [ ] `make release-demo` 或 `examples/release-demo/run.sh --check` 通过
- [ ] 回滚快照与旧二进制已保留到观察期结束
