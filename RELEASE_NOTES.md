# agent-runtime v0.8.0 — Cross-Platform Release

**Release date:** 2026-12-12
**Tag:** `v0.8.0`
**Base:** `main` with W-40, P14 and P17 merged
**Schema version:** 3

This release closes out the W-40 cross-platform work together with the P14
observability and P17 idempotency changes. agent-runtime now ships a documented
Linux/Windows/Android support matrix, request-scoped trace correlation, and
cross-process-safe idempotency on top of the v0.7.0 GA service surface.

## Highlights

### Windows and Android support (W-40)

- Windows runs the same single binary with no cgo: `CGO_ENABLED=0` builds for
  `windows/amd64` and `windows/arm64`, plus `android/arm64` for NDK/gomobile
  embedding and `linux/arm64` for Termux.
- The Windows process sandbox uses a Job Object for process-tree containment,
  memory, CPU and active-process limits. Commands run under a
  `CreateRestrictedToken(DISABLE_MAX_PRIVILEGE)` token and are assigned to the
  Job while suspended, so children cannot escape before containment.
- `agent-runtime service install|uninstall|start|stop|status|run` manages the
  binary through the Windows SCM; `scripts/install-windows-service.ps1` wraps
  the equivalent `sc.exe` flow.
- Windows-aware PATH/PATHEXT resolution, `USERPROFILE`/`TEMP`/`TMP` isolation,
  case-insensitive path and environment comparisons, and a `file:///C:/...`
  SQLite DSN.
- Android is delivered as the `linux/arm64` archive for Termux. The
  `GOOS=android GOARCH=arm64` build is compiled in CI for the gomobile draft;
  no NDK or cgo is required by the core.
- The support matrix, install paths, platform differences and smoke checks are
  documented in [`docs/PLATFORMS.md`](docs/PLATFORMS.md) and
  [`docs/android.md`](docs/android.md).

### Request traces (P14)

- Every HTTP request emits an `api.request` tracekit span; responses carry
  `X-Trace-Id` and API audit records include `detail.trace_id`.
- Recovered panics emit `api.panic`, and cancellation emits `engine.cancel` with
  cancelled/running/queued counts.
- An end-to-end trace integration test covers session creation, a tool error,
  cancellation and a 404 through the real HTTP API/engine/tool stack.

### Idempotency (P17)

- Concurrent identical requests are coalesced by an in-process singleflight
  keyed by key + method + path + body hash.
- A SQLite `pending` reservation in `idempotency_keys` is the cross-process
  correctness point: only one handler executes, followers wait and replay the
  winner's response, and a different body for the same key returns
  `409 idempotency_conflict`.
- The change replaces the P12 per-key lock and improves same-key P50 latency at
  8/32/64 concurrency (see [`docs/benchmarks.md`](docs/benchmarks.md) §8.1).

## Compatibility and breaking changes

There are **no intentional API breaking changes**. Behavior changes worth
noting:

- The SQLite schema advances from 2 to 3 via the additive
  `0003_idempotency_state.sql` migration (`idempotency_keys.state`). Existing
  rows default to `complete`.
- Same-key concurrent requests may be answered by a follower replaying the
  winner's response; the response envelope is unchanged.
- Windows has no `MaxOpenFiles` / `MaxFileBytes` Job Object equivalent; rely on
  a narrow `command_allowlist` or container isolation when those limits matter.
- Android Termux inherits Linux rlimit/Landlock behavior only when the kernel
  and Termux permissions allow it; `landlock=auto` degrades automatically.

## Upgrade

The full procedure, including backup and verification steps, is in
[`docs/upgrade.md`](docs/upgrade.md). Short version from 0.7.x:

```bash
# 1. stop the old process and back up the data directory
cp -a ~/.agent-runtime ~/.agent-runtime.backup-0.7.0

# 2. unpack the new archive and verify it
sha256sum -c SHA256SUMS --ignore-missing
./agent-runtime version        # 0.8.0
./agent-runtime doctor

# 3. start the new server; 0003_idempotency_state.sql runs automatically
./agent-runtime serve --config config.json

# 4. verify version and schema
curl -H "Authorization: Bearer $(head -n1 ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/version
# version=0.8.0, schema_version=3
```

