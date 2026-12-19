package store

import (
	"context"
	"database/sql"
	"fmt"
)

// GCSessionCandidate is a session that has no active work and has not been
// updated since the retention cutoff. Only idle/terminal sessions qualify;
// running or paused sessions and sessions with queued/running turns are never
// touched.
type GCSessionCandidate struct {
	ID        string
	Status    string
	UpdatedAt string
}

// SessionDataCounts summarizes the session-owned rows cascaded by a purge.
// Audit events and credential lease metadata are intentionally not counted:
// they are compliance records that survive session deletion.
type SessionDataCounts struct {
	Turns         int
	Messages      int
	ToolCalls     int
	SandboxRuns   int
	ProviderCalls int
}

const gcEligibleSessionWhere = `
	s.id = ?
	AND s.status IN ('idle', 'completed', 'failed', 'cancelled')
	AND s.updated_at <= ?
	AND NOT EXISTS (
		SELECT 1 FROM turns t
		WHERE t.session_id = s.id AND t.status IN ('queued', 'running')
	)`

// ListGCSessions returns sessions eligible for retention cleanup at cutoff
// (canonical store timestamp), ordered oldest first then by id.
func (s *Store) ListGCSessions(ctx context.Context, cutoff string) ([]GCSessionCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.status, s.updated_at
		FROM sessions s
		WHERE s.status IN ('idle', 'completed', 'failed', 'cancelled')
		  AND s.updated_at <= ?
		  AND NOT EXISTS (
		      SELECT 1 FROM turns t
		      WHERE t.session_id = s.id AND t.status IN ('queued', 'running')
		  )
		ORDER BY s.updated_at, s.id`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("store: list gc sessions: %w", err)
	}
	defer rows.Close()

	var out []GCSessionCandidate
	for rows.Next() {
		var c GCSessionCandidate
		if err := rows.Scan(&c.ID, &c.Status, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan gc session: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate gc sessions: %w", err)
	}
	return out, nil
}

type singleRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func countSessionData(ctx context.Context, q singleRowQuerier, sessionID string) (SessionDataCounts, error) {
	var c SessionDataCounts
	counts := []struct {
		query string
		dst   *int
	}{
		{`SELECT COUNT(*) FROM turns WHERE session_id = ?`, &c.Turns},
		{`SELECT COUNT(*) FROM messages WHERE session_id = ?`, &c.Messages},
		{`SELECT COUNT(*) FROM tool_calls WHERE session_id = ?`, &c.ToolCalls},
		{`SELECT COUNT(*) FROM sandbox_runs sr
		  JOIN tool_calls tc ON tc.id = sr.tool_call_id
		  WHERE tc.session_id = ?`, &c.SandboxRuns},
		{`SELECT COUNT(*) FROM provider_calls WHERE session_id = ?`, &c.ProviderCalls},
	}
	for _, item := range counts {
		if err := q.QueryRowContext(ctx, item.query, sessionID).Scan(item.dst); err != nil {
			return SessionDataCounts{}, fmt.Errorf("store: count session data: %w", err)
		}
	}
	return c, nil
}

// CountSessionData reports the rows that deleting sessionID would cascade.
// It is read-only and is used by gc --dry-run.
func (s *Store) CountSessionData(ctx context.Context, sessionID string) (SessionDataCounts, error) {
	return countSessionData(ctx, s.db, sessionID)
}

// PurgeSession atomically re-checks eligibility and deletes one session. The
// foreign-key cascades remove its turns, messages, tool_calls, sandbox_runs and
// provider_calls; audit_events and credential_leases have no session foreign
// key and are preserved. It returns purged=false when the session is gone,
// active, or newer than cutoff.
func (s *Store) PurgeSession(ctx context.Context, sessionID, cutoff string) (bool, SessionDataCounts, error) {
	var counts SessionDataCounts
	purged := false
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		var eligible int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM sessions s WHERE `+gcEligibleSessionWhere,
			sessionID, cutoff).Scan(&eligible); err != nil {
			return err
		}
		if eligible == 0 {
			return nil
		}
		var err error
		counts, err = countSessionData(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("store: purge session %q: deleted %d rows", sessionID, n)
		}
		purged = true
		return nil
	})
	if err != nil {
		return false, SessionDataCounts{}, fmt.Errorf("store: purge session %q: %w", sessionID, err)
	}
	return purged, counts, nil
}

// CountExpiredIdempotency counts idempotency rows expiring at or before now.
func (s *Store) CountExpiredIdempotency(ctx context.Context, now string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM idempotency_keys WHERE expires_at <= ?`, now).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count expired idempotency keys: %w", err)
	}
	return n, nil
}

// DeleteExpiredIdempotency removes idempotency rows expiring at or before now.
// A removed pending reservation can no longer block retries under that key.
func (s *Store) DeleteExpiredIdempotency(ctx context.Context, now string) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM idempotency_keys WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, fmt.Errorf("store: delete expired idempotency keys: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: expired idempotency rows: %w", err)
	}
	return int(n), nil
}
