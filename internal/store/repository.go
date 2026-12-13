package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// InsertSession persists a new session row.
func (s *Store) InsertSession(ctx context.Context, r SessionRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (
			id, title, status, provider, model, system_prompt, workspace, client_id,
			parent_session_id, metadata_json, created_at, updated_at, completed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), 'default'),
			NULLIF(?, ''), ?, ?, ?, ?)`,
		r.ID, r.Title, r.Status, r.Provider, r.Model, r.SystemPrompt, r.Workspace, r.ClientID,
		r.ParentSessionID, r.MetadataJSON, r.CreatedAt, r.UpdatedAt, r.CompletedAt,
	)
	if err != nil {
		return fmt.Errorf("store: insert session %q: %w", r.ID, err)
	}
	return nil
}

// GetSession loads one session row.
func (s *Store) GetSession(ctx context.Context, id string) (SessionRow, error) {
	var (
		r           SessionRow
		parent      sql.NullString
		completedAt sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, status, provider, model, system_prompt, workspace,
		       client_id, parent_session_id, metadata_json, created_at, updated_at, completed_at
		FROM sessions WHERE id = ?`, id).Scan(
		&r.ID, &r.Title, &r.Status, &r.Provider, &r.Model, &r.SystemPrompt, &r.Workspace,
		&r.ClientID, &parent, &r.MetadataJSON, &r.CreatedAt, &r.UpdatedAt, &completedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRow{}, ErrNotFound
	}
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: get session %q: %w", id, err)
	}
	r.ParentSessionID = parent.String
	if completedAt.Valid {
		v := completedAt.String
		r.CompletedAt = &v
	}
	return r, nil
}

// ListSessions returns sessions ordered by updated_at DESC, id DESC. An empty
// after cursor starts at the newest; otherwise the cursor is a session ID.
func (s *Store) ListSessions(ctx context.Context, after string, limit int) ([]SessionRow, error) {
	if limit <= 0 {
		limit = -1
	}

	var (
		rows *sql.Rows
		err  error
	)
	if after == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, title, status, provider, model, system_prompt, workspace,
			       client_id, parent_session_id, metadata_json, created_at, updated_at, completed_at
			FROM sessions
			ORDER BY updated_at DESC, id DESC
			LIMIT ?`, limit)
	} else {
		if _, err := s.GetSession(ctx, after); err != nil {
			return nil, err
		}
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, title, status, provider, model, system_prompt, workspace,
			       client_id, parent_session_id, metadata_json, created_at, updated_at, completed_at
			FROM sessions
			WHERE (updated_at, id) < (SELECT updated_at, id FROM sessions WHERE id = ?)
			ORDER BY updated_at DESC, id DESC
			LIMIT ?`, after, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()

	var out []SessionRow
	for rows.Next() {
		var (
			r           SessionRow
			parent      sql.NullString
			completedAt sql.NullString
		)
		if err := rows.Scan(
			&r.ID, &r.Title, &r.Status, &r.Provider, &r.Model, &r.SystemPrompt, &r.Workspace,
			&r.ClientID, &parent, &r.MetadataJSON, &r.CreatedAt, &r.UpdatedAt, &completedAt,
		); err != nil {
			return nil, fmt.Errorf("store: scan session: %w", err)
		}
		r.ParentSessionID = parent.String
		if completedAt.Valid {
			v := completedAt.String
			r.CompletedAt = &v
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sessions: %w", err)
	}
	return out, nil
}

// SetSessionStatus updates the status timestamp and stamps completed_at when
// transitioning to completed.
func (s *Store) SetSessionStatus(ctx context.Context, id, status, updatedAt string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE sessions
		SET status = ?,
		    updated_at = ?,
		    completed_at = CASE WHEN ? = 'completed' THEN COALESCE(completed_at, ?) ELSE completed_at END
		WHERE id = ?`, status, updatedAt, status, updatedAt, id)
	if err != nil {
		return fmt.Errorf("store: set session %q status: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: session %q rows affected: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// InsertTurn appends a queued turn, assigning its session-local seq.
func (s *Store) InsertTurn(ctx context.Context, t *TurnRow) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM sessions WHERE id = ?`, t.SessionID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch status {
		case "completed", "cancelled", "failed":
			return ErrSessionTerminal
		}

		var queued int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM turns WHERE session_id = ? AND status = 'queued'`,
			t.SessionID).Scan(&queued); err != nil {
			return err
		}
		if queued >= DefaultQueueLimit {
			return ErrQueueFull
		}

		var seq int64
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) + 1 FROM turns WHERE session_id = ?`,
			t.SessionID).Scan(&seq); err != nil {
			return err
		}

		if t.Status == "" {
			t.Status = "queued"
		}
		t.Seq = seq
		_, err = tx.ExecContext(ctx, `
			INSERT INTO turns (
				id, session_id, seq, status, input_text, input_json,
				finish_reason, error_code, error_message, queued_at, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, '{}', NULL, NULL, NULL, ?, NULL, NULL)`,
			t.ID, t.SessionID, seq, t.Status, t.Input, t.QueuedAt)
		return err
	})
}

