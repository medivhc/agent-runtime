package store

// Unit coverage for the read-side API support surface added alongside the
// HTTP API: session/turn listing, queue position, the audit ledger reads and
// idempotency cleanup. These paths are exercised by the API layer but had no
// direct package tests, so their contracts lived only in callers.

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestListSessionsPaginatesNewestFirst(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

	for i, id := range []string{"ses_a", "ses_b", "ses_c"} {
		row := testSessionRow(id, base.Add(time.Duration(i)*time.Minute))
		if id == "ses_b" {
			row.Status = "completed"
			completed := FormatTime(base.Add(time.Hour))
			row.CompletedAt = &completed
			row.ParentSessionID = "ses_a"
		}
		if err := st.InsertSession(ctx, row); err != nil {
			t.Fatalf("InsertSession %s: %v", id, err)
		}
	}

	all, err := st.ListSessions(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListSessions all: %v", err)
	}
	if len(all) != 3 || all[0].ID != "ses_c" || all[1].ID != "ses_b" || all[2].ID != "ses_a" {
		t.Fatalf("session order = %+v, want c,b,a", all)
	}
	if all[1].ParentSessionID != "ses_a" || all[1].CompletedAt == nil {
		t.Fatalf("optional fields lost: %+v", all[1])
	}
	if all[0].CompletedAt != nil {
		t.Fatalf("uncompleted session has completed_at: %+v", all[0])
	}

	page, err := st.ListSessions(ctx, "", 2)
	if err != nil {
		t.Fatalf("ListSessions limit: %v", err)
	}
	if len(page) != 2 || page[0].ID != "ses_c" || page[1].ID != "ses_b" {
		t.Fatalf("first page = %+v", page)
	}

	next, err := st.ListSessions(ctx, "ses_b", 0)
	if err != nil {
		t.Fatalf("ListSessions after: %v", err)
	}
	if len(next) != 1 || next[0].ID != "ses_a" {
		t.Fatalf("page after ses_b = %+v", next)
	}

	if _, err := st.ListSessions(ctx, "ses_missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown cursor error = %v, want ErrNotFound", err)
	}

	got, err := st.GetSession(ctx, "ses_b")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.CompletedAt == nil || *got.CompletedAt != FormatTime(base.Add(time.Hour)) {
		t.Fatalf("completed_at = %v", got.CompletedAt)
	}
}

func TestListTurnsAfterSeqAndLimit(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_turns", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	for i, id := range []string{"turn_1", "turn_2", "turn_3"} {
		turn := TurnRow{ID: id, SessionID: "ses_turns", Input: id, QueuedAt: at}
		if err := st.InsertTurn(ctx, &turn); err != nil {
			t.Fatalf("InsertTurn %s: %v", id, err)
		}
		if turn.Seq != int64(i+1) {
			t.Fatalf("%s seq = %d", id, turn.Seq)
		}
	}

	claimed, err := st.ClaimTurnAndAppendInput(ctx, "ses_turns", at, func() (string, error) {
		return "msg_1", nil
	})
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := st.FinishTurn(ctx, claimed.ID, "completed", "stop", "", "", at); err != nil {
		t.Fatalf("FinishTurn: %v", err)
	}

	turns, err := st.ListTurns(ctx, "ses_turns", 0, 0)
	if err != nil {
		t.Fatalf("ListTurns: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("turns = %d, want 3", len(turns))
	}
	first := turns[0]
	if first.ID != "turn_1" || first.Status != "completed" {
		t.Fatalf("first turn = %+v", first)
	}
	if first.FinishReason == nil || *first.FinishReason != "stop" {
		t.Fatalf("finish reason = %v", first.FinishReason)
	}
	if first.StartedAt == nil || first.FinishedAt == nil {
		t.Fatalf("timestamps missing: %+v", first)
	}
	if first.ErrorCode != nil || first.ErrorMessage != nil {
		t.Fatalf("unexpected error fields: %+v", first)
	}
	if turns[1].Status != "queued" || turns[2].ID != "turn_3" {
		t.Fatalf("ordered turns = %+v", turns)
	}

	after, err := st.ListTurns(ctx, "ses_turns", 1, 0)
	if err != nil {
		t.Fatalf("ListTurns after: %v", err)
	}
	if len(after) != 2 || after[0].ID != "turn_2" {
		t.Fatalf("after seq 1 = %+v", after)
	}

	limited, err := st.ListTurns(ctx, "ses_turns", 0, 2)
	if err != nil {
		t.Fatalf("ListTurns limit: %v", err)
	}
	if len(limited) != 2 {
		t.Fatalf("limited turns = %d, want 2", len(limited))
	}
}

