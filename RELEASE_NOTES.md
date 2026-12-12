# agent-runtime v0.7.0 — GA Release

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