// ClaimTurnAndAppendInput atomically marks the next queued turn running and
// appends its user message in the same transaction (DESIGN §4.2 invariant).
// It returns (nil, nil) when the session has no claimable turn.
func (s *Store) ClaimTurnAndAppendInput(ctx context.Context, sessionID, now string, newID func() (string, error)) (*TurnRow, error) {
	if newID == nil {
		return nil, errors.New("store: ClaimTurnAndAppendInput requires an id generator")
	}
	var claimed *TurnRow
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		var turnID string
		err := tx.QueryRowContext(ctx, `
			SELECT t.id FROM turns t
			WHERE t.session_id = ? AND t.status = 'queued'
			  AND NOT EXISTS (
			      SELECT 1 FROM turns r WHERE r.session_id = t.session_id AND r.status = 'running'
			  )
			  AND EXISTS (
			      SELECT 1 FROM sessions s WHERE s.id = t.session_id AND s.status IN ('idle', 'running')
			  )
			ORDER BY t.seq
			LIMIT 1`, sessionID).Scan(&turnID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		res, err := tx.ExecContext(ctx,
			`UPDATE turns SET status = 'running', started_at = ? WHERE id = ? AND status = 'queued'`,
			now, turnID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrTurnNotRunning
		}

		turn, err := getTurnTx(ctx, tx, turnID)
		if err != nil {
			return err
		}

		msgID, err := newID()
		if err != nil {
			return err
		}
		seq, err := nextMessageSeqTx(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO messages (
				id, session_id, turn_id, seq, role, content,
				tool_calls_json, tool_call_id, name, created_at
			) VALUES (?, ?, ?, ?, 'user', ?, '[]', NULL, NULL, ?)`,
			msgID, sessionID, turnID, seq, turn.Input, now)
		if err != nil {
			return err
		}

		claimed = turn
		return nil
	})
	return claimed, err
}

func getTurnTx(ctx context.Context, tx *sql.Tx, turnID string) (*TurnRow, error) {
	var (
		t          TurnRow
		finish     sql.NullString
		code       sql.NullString
		message    sql.NullString
		startedAt  sql.NullString
		finishedAt sql.NullString
	)
	err := tx.QueryRowContext(ctx, `
		SELECT id, session_id, seq, status, input_text, finish_reason,
		       error_code, error_message, queued_at, started_at, finished_at
		FROM turns WHERE id = ?`, turnID).Scan(
		&t.ID, &t.SessionID, &t.Seq, &t.Status, &t.Input, &finish,
		&code, &message, &t.QueuedAt, &startedAt, &finishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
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
	return &t, nil
}

// FinishTurn records a terminal turn status and returns the session to idle.
func (s *Store) FinishTurn(ctx context.Context, turnID, status, finishReason, code, msg, at string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var sessionID, current string
		err := tx.QueryRowContext(ctx, `SELECT session_id, status FROM turns WHERE id = ?`, turnID).
			Scan(&sessionID, &current)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if current != "running" && current != "queued" {
			return ErrTurnNotRunning
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE turns
			SET status = ?,
			    finish_reason = NULLIF(?, ''),
			    error_code = NULLIF(?, ''),
			    error_message = NULLIF(?, ''),
			    finished_at = ?
			WHERE id = ?`, status, finishReason, code, msg, at, turnID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE sessions SET status = 'idle', updated_at = ?
			WHERE id = ? AND status IN ('running', 'paused')`, at, sessionID)
		return err
	})
}

// ListQueuedSessionIDs returns the ids of sessions with at least one queued
// turn, in deterministic order. The engine uses it to wake idle session
// workers without scanning every turn.
func (s *Store) ListQueuedSessionIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT session_id FROM turns
		WHERE status = 'queued'
		ORDER BY session_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list queued sessions: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan queued session: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list queued sessions: %w", err)
	}
	return ids, nil
}

// CancelQueued cancels all queued turns of a session and returns the count.
func (s *Store) CancelQueued(ctx context.Context, sessionID, reason, at string) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE turns
		SET status = 'cancelled', error_code = 'cancelled', error_message = ?, finished_at = ?
		WHERE session_id = ? AND status = 'queued'`, reason, at, sessionID)
	if err != nil {
		return 0, fmt.Errorf("store: cancel queued turns: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// AppendMessage appends one message, assigning its session-local seq.
func (s *Store) AppendMessage(ctx context.Context, m *MessageRow) (int64, error) {
	var seq int64
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		seq, err = nextMessageSeqTx(ctx, tx, m.SessionID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO messages (
				id, session_id, turn_id, seq, role, content,
				tool_calls_json, tool_call_id, name, created_at
			) VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`,
			m.ID, m.SessionID, m.TurnID, seq, m.Role, m.Content,
			m.ToolCallsJSON, m.ToolCallID, m.Name, m.CreatedAt)
		if err != nil {
			return fmt.Errorf("store: append message: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	m.Seq = seq
	return seq, nil
}

func nextMessageSeqTx(ctx context.Context, tx *sql.Tx, sessionID string) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE session_id = ?`,
		sessionID).Scan(&seq)
	if err != nil {
		return 0, err
	}
	return seq, nil
}

// ListMessages returns messages ordered by seq. A non-positive limit means no
// limit.
func (s *Store) ListMessages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]MessageRow, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, COALESCE(turn_id, ''), seq, role, content,
		       tool_calls_json, COALESCE(tool_call_id, ''), COALESCE(name, ''), created_at
		FROM messages
		WHERE session_id = ? AND seq > ?
		ORDER BY seq
		LIMIT ?`, sessionID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	defer rows.Close()

	var out []MessageRow
	for rows.Next() {
		var m MessageRow
		if err := rows.Scan(&m.ID, &m.SessionID, &m.TurnID, &m.Seq, &m.Role, &m.Content,
			&m.ToolCallsJSON, &m.ToolCallID, &m.Name, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate messages: %w", err)
	}
	return out, nil
}

// RecoveredTurn identifies a turn that was running when the previous process
// stopped.
type RecoveredTurn struct {
	SessionID string
	TurnID    string
}

// RecoveredToolCall identifies a synthetic tool result inserted for a tool call
// declared by an interrupted turn.
type RecoveredToolCall struct {
	SessionID  string
	TurnID     string
	ToolCallID string
	Name       string
}

// RecoveryReport is the observable outcome of one startup recovery pass.
type RecoveryReport struct {
	InterruptedTurns  []RecoveredTurn
	RepairedToolCalls int
	RepairedCalls     []RecoveredToolCall
	QueuedSessions    []string
}

// RecoverInterrupted performs the startup recovery transaction from DESIGN
// §9.3. It marks running turns interrupted, restores sessions to idle and
// closes stale leases/runs. It does not replay tool calls.
func (s *Store) RecoverInterrupted(ctx context.Context, at string) (int, error) {
	report, err := s.recoverInterrupted(ctx, at, nil)
	return len(report.InterruptedTurns), err
}

// RecoverInterruptedRepair is RecoverInterrupted plus synthetic tool-result
// repair for interrupted turns (§9.5). newID generates synthetic message IDs.
func (s *Store) RecoverInterruptedRepair(ctx context.Context, at string, newID func() (string, error)) (int, error) {
	report, err := s.recoverInterrupted(ctx, at, newID)
	return len(report.InterruptedTurns), err
}

// RecoverInterruptedReport is RecoverInterruptedRepair plus a report used for
// audit/trace events and for waking sessions with queued work.
func (s *Store) RecoverInterruptedReport(ctx context.Context, at string, newID func() (string, error)) (RecoveryReport, error) {
	return s.recoverInterrupted(ctx, at, newID)
}

func (s *Store) recoverInterrupted(ctx context.Context, at string, newID func() (string, error)) (RecoveryReport, error) {
	start := time.Now()
	var report RecoveryReport
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, session_id FROM turns
			WHERE status = 'running'
			ORDER BY session_id, seq`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var rt RecoveredTurn
			if err := rows.Scan(&rt.TurnID, &rt.SessionID); err != nil {
				_ = rows.Close()
				return err
			}
			report.InterruptedTurns = append(report.InterruptedTurns, rt)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		if _, err := tx.ExecContext(ctx, `
			UPDATE turns
			SET status = 'interrupted', error_code = 'interrupted', error_message = 'interrupted', finished_at = ?
			WHERE status = 'running'`, at); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions SET status = 'idle', updated_at = ?
			WHERE status = 'running'`, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE credential_leases SET status = 'expired', revoked_at = ?
			WHERE status = 'active'`, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE sandbox_runs SET status = 'lost', ended_at = ?
			WHERE status = 'running'`, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE tool_calls
			SET status = 'interrupted', error_code = 'interrupted', error_message = 'interrupted', finished_at = ?
			WHERE status IN ('pending', 'running')`, at); err != nil {
			return err
		}

		if newID != nil {
			repaired, err := repairOrphanToolCallsTx(ctx, tx, at, newID)
			if err != nil {
				return err
			}
			report.RepairedCalls = repaired
			report.RepairedToolCalls = len(repaired)
		}

		queuedRows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT session_id FROM turns
			WHERE status = 'queued'
			ORDER BY session_id`)
		if err != nil {
			return err
		}
		for queuedRows.Next() {
			var sessionID string
			if err := queuedRows.Scan(&sessionID); err != nil {
				_ = queuedRows.Close()
				return err
			}
			report.QueuedSessions = append(report.QueuedSessions, sessionID)
		}
		if err := queuedRows.Err(); err != nil {
			_ = queuedRows.Close()
			return err
		}
		return queuedRows.Close()
	})
	if err != nil {
		return RecoveryReport{}, fmt.Errorf("store: recover interrupted: %w", err)
	}
	tracing.Event(ctx, tracing.LevelInfo, "store.recover",
		tracing.Int("turns", int64(len(report.InterruptedTurns))),
		tracing.Int("repaired_tools", int64(report.RepairedToolCalls)),
		tracing.Int("queued_sessions", int64(len(report.QueuedSessions))),
		tracing.Dur("dur", time.Since(start)),
	)
	return report, nil
}

// repairOrphanToolCallsTx adds synthetic role=tool messages for tool calls
// declared by interrupted turns that never got a persisted result. It returns
// the inserted synthetic results.
func repairOrphanToolCallsTx(ctx context.Context, tx *sql.Tx, at string, newID func() (string, error)) ([]RecoveredToolCall, error) {
	var repaired []RecoveredToolCall
	type assistantMsg struct {
		sessionID string
		turnID    string
		callsJSON string
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT m.session_id, m.turn_id, m.tool_calls_json
		FROM messages m
		JOIN turns t ON t.id = m.turn_id
		WHERE t.status = 'interrupted'
		  AND m.role = 'assistant'
		  AND m.tool_calls_json NOT IN ('', '[]')
		ORDER BY m.session_id, m.seq`)
	if err != nil {
		return nil, err
	}
	var assistants []assistantMsg
	for rows.Next() {
		var a assistantMsg
		if err := rows.Scan(&a.sessionID, &a.turnID, &a.callsJSON); err != nil {
			_ = rows.Close()
			return nil, err
		}
		assistants = append(assistants, a)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(assistants) == 0 {
		return nil, nil
	}

	existing := make(map[string]map[string]bool)
	for _, a := range assistants {
		if _, ok := existing[a.sessionID]; ok {
			continue
		}
		have := make(map[string]bool)
		resultRows, err := tx.QueryContext(ctx, `
			SELECT tool_call_id FROM messages
			WHERE session_id = ? AND role = 'tool' AND tool_call_id IS NOT NULL`, a.sessionID)
		if err != nil {
			return nil, err
		}
		for resultRows.Next() {
			var id string
			if err := resultRows.Scan(&id); err != nil {
				_ = resultRows.Close()
				return nil, err
			}
			have[id] = true
		}
		if err := resultRows.Err(); err != nil {
			_ = resultRows.Close()
			return nil, err
		}
		_ = resultRows.Close()
		existing[a.sessionID] = have
	}

	for _, a := range assistants {
		var calls []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(a.callsJSON), &calls); err != nil {
			// Historical malformed JSON is left untouched; it has no call id
			// that a provider could match.
			continue
		}
		for _, call := range calls {
			if call.ID == "" || existing[a.sessionID][call.ID] {
				continue
			}
			msgID, err := newID()
			if err != nil {
				return nil, err
			}
			seq, err := nextMessageSeqTx(ctx, tx, a.sessionID)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO messages (
					id, session_id, turn_id, seq, role, content,
					tool_calls_json, tool_call_id, name, created_at
				) VALUES (?, ?, ?, ?, 'tool', '{"error":"interrupted"}', '[]', ?, ?, ?)`,
				msgID, a.sessionID, a.turnID, seq, call.ID, call.Name, at); err != nil {
				return nil, err
			}
			existing[a.sessionID][call.ID] = true
			repaired = append(repaired, RecoveredToolCall{
				SessionID:  a.sessionID,
				TurnID:     a.turnID,
				ToolCallID: call.ID,
				Name:       call.Name,
			})
		}
	}
	return repaired, nil
}