func TestQueuePositionCountsQueuedPredecessors(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_queue", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	for _, id := range []string{"turn_1", "turn_2", "turn_3"} {
		turn := TurnRow{ID: id, SessionID: "ses_queue", Input: id, QueuedAt: at}
		if err := st.InsertTurn(ctx, &turn); err != nil {
			t.Fatalf("InsertTurn %s: %v", id, err)
		}
	}

	for id, want := range map[string]int{"turn_1": 0, "turn_2": 1, "turn_3": 2} {
		got, err := st.QueuePosition(ctx, "ses_queue", id)
		if err != nil {
			t.Fatalf("QueuePosition %s: %v", id, err)
		}
		if got != want {
			t.Fatalf("position of %s = %d, want %d", id, got, want)
		}
	}

	if _, err := st.ClaimTurnAndAppendInput(ctx, "ses_queue", at, func() (string, error) {
		return "msg_1", nil
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	got, err := st.QueuePosition(ctx, "ses_queue", "turn_2")
	if err != nil {
		t.Fatalf("QueuePosition after claim: %v", err)
	}
	if got != 0 {
		t.Fatalf("position after claim = %d, want 0 (running predecessor is not queued)", got)
	}

	// Unknown turns and wrong sessions have no queued predecessors.
	for _, tc := range []struct{ session, turn string }{
		{"ses_queue", "turn_missing"},
		{"ses_other", "turn_3"},
	} {
		got, err := st.QueuePosition(ctx, tc.session, tc.turn)
		if err != nil || got != 0 {
			t.Fatalf("QueuePosition(%s, %s) = %d, %v; want 0, nil", tc.session, tc.turn, got, err)
		}
	}
}

func TestAuditLedgerReadAPIs(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	at := FormatTime(time.Date(2026, 12, 14, 4, 0, 0, 0, time.UTC))

	if _, err := st.LastAuditEvent(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LastAuditEvent(empty) error = %v, want ErrNotFound", err)
	}

	rows := []AuditEventRow{
		{EventID: "e1", TS: at, SessionID: "ses_a", TurnID: "turn_a", ToolCallID: "call_a",
			Actor: "agent", Action: "tool.call", Outcome: "ok", Target: "read_file",
			DetailJSON: `{"path":"a.txt"}`, PrevHash: "genesis", Hash: "h1"},
		{EventID: "e2", TS: at, Actor: "system", Action: "session.start", Outcome: "ok",
			DetailJSON: "{}", PrevHash: "h1", Hash: "h2"},
		{EventID: "e3", TS: at, SessionID: "ses_a", Actor: "agent", Action: "tool.result",
			Outcome: "error", Target: "read_file", DetailJSON: `{"code":"denied"}`,
			PrevHash: "h2", Hash: "h3"},
	}
	for _, row := range rows {
		if err := st.AppendAuditEvent(ctx, row); err != nil {
			t.Fatalf("AppendAuditEvent %s: %v", row.EventID, err)
		}
	}

	last, err := st.LastAuditEvent(ctx)
	if err != nil {
		t.Fatalf("LastAuditEvent: %v", err)
	}
	if last.EventID != "e3" || last.Seq != 3 || last.PrevHash != "h2" || last.Hash != "h3" {
		t.Fatalf("last event = %+v", last)
	}

	all, err := st.AllAuditEvents(ctx)
	if err != nil {
		t.Fatalf("AllAuditEvents: %v", err)
	}
	if len(all) != 3 || all[0].EventID != "e1" || all[2].EventID != "e3" {
		t.Fatalf("all events = %+v", all)
	}
	if all[0].ToolCallID != "call_a" || all[0].DetailJSON != `{"path":"a.txt"}` {
		t.Fatalf("typed columns lost: %+v", all[0])
	}
	if all[1].SessionID != "" || all[1].TurnID != "" || all[1].ToolCallID != "" || all[1].Target != "" {
		t.Fatalf("NULL columns should read as empty strings: %+v", all[1])
	}

	bySession, err := st.ListAuditEvents(ctx, "ses_a", 0, 0)
	if err != nil {
		t.Fatalf("ListAuditEvents by session: %v", err)
	}
	if len(bySession) != 2 || bySession[0].EventID != "e1" || bySession[1].EventID != "e3" {
		t.Fatalf("session events = %+v", bySession)
	}

	after, err := st.ListAuditEvents(ctx, "ses_a", bySession[0].Seq, 0)
	if err != nil {
		t.Fatalf("ListAuditEvents after: %v", err)
	}
	if len(after) != 1 || after[0].EventID != "e3" {
		t.Fatalf("events after seq = %+v", after)
	}

	limited, err := st.ListAuditEvents(ctx, "", 0, 2)
	if err != nil {
		t.Fatalf("ListAuditEvents limit: %v", err)
	}
	if len(limited) != 2 || limited[1].EventID != "e2" {
		t.Fatalf("limited events = %+v", limited)
	}
}

func TestQueuedSessionIDsAndCancelQueued(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	for _, id := range []string{"ses_1", "ses_2"} {
		if err := st.InsertSession(ctx, testSessionRow(id, now)); err != nil {
			t.Fatalf("InsertSession %s: %v", id, err)
		}
	}
	for _, turn := range []TurnRow{
		{ID: "turn_1a", SessionID: "ses_1", Input: "a", QueuedAt: at},
		{ID: "turn_1b", SessionID: "ses_1", Input: "b", QueuedAt: at},
		{ID: "turn_2a", SessionID: "ses_2", Input: "c", QueuedAt: at},
	} {
		if err := st.InsertTurn(ctx, &turn); err != nil {
			t.Fatalf("InsertTurn %s: %v", turn.ID, err)
		}
	}

	ids, err := st.ListQueuedSessionIDs(ctx)
	if err != nil {
		t.Fatalf("ListQueuedSessionIDs: %v", err)
	}
	if len(ids) != 2 || ids[0] != "ses_1" || ids[1] != "ses_2" {
		t.Fatalf("queued sessions = %+v", ids)
	}

	n, err := st.CancelQueued(ctx, "ses_1", "cancelled by client", at)
	if err != nil {
		t.Fatalf("CancelQueued: %v", err)
	}
	if n != 2 {
		t.Fatalf("cancelled = %d, want 2", n)
	}
	ids, err = st.ListQueuedSessionIDs(ctx)
	if err != nil {
		t.Fatalf("ListQueuedSessionIDs after cancel: %v", err)
	}
	if len(ids) != 1 || ids[0] != "ses_2" {
		t.Fatalf("queued sessions after cancel = %+v", ids)
	}

	var status, code, message, finishedAt string
	if err := st.DB().QueryRowContext(ctx,
		`SELECT status, error_code, error_message, finished_at FROM turns WHERE id = 'turn_1a'`).
		Scan(&status, &code, &message, &finishedAt); err != nil {
		t.Fatalf("cancelled turn row: %v", err)
	}
	if status != "cancelled" || code != "cancelled" || message != "cancelled by client" || finishedAt != at {
		t.Fatalf("cancelled turn = %q/%q/%q/%q", status, code, message, finishedAt)
	}

	n, err = st.CancelQueued(ctx, "ses_1", "again", at)
	if err != nil || n != 0 {
		t.Fatalf("second CancelQueued = %d, %v; want 0, nil", n, err)
	}
	n, err = st.CancelQueued(ctx, "ses_missing", "again", at)
	if err != nil || n != 0 {
		t.Fatalf("CancelQueued(unknown) = %d, %v; want 0, nil", n, err)
	}
}

func TestRecoverInterruptedMarksRunningTurn(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_recover", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	turn := TurnRow{ID: "turn_running", SessionID: "ses_recover", Input: "work", QueuedAt: at}
	if err := st.InsertTurn(ctx, &turn); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}
	if err := st.SetSessionStatus(ctx, "ses_recover", "running", at); err != nil {
		t.Fatalf("SetSessionStatus: %v", err)
	}
	if _, err := st.ClaimTurnAndAppendInput(ctx, "ses_recover", at, func() (string, error) {
		return "msg_user", nil
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}

	recovered, err := st.RecoverInterrupted(ctx, at)
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("recovered = %d, want 1", recovered)
	}

	var status, code string
	if err := st.DB().QueryRowContext(ctx,
		`SELECT status, error_code FROM turns WHERE id = 'turn_running'`).Scan(&status, &code); err != nil {
		t.Fatalf("turn row: %v", err)
	}
	if status != "interrupted" || code != "interrupted" {
		t.Fatalf("turn = %q/%q", status, code)
	}
	if err := st.DB().QueryRowContext(ctx,
		`SELECT status FROM sessions WHERE id = 'ses_recover'`).Scan(&status); err != nil {
		t.Fatalf("session row: %v", err)
	}
	if status != "idle" {
		t.Fatalf("session status = %q, want idle", status)
	}
}

