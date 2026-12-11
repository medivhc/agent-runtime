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
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id     TEXT NOT NULL UNIQUE,
    ts           TEXT NOT NULL,
    session_id   TEXT,
    turn_id      TEXT,
    tool_call_id TEXT,
    actor        TEXT NOT NULL,
    action       TEXT NOT NULL,
    outcome      TEXT NOT NULL CHECK (outcome IN ('ok','denied','error','cancelled')),
    target       TEXT NOT NULL DEFAULT '',
    detail_json  TEXT NOT NULL DEFAULT '{}',
    prev_hash    TEXT NOT NULL,
    hash         TEXT NOT NULL UNIQUE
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
