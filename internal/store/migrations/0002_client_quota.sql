-- P7: attribute sessions to the API client that created them so the engine can
-- enforce per-client concurrency quotas. Existing rows belong to the default
-- local client.
ALTER TABLE sessions ADD COLUMN client_id TEXT NOT NULL DEFAULT 'default';

CREATE INDEX IF NOT EXISTS idx_sessions_client_status
    ON sessions(client_id, status);