func TestDeleteIdempotencyRemovesRecord(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC()
	row := idemRow("delete-me", "hash", now, now.Add(time.Hour))
	if won, err := st.ReserveIdempotency(ctx, row); err != nil || !won {
		t.Fatalf("ReserveIdempotency = %v, %v", won, err)
	}

	if err := st.DeleteIdempotency(ctx, row.Key); err != nil {
		t.Fatalf("DeleteIdempotency: %v", err)
	}
	if _, err := st.GetIdempotency(ctx, row.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetIdempotency after delete = %v, want ErrNotFound", err)
	}
	if err := st.DeleteIdempotency(ctx, row.Key); err != nil {
		t.Fatalf("second DeleteIdempotency: %v", err)
	}
}

func TestClosedStoreAndMissingSessionGuards(t *testing.T) {
	ctx := context.Background()

	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}
	if err := nilStore.Migrate(ctx); err == nil {
		t.Fatal("nil Migrate should fail")
	}
	if err := nilStore.Tx(ctx, func(*sql.Tx) error { return nil }); err == nil {
		t.Fatal("nil Tx should fail")
	}

	if _, err := Open(ctx, "   "); err == nil {
		t.Fatal("Open with empty path should fail")
	}

	st, err := Open(ctx, filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := st.Migrate(ctx); err == nil {
		t.Fatal("Migrate on closed store should fail")
	}
	if _, err := st.SchemaVersion(ctx); err == nil {
		t.Fatal("SchemaVersion on closed store should fail")
	}
	if err := st.Tx(ctx, func(*sql.Tx) error { return nil }); err == nil {
		t.Fatal("Tx on closed store should fail")
	}

	open := openTestStore(t)
	if err := open.SetSessionStatus(ctx, "ses_missing", "idle", FormatTime(time.Now())); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetSessionStatus(unknown) = %v, want ErrNotFound", err)
	}
}

