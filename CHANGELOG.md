# Changelog

All notable changes to agent-runtime are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[semantic versioning](https://semver.org/). Release metadata (version, commit,
build date) is injected at link time; see [`docs/release.md`](docs/release.md).

## [0.6.0] - 2026-12-12

### Added

- Release engineering: `VERSION`, this changelog, build metadata via
  `internal/buildinfo`, `make release`, and cross-platform archives with
  SHA-256 checksums plus a `release.json` manifest.
- `agent-runtime version` prints version, commit and build date; `GET
  /v1/version` exposes the same build metadata alongside the SQLite schema
  version.
- Reliability regression suite covering crash recovery (including idempotent
  recovery and resuming on a recovered session), multi-session concurrency
  backpressure, and SSE reconnect after a broken stream.
- One-click acceptance script (`examples/acceptance/run.sh`) that exercises
  `serve -> API -> SSE -> audit` against the real binary and writes a JSON +
  Markdown acceptance report.
- `scripts/quickstart.sh` and `make quickstart` verify the README install path
  with a temporary data directory.

### Changed

- SSE streams now carry monotonic `id:` fields. A reconnect can send
  `Last-Event-ID` (or `?after_event_id=`) to replay the retained event window
  (256 events per session); clients should still use
  `GET /messages?after_seq=` when the replay window is truncated.
- `GET /v1/version` also returns `build_date`.

### Fixed

- SSE subscribers no longer miss events published between reconnect and
  subscription: replay and registration happen under one hub lock.
- Replayed events keep their original IDs, so clients can resume without gaps
  or duplicates inside the retention window.

## [0.5.0] - 2026-12-11

### Added

- Process-level tool sandbox and `run_command` with argv allowlists, workspace
  path constraints, process-group timeout handling, rlimits and Landlock on
  Linux (`docs/sandbox.md`).
- Product CLI: `run`, `replay`, `doctor`, plus configuration/env reference
  (`docs/config.md`).

## [0.4.0] - 2026-12-11

### Added

- Streaming turn loop, cancellation propagation into provider requests, partial
  assistant persistence, and SSE turn/tool events (`docs/streaming.md`).
- Provider retries, usage accounting and normalized provider errors.

## [0.3.0] - 2026-12-11

### Added

- Crash recovery transaction, queued-turn replay, multi-session concurrency
  backpressure, and recovery audit events (`docs/recovery.md`).
- End-to-end integration coverage for the tool loop and audit chain
  (`docs/e2e.md`).

## [0.2.0] - 2026-12-11

### Added

- HTTP API contract, bearer-token auth, idempotency, unified error envelopes,
  hash-chained audit log, and SQLite/session persistence.

## [0.1.0] - 2026-12-11

### Added

- Initial Go skeleton, design review and project conventions.
