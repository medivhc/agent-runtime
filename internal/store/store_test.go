package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.db")
	st, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return st
}

func testSessionRow(id string, at time.Time) SessionRow {
	now := FormatTime(at)
	return SessionRow{
		ID:           id,
		Title:        "test",
		Status:       "idle",
		Provider:     "openai",
		Model:        "gpt-test",
		SystemPrompt: "be helpful",
		Workspace:    "/tmp/ws",
		MetadataJSON: "{}",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	wantTables := []string{
		"audit_events", "credential_leases", "idempotency_keys", "messages",
		"provider_calls", "sandbox_runs", "schema_migrations", "sessions",
		"tool_calls", "turns",
	}
	for _, table := range wantTables {
		var n int
		if err := st.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
			t.Fatalf("query table %s: %v", table, err)
		}
		if n != 1 {
			t.Fatalf("table %s missing", table)
		}
	}

	var version int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read migration version: %v", err)
	}
	if version != 2 {
		t.Fatalf("migration version = %d, want 2", version)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var count int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != 2 {
		t.Fatalf("schema_migrations rows = %d, want 2", count)
	}
}

func TestOpenEnforcesForeignKeys(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	_, err := st.DB().ExecContext(ctx,
		`INSERT INTO messages (id, session_id, seq, role, content, created_at)
		 VALUES ('m1', 'missing', 1, 'user', 'hi', ?)`, FormatTime(time.Now()))
	if err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestAppendOnlyAuditTriggers(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO audit_events (event_id, ts, actor, action, outcome, prev_hash, hash)
		VALUES ('e1', ?, 'test', 'test.action', 'ok', 'prev', 'hash1')`,
		FormatTime(time.Now())); err != nil {
		t.Fatalf("insert audit event: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx,
		`UPDATE audit_events SET outcome='error' WHERE event_id='e1'`); err == nil {
		t.Fatal("expected audit update to be rejected")
	}
	if _, err := st.DB().ExecContext(ctx,
		`DELETE FROM audit_events WHERE event_id='e1'`); err == nil {
		t.Fatal("expected audit delete to be rejected")
	}
}

func TestTxRollbackAndCommit(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 12, 1, 2, 3, 4, time.UTC)
	row := testSessionRow("ses_tx", now)

	sentinel := errors.New("rollback")
	err := st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions (id, title, status, provider, model, system_prompt, workspace,
			 metadata_json, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.ID, row.Title, row.Status, row.Provider, row.Model, row.SystemPrompt,
			row.Workspace, row.MetadataJSON, row.CreatedAt, row.UpdatedAt); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Tx error = %v, want sentinel", err)
	}
	if _, err := st.GetSession(ctx, row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back session visible: err=%v", err)
	}

	if err := st.InsertSession(ctx, row); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET title='committed' WHERE id=?`, row.ID)
		return err
	}); err != nil {
		t.Fatalf("Tx commit: %v", err)
	}
	got, err := st.GetSession(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Title != "committed" {
		t.Fatalf("title = %q, want committed", got.Title)
	}
}