func TestClosedStoreAPIsReturnErrors(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	at := FormatTime(time.Now())
	idGen := func() (string, error) { return "id", nil }
	checks := []struct {
		name string
		call func() error
	}{
		{"InsertSession", func() error { return st.InsertSession(ctx, SessionRow{}) }},
		{"GetSession", func() error { _, err := st.GetSession(ctx, "ses"); return err }},
		{"ListSessions", func() error { _, err := st.ListSessions(ctx, "", 0); return err }},
		{"SetSessionStatus", func() error { return st.SetSessionStatus(ctx, "ses", "idle", at) }},
		{"InsertTurn", func() error { return st.InsertTurn(ctx, &TurnRow{ID: "t", SessionID: "s"}) }},
		{"ClaimTurnAndAppendInput", func() error {
			_, err := st.ClaimTurnAndAppendInput(ctx, "ses", at, idGen)
			return err
		}},
		{"FinishTurn", func() error { return st.FinishTurn(ctx, "t", "completed", "", "", "", at) }},
		{"ListQueuedSessionIDs", func() error { _, err := st.ListQueuedSessionIDs(ctx); return err }},
		{"CancelQueued", func() error { _, err := st.CancelQueued(ctx, "ses", "reason", at); return err }},
		{"AppendMessage", func() error { _, err := st.AppendMessage(ctx, &MessageRow{ID: "m"}); return err }},
		{"ListMessages", func() error { _, err := st.ListMessages(ctx, "ses", 0, 0); return err }},
		{"RecoverInterruptedReport", func() error {
			_, err := st.RecoverInterruptedReport(ctx, at, idGen)
			return err
		}},
		{"ListTurns", func() error { _, err := st.ListTurns(ctx, "ses", 0, 0); return err }},
		{"QueuePosition", func() error { _, err := st.QueuePosition(ctx, "ses", "t"); return err }},
		{"SessionUsage", func() error { _, err := st.SessionUsage(ctx, "ses"); return err }},
		{"AppendAuditEvent", func() error { return st.AppendAuditEvent(ctx, AuditEventRow{EventID: "e"}) }},
		{"LastAuditEvent", func() error { _, err := st.LastAuditEvent(ctx); return err }},
		{"ListAuditEvents", func() error { _, err := st.ListAuditEvents(ctx, "", 0, 0); return err }},
		{"AllAuditEvents", func() error { _, err := st.AllAuditEvents(ctx); return err }},
		{"GetIdempotency", func() error { _, err := st.GetIdempotency(ctx, "k"); return err }},
		{"ReserveIdempotency", func() error {
			_, err := st.ReserveIdempotency(ctx, IdempotencyRow{Key: "k"})
			return err
		}},
		{"CompleteIdempotency", func() error {
			_, err := st.CompleteIdempotency(ctx, IdempotencyRow{Key: "k"})
			return err
		}},
		{"ReleaseIdempotency", func() error { return st.ReleaseIdempotency(ctx, IdempotencyRow{Key: "k"}) }},
		{"DeleteIdempotency", func() error { return st.DeleteIdempotency(ctx, "k") }},
	}
	for _, check := range checks {
		if err := check.call(); err == nil {
			t.Fatalf("%s on a closed store returned nil, want error", check.name)
		}
	}
}

func TestClaimTurnRequiresWorkingIDGenerator(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_ids", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	turn := TurnRow{ID: "turn_ids", SessionID: "ses_ids", Input: "work", QueuedAt: at}
	if err := st.InsertTurn(ctx, &turn); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}

	if _, err := st.ClaimTurnAndAppendInput(ctx, "ses_ids", at, nil); err == nil {
		t.Fatal("nil id generator should fail")
	}
	sentinel := errors.New("id generator failed")
	if _, err := st.ClaimTurnAndAppendInput(ctx, "ses_ids", at, func() (string, error) {
		return "", sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("claim error = %v, want sentinel", err)
	}

	// The failed claim must roll back to queued so a retry can claim it.
	claimed, err := st.ClaimTurnAndAppendInput(ctx, "ses_ids", at, func() (string, error) {
		return "msg_retry", nil
	})
	if err != nil || claimed == nil || claimed.ID != "turn_ids" {
		t.Fatalf("retry claim = %+v, %v", claimed, err)
	}
}