Upgrading directly from 0.6.x also applies `0002_client_quota.sql`; existing
sessions are attributed to the `default` client.

## Rollback

If 0.8.0 does not pass your environment checks, stop the process and restore the
pre-upgrade snapshot together with the previous binary:

```bash
# stop the running server (Ctrl-C, systemd, SCM or your process supervisor)
rm -rf ~/.agent-runtime
cp -a ~/.agent-runtime.backup-0.7.0 ~/.agent-runtime
./agent-runtime-0.7.0 serve --config config.json
```

The 0.8 migration is additive, so an older binary can usually read a schema-3
database, but restoring the snapshot is the supported rollback path.

## Verification

Run on the release commit:

```bash
make check            # gofmt + go vet + go test ./...
make contract         # AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./...
make cross            # windows/amd64, windows/arm64, android/arm64, linux/arm64
make quickstart       # clean data_dir install path
make acceptance       # serve -> API -> SSE reconnect -> audit
make release-demo     # reproducible demo; --check diffs expected output
make release          # cross-platform archives + SHA256SUMS + release.json
```

Expected release demo result:

```text
RESULT: PASS (18 checks)
```

## Known limitations

- Loopback-only by default; remote exposure requires `--allow-remote` plus an
  external TLS terminator or tunnel.
- The vault/credential-proxy packages exist but are not wired into `serve` yet.
- `limits.max_turns_per_session` is parsed but not enforced.
- `run_command` remains opt-in through the sandbox command allowlist.
- gomobile bindings are still a draft; Android delivery is the Termux binary.
- A pending idempotency reservation left by a crashed process blocks retries for
  that key until its 24-hour TTL expires; reuse a new key if immediate retry is
  required.

## Artifacts

`make release` produces `dist/agent-runtime_0.8.0_<os>_<arch>.tar.gz`,
`dist/SHA256SUMS` and `dist/release.json`. Each archive contains the binary,
`README.md`, `CHANGELOG.md`, `VERSION`, `config.example.json`, this file and the
`docs/` directory. Android/Termux uses the `linux/arm64` archive; the
`android/arm64` target is built and test-compiled in CI but is not shipped as a
standalone archive.

---

# agent-runtime v0.7.0 — GA Release (archive)

**Release date:** 2026-12-12
**Tag:** `v0.7.0`
**Base:** latest `main` with P7 GA hardening merged
**Schema version:** 2

This is the first GA release of agent-runtime. It turns the single-binary
personal agent execution engine into a multi-client, quota-aware service that can
be operated safely by scripts and orchestrators, and it packages the release with
a one-command reproducible demo.

## Highlights

### Multi-client authentication and token rotation

- `api-token` now accepts both the legacy bare token (the `default` client) and
  `client_id:token` lines for multiple, independently authenticated clients.
- The file is re-read on every request, so adding, rotating or removing tokens
  does not require a restart.
- Invalid formats, duplicate tokens, symlinks and overly permissive file modes
  fail closed: every request is rejected until the file is fixed.
- `agent-runtime token list|add|rotate|remove` manages credentials. Rotations
  keep an overlap window (`-keep`) so clients can switch without downtime.
- Session and audit records carry the server-derived `client_id`; request bodies
  cannot spoof it.

### Per-client quotas

- `limits.max_concurrent_requests_per_client` bounds in-flight HTTP requests
  (including SSE). Excess requests receive `429 client_quota_exceeded` with
  `Retry-After` and `X-Client-Limit`.
- `limits.max_concurrent_sessions_per_client` bounds concurrently running
  session workers per client. Excess turns stay queued in SQLite and resume when
  a slot frees, instead of being dropped.
- Global limits still apply; one client can no longer consume the whole process.

### SSE resume boundaries

- `Last-Event-ID` / `?after_event_id=` replay works inside the retained event
  window without gaps or duplicates.
- IDs ahead of the current process, unknown sessions and expired windows are
  reported as truncated (`X-SSE-Replay-Truncated: true`) so clients fall back to
  `GET /messages?after_seq=` instead of hanging.
