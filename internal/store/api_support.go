package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// AuditEventRow is the persisted form of one hash-chained audit event.
type AuditEventRow struct {
	Seq        int64
	EventID    string
	TS         string
	SessionID  string
	TurnID     string
	ToolCallID string
	Actor      string
	Action     string
	Outcome    string
	Target     string
	DetailJSON string
	PrevHash   string
	Hash       string
}

// IdempotencyRow is a persisted POST response keyed by Idempotency-Key.
//
// State is "pending" while the first caller is running the handler and
// "complete" once ResponseCode/ResponseBody have been filled in. A pending row
// is a storage-level reservation: its primary key prevents another caller
// (including one in another process) from running the same side effect.
type IdempotencyRow struct {
	Key          string
	Method       string
	Path         string
	RequestHash  string
	ResponseCode int
	ResponseBody string
	CreatedAt    string
	ExpiresAt    string
	State        string
}

// Idempotency states persisted in idempotency_keys.state.
const (
	IdempotencyPending  = "pending"
	IdempotencyComplete = "complete"
)

// UsageRow is the aggregate provider usage for one session.
type UsageRow struct {
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	ReasoningTokens  int64
	CostUSD          float64
}

// ListTurns returns turns after afterSeq ordered by seq. A non-positive limit
// means no limit.
func (s *Store) ListTurns(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]TurnRow, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, seq, status, input_text, finish_reason,
		       error_code, error_message, queued_at, started_at, finished_at
		FROM turns
		WHERE session_id = ? AND seq > ?
		ORDER BY seq
		LIMIT ?`, sessionID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list turns: %w", err)
	}
	defer rows.Close()

	var out []TurnRow
	for rows.Next() {
		row, err := scanTurnRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan turn: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate turns: %w", err)
	}
	return out, nil
}

func scanTurnRow(scanner interface{ Scan(...any) error }) (TurnRow, error) {
	var (
		t          TurnRow
		finish     sql.NullString
		code       sql.NullString
		message    sql.NullString
		startedAt  sql.NullString
		finishedAt sql.NullString
	)
	err := scanner.Scan(
		&t.ID, &t.SessionID, &t.Seq, &t.Status, &t.Input, &finish,
		&code, &message, &t.QueuedAt, &startedAt, &finishedAt,
	)
	if err != nil {
		return TurnRow{}, err
	}
	if finish.Valid {
		v := finish.String
		t.FinishReason = &v
	}
	if code.Valid {
		v := code.String
		t.ErrorCode = &v
	}
	if message.Valid {
		v := message.String
		t.ErrorMessage = &v
	}
	if startedAt.Valid {
		v := startedAt.String
		t.StartedAt = &v
	}
	if finishedAt.Valid {
		v := finishedAt.String
		t.FinishedAt = &v
	}
	return t, nil
}

// QueuePosition returns the zero-based position of a queued turn among the
// queued turns of its session (ordered by seq).
func (s *Store) QueuePosition(ctx context.Context, sessionID, turnID string) (int, error) {
	var before int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM turns q
		WHERE q.session_id = ?
		  AND q.status = 'queued'
		  AND q.seq < (SELECT seq FROM turns WHERE id = ?)`,
		sessionID, turnID).Scan(&before)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("store: queue position: %w", err)
	}
	return before, nil
}

// SessionUsage aggregates provider_calls usage for one session.
func (s *Store) SessionUsage(ctx context.Context, sessionID string) (UsageRow, error) {
	var u UsageRow
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(prompt_tokens), 0),
		       COALESCE(SUM(completion_tokens), 0),
		       COALESCE(SUM(cached_tokens), 0),
		       COALESCE(SUM(reasoning_tokens), 0),
		       COALESCE(SUM(cost_usd), 0)
		FROM provider_calls
		WHERE session_id = ?`, sessionID).Scan(
		&u.PromptTokens, &u.CompletionTokens, &u.CachedTokens, &u.ReasoningTokens, &u.CostUSD,
	)
	if err != nil {
		return UsageRow{}, fmt.Errorf("store: session usage: %w", err)
	}
	tracing.Event(ctx, tracing.LevelDebug, "store.usage",
		tracing.Str("session", sessionID),
		tracing.Int("prompt_tokens", int64(u.PromptTokens)),
		tracing.Int("completion_tokens", int64(u.CompletionTokens)),
		tracing.Int("cached_tokens", int64(u.CachedTokens)),
		tracing.Int("reasoning_tokens", int64(u.ReasoningTokens)),
		tracing.Str("cost_usd", strconv.FormatFloat(u.CostUSD, 'f', 6, 64)),
	)
	return u, nil
}

// AppendAuditEvent inserts one audit row. Callers are responsible for the
// hash chain and redaction (see internal/audit).
func (s *Store) AppendAuditEvent(ctx context.Context, r AuditEventRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_events (
			event_id, ts, session_id, turn_id, tool_call_id,
			actor, action, outcome, target, detail_json, prev_hash, hash
		) VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?)`,
		r.EventID, r.TS, r.SessionID, r.TurnID, r.ToolCallID,
		r.Actor, r.Action, r.Outcome, r.Target, r.DetailJSON, r.PrevHash, r.Hash,
	)
	if err != nil {
		return fmt.Errorf("store: append audit event: %w", err)
	}
	return nil
}