func TestRecoverInterruptedRepairsOrphanToolCall(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	nowStr := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_rec", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	queuedSession := testSessionRow("ses_queued", now)
	if err := st.InsertSession(ctx, queuedSession); err != nil {
		t.Fatalf("InsertSession queued: %v", err)
	}
	queuedTurn := TurnRow{
		ID:        "turn_queued",
		SessionID: "ses_queued",
		Status:    "queued",
		Input:     "resume after restart",
		QueuedAt:  nowStr,
	}
	if err := st.InsertTurn(ctx, &queuedTurn); err != nil {
		t.Fatalf("InsertTurn queued: %v", err)
	}
	turn := TurnRow{
		ID:        "turn_rec",
		SessionID: "ses_rec",
		Status:    "queued",
		Input:     "list files",
		QueuedAt:  nowStr,
	}
	if err := st.InsertTurn(ctx, &turn); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}
	if err := st.SetSessionStatus(ctx, "ses_rec", "running", nowStr); err != nil {
		t.Fatalf("SetSessionStatus: %v", err)
	}
	claimed, err := st.ClaimTurnAndAppendInput(ctx, "ses_rec", nowStr, func() (string, error) {
		return "msg_user", nil
	})
	if err != nil || claimed == nil {
		t.Fatalf("claim = %v, %v", claimed, err)
	}

	assistant := MessageRow{
		ID:            "msg_assistant",
		SessionID:     "ses_rec",
		TurnID:        "turn_rec",
		Role:          "assistant",
		Content:       "",
		ToolCallsJSON: `[{"id":"call_1","name":"read_file","arguments":{"path":"a.txt"}}]`,
		CreatedAt:     nowStr,
	}
	if _, err := st.AppendMessage(ctx, &assistant); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	nextID := 0
	report, err := st.RecoverInterruptedReport(ctx, nowStr, func() (string, error) {
		nextID++
		return "msg_synth_" + string(rune('0'+nextID)), nil
	})
	if err != nil {
		t.Fatalf("RecoverInterruptedReport: %v", err)
	}
	if len(report.InterruptedTurns) != 1 {
		t.Fatalf("interrupted turns = %d, want 1", len(report.InterruptedTurns))
	}
	if got := report.InterruptedTurns[0]; got.SessionID != "ses_rec" || got.TurnID != "turn_rec" {
		t.Fatalf("interrupted turn = %+v", got)
	}
	if report.RepairedToolCalls != 1 {
		t.Fatalf("repaired tool calls = %d, want 1", report.RepairedToolCalls)
	}
	if len(report.RepairedCalls) != 1 {
		t.Fatalf("repaired calls = %+v, want one", report.RepairedCalls)
	}
	if got := report.RepairedCalls[0]; got.ToolCallID != "call_1" || got.Name != "read_file" || got.SessionID != "ses_rec" {
		t.Fatalf("repaired call = %+v", got)
	}
	if len(report.QueuedSessions) != 1 || report.QueuedSessions[0] != "ses_queued" {
		t.Fatalf("queued sessions = %+v, want [ses_queued]", report.QueuedSessions)
	}

	var status string
	if err := st.DB().QueryRowContext(ctx, `SELECT status FROM turns WHERE id='turn_rec'`).Scan(&status); err != nil {
		t.Fatalf("turn status: %v", err)
	}
	if status != "interrupted" {
		t.Fatalf("turn status = %q, want interrupted", status)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT status FROM sessions WHERE id='ses_rec'`).Scan(&status); err != nil {
		t.Fatalf("session status: %v", err)
	}
	if status != "idle" {
		t.Fatalf("session status = %q, want idle", status)
	}

	var content, callID string
	if err := st.DB().QueryRowContext(ctx,
		`SELECT content, tool_call_id FROM messages WHERE session_id='ses_rec' AND role='tool'`).
		Scan(&content, &callID); err != nil {
		t.Fatalf("synthetic tool message: %v", err)
	}
	if content != `{"error":"interrupted"}` || callID != "call_1" {
		t.Fatalf("synthetic message = %q/%q", content, callID)
	}

	msgs, err := st.ListMessages(ctx, "ses_rec", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3", len(msgs))
	}
	// Recovery must be idempotent: running the repair again adds nothing.
	if _, err := st.RecoverInterruptedRepair(ctx, nowStr, func() (string, error) {
		return "unused", nil
	}); err != nil {
		t.Fatalf("second recovery: %v", err)
	}
	msgs, err = st.ListMessages(ctx, "ses_rec", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages after second recovery: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("messages after second recovery = %d, want 3", len(msgs))
	}
}

func TestFormatTimeRoundTripAndOrdering(t *testing.T) {
	base := time.Date(2026, 12, 12, 3, 4, 5, 6, time.UTC)
	later := base.Add(1 * time.Nanosecond)
	a, b := FormatTime(base), FormatTime(later)
	if a >= b {
		t.Fatalf("formatted times not ordered: %q >= %q", a, b)
	}
	got, err := ParseTime(a)
	if err != nil {
		t.Fatalf("ParseTime: %v", err)
	}
	if !got.Equal(base) {
		t.Fatalf("round trip = %v, want %v", got, base)
	}
	if _, err := ParseTime("nope"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestInsertTurnQueueLimit(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	if err := st.InsertSession(ctx, testSessionRow("ses_q", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	for i := 0; i < DefaultQueueLimit; i++ {
		turn := TurnRow{
			ID:        "turn_" + string(rune('a'+i)),
			SessionID: "ses_q",
			Input:     "input",
			QueuedAt:  FormatTime(now),
		}
		if err := st.InsertTurn(ctx, &turn); err != nil {
			t.Fatalf("InsertTurn %d: %v", i, err)
		}
		if turn.Seq != int64(i+1) {
			t.Fatalf("turn seq = %d, want %d", turn.Seq, i+1)
		}
	}
	overflow := TurnRow{ID: "turn_overflow", SessionID: "ses_q", QueuedAt: FormatTime(now)}
	if err := st.InsertTurn(ctx, &overflow); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("overflow error = %v, want ErrQueueFull", err)
	}
}
