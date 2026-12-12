-- P17: reserve an idempotency key before running the handler, then fill in the
-- first response when it completes. Existing rows are completed responses.
ALTER TABLE idempotency_keys ADD COLUMN state TEXT NOT NULL DEFAULT 'complete';