// LastAuditEvent returns the newest audit row.
func (s *Store) LastAuditEvent(ctx context.Context) (AuditEventRow, error) {
	row, err := scanAuditRow(s.db.QueryRowContext(ctx, `
		SELECT seq, event_id, ts, COALESCE(session_id, ''), COALESCE(turn_id, ''),
		       COALESCE(tool_call_id, ''), actor, action, outcome, target,
		       detail_json, prev_hash, hash
		FROM audit_events ORDER BY seq DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return AuditEventRow{}, ErrNotFound
	}
	return row, err
}

// ListAuditEvents lists audit events after afterSeq, optionally for a session.
func (s *Store) ListAuditEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]AuditEventRow, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, event_id, ts, COALESCE(session_id, ''), COALESCE(turn_id, ''),
		       COALESCE(tool_call_id, ''), actor, action, outcome, target,
		       detail_json, prev_hash, hash
		FROM audit_events
		WHERE seq > ? AND (? = '' OR session_id = ?)
		ORDER BY seq
		LIMIT ?`, afterSeq, sessionID, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit events: %w", err)
	}
	defer rows.Close()
	return collectAuditRows(rows)
}

// AllAuditEvents returns the full chain in seq order for verification.
func (s *Store) AllAuditEvents(ctx context.Context) ([]AuditEventRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, event_id, ts, COALESCE(session_id, ''), COALESCE(turn_id, ''),
		       COALESCE(tool_call_id, ''), actor, action, outcome, target,
		       detail_json, prev_hash, hash
		FROM audit_events ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("store: all audit events: %w", err)
	}
	defer rows.Close()
	return collectAuditRows(rows)
}

func collectAuditRows(rows *sql.Rows) ([]AuditEventRow, error) {
	var out []AuditEventRow
	for rows.Next() {
		row, err := scanAuditRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan audit event: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate audit events: %w", err)
	}
	return out, nil
}

func scanAuditRow(scanner interface{ Scan(...any) error }) (AuditEventRow, error) {
	var r AuditEventRow
	err := scanner.Scan(
		&r.Seq, &r.EventID, &r.TS, &r.SessionID, &r.TurnID, &r.ToolCallID,
		&r.Actor, &r.Action, &r.Outcome, &r.Target, &r.DetailJSON, &r.PrevHash, &r.Hash,
	)
	return r, err
}

// GetIdempotency loads one idempotency record.
func (s *Store) GetIdempotency(ctx context.Context, key string) (IdempotencyRow, error) {
	var r IdempotencyRow
	err := s.db.QueryRowContext(ctx, `
		SELECT key, method, path, request_hash, response_code, response_body, created_at, expires_at, state
		FROM idempotency_keys WHERE key = ?`, key).Scan(
		&r.Key, &r.Method, &r.Path, &r.RequestHash, &r.ResponseCode, &r.ResponseBody, &r.CreatedAt, &r.ExpiresAt, &r.State,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return IdempotencyRow{}, ErrNotFound
	}
	if err != nil {
		return IdempotencyRow{}, fmt.Errorf("store: get idempotency key: %w", err)
	}
	return r, nil
}

// ReserveIdempotency atomically claims an unused or expired key and inserts a
// pending row. It reports whether this caller won the reservation.
//
// The INSERT ... ON CONFLICT DO UPDATE ... WHERE form makes expiration and
// reservation one statement, so two processes that both observed an expired
// row cannot delete each other's fresh reservation. An unexpired pending or
// complete row is left untouched and the caller must read it and wait or
// replay.
func (s *Store) ReserveIdempotency(ctx context.Context, r IdempotencyRow) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO idempotency_keys (
			key, method, path, request_hash, response_code, response_body, created_at, expires_at, state
		) VALUES (?, ?, ?, ?, 0, '', ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			method = excluded.method,
			path = excluded.path,
			request_hash = excluded.request_hash,
			response_code = 0,
			response_body = '',
			created_at = excluded.created_at,
			expires_at = excluded.expires_at,
			state = excluded.state
		WHERE idempotency_keys.expires_at <= excluded.created_at`,
		r.Key, r.Method, r.Path, r.RequestHash, r.CreatedAt, r.ExpiresAt, IdempotencyPending,
	)
	if err != nil {
		return false, fmt.Errorf("store: reserve idempotency key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// CompleteIdempotency fills in the first response for a reservation owned by
// this caller. It reports false if the reservation is gone or was replaced.
func (s *Store) CompleteIdempotency(ctx context.Context, r IdempotencyRow) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE idempotency_keys
		SET response_code = ?, response_body = ?, state = ?
		WHERE key = ? AND state = ? AND request_hash = ? AND created_at = ?`,
		r.ResponseCode, r.ResponseBody, IdempotencyComplete,
		r.Key, IdempotencyPending, r.RequestHash, r.CreatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("store: complete idempotency key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ReleaseIdempotency removes a pending reservation whose handler failed. It
// only deletes the caller's own reservation so a newer one is never removed.
func (s *Store) ReleaseIdempotency(ctx context.Context, r IdempotencyRow) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM idempotency_keys
		WHERE key = ? AND state = ? AND request_hash = ? AND created_at = ?`,
		r.Key, IdempotencyPending, r.RequestHash, r.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("store: release idempotency key: %w", err)
	}
	return nil
}

// DeleteIdempotency removes an expired record.
func (s *Store) DeleteIdempotency(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("store: delete idempotency key: %w", err)
	}
	return nil
}

// SchemaVersion returns the highest applied migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: schema version: %w", err)
	}
	return v, nil
}