- Negative or malformed IDs return `400 invalid_request`.
- Replay and live subscription are registered under one hub lock, so events
  published during a reconnect are not lost.

### Release engineering and verification

- `VERSION` is `0.7.0`; `CHANGELOG.md` follows Keep a Changelog.
- `make check`, `make quickstart`, `make acceptance` and `make release` are the
  release gate.
- A new reproducible demo (`make release-demo`) exercises build metadata,
  multi-client tokens, token rotation, an end-to-end turn over HTTP/SSE, a
  quota rejection, SQLite persistence, and audit-chain verification. Its
  human-readable output is compared against
  [`examples/release-demo/expected-output.txt`](examples/release-demo/expected-output.txt).
- `docs/ga-checklist.md` records the GA acceptance checklist.

## Compatibility and breaking changes

There are **no intentional breaking API changes**. Behavior changes worth
noting:

- `429 client_quota_exceeded` is a new response for clients that exceed their
  per-client request quota.
- `GET /v1/sessions` and session creation responses now include `client_id`.
- Requests without a recognized client identity were already impossible; a
  legacy single-token file maps to the `default` client.
- Upgrading an existing 0.6 data directory applies one additive migration
  (`0002_client_quota.sql`). Existing sessions are attributed to `default`.
- SSE clients that previously ignored `id:` fields should now use
  `Last-Event-ID` or `messages?after_seq=` for resume.

## Upgrade

The full procedure, including backup and verification steps, is in
[`docs/upgrade.md`](docs/upgrade.md). Short version:

```bash
# 1. stop the old process and back up the data directory
cp -a ~/.agent-runtime ~/.agent-runtime.backup-0.6.0

# 2. unpack the new archive and verify it
sha256sum -c SHA256SUMS --ignore-missing
./agent-runtime version        # 0.7.0
./agent-runtime doctor

# 3. start the new server; the additive migration runs automatically
./agent-runtime serve --config config.json

# 4. verify schema and existing data
curl -H "Authorization: Bearer $(head -n1 ~/.agent-runtime/api-token)" \
  http://127.0.0.1:7419/v1/version
```

After upgrading, add named clients and rotate tokens as needed:

```bash
agent-runtime token add -client nexus
agent-runtime token rotate -client nexus -keep 2
agent-runtime token list
```

## Rollback

If 0.7.0 does not pass your environment checks, stop the process and restore the
pre-upgrade snapshot together with the previous binary:

```bash
# stop the running server (Ctrl-C, systemd, or your process supervisor)
rm -rf ~/.agent-runtime
cp -a ~/.agent-runtime.backup-0.6.0 ~/.agent-runtime
./agent-runtime-0.6.0 serve --config config.json
```

The 0.7 migration is additive, so running an older binary on a schema-2 database
usually works, but restoring the snapshot is the supported rollback path. See
[`docs/upgrade.md`](docs/upgrade.md) for details and verification commands.

## Verification

Run on the release commit:

```bash
make check            # gofmt + go vet + go test ./...
make contract         # AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./...
make quickstart       # clean data_dir install path
make acceptance       # serve -> API -> SSE reconnect -> audit
make release-demo     # reproducible v0.7.0 demo; --check diffs expected output
make release          # cross-platform archives + SHA256SUMS + release.json
```

Expected release demo result:

```text
RESULT: PASS (18 checks)
```

## Known limitations

- Loopback-only by default; remote exposure requires `--allow-remote` plus an
  external TLS terminator or tunnel.
- The vault/credential-proxy packages exist but are not wired into `serve` yet.
- `limits.max_turns_per_session` is parsed but not enforced.
- `run_command` remains opt-in through the sandbox command allowlist.

## Artifacts

`make release` produces `dist/agent-runtime_0.7.0_<os>_<arch>.tar.gz`,
`dist/SHA256SUMS` and `dist/release.json`. Each archive contains the binary,
`README.md`, `CHANGELOG.md`, `VERSION`, `config.example.json`, this file and the
`docs/` directory.
