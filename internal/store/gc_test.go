package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func insertGCTurn(t *testing.T, st *Store, id, sessionID, status string, at time.Time) {
	t.Helper()
	if _, err := st.DB().ExecContext(context.Background(), `
		INSERT INTO turns (id, session_id, seq, status, input_text, input_json, queued_at)
		VALUES (?, ?, 1, ?, 'hi', '{}', ?)`,
		id, sessionID, status, FormatTime(at)); err != nil {
		t.Fatalf("insert turn %s: %v", id, err)
	}
}

func TestListGCSessionsFiltersActiveAndRecent(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cutoff := FormatTime(now.Add(-24 * time.Hour))

	rows := []struct {
		id     string
		status string
		age    time.Duration
	}{
		{"ses_idle_old", "idle", 48 * time.Hour},
		{"ses_completed_old", "completed", 25 * time.Hour},
		{"ses_failed_old", "failed", 30 * time.Hour},
		{"ses_cancelled_old", "cancelled", 26 * time.Hour},
		{"ses_running_old", "running", 48 * time.Hour},
		{"ses_paused_old", "paused", 48 * time.Hour},
		{"ses_idle_recent", "idle", 1 * time.Hour},
		{"ses_idle_queued", "idle", 48 * time.Hour},
		{"ses_idle_running_turn", "idle", 48 * time.Hour},
	}
	for _, tc := range rows {
		row := testSessionRow(tc.id, now.Add(-tc.age))
		row.Status = tc.status
		if err := st.InsertSession(ctx, row); err != nil {
			t.Fatalf("InsertSession %s: %v", tc.id, err)
		}
	}
	insertGCTurn(t, st, "turn_queued", "ses_idle_queued", "queued", now.Add(-48*time.Hour))
	insertGCTurn(t, st, "turn_running", "ses_idle_running_turn", "running", now.Add(-48*time.Hour))

	got, err := st.ListGCSessions(ctx, cutoff)
	if err != nil {
		t.Fatalf("ListGCSessions: %v", err)
	}
	want := map[string]bool{
		"ses_failed_old":    true,
		"ses_idle_old":      true,
		"ses_completed_old": true,
		"ses_cancelled_old": true,
	}
	if len(got) != len(want) {
		t.Fatalf("ListGCSessions returned %d candidates %+v, want %d", len(got), got, len(want))
	}
	for i, c := range got {
		if !want[c.ID] {
			t.Errorf("unexpected candidate %q", c.ID)
		}
		if i > 0 && c.UpdatedAt < got[i-1].UpdatedAt {
			t.Errorf("candidates not ordered oldest first: %+v", got)
		}
	}

	if none, err := st.ListGCSessions(ctx, FormatTime(now.Add(-72*time.Hour))); err != nil || len(none) != 0 {
		t.Fatalf("ListGCSessions(future cutoff) = %+v, %v; want none", none, err)
	}
}

func TestPurgeSessionCascadesAndRetainsComplianceRecords(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	cutoff := FormatTime(now.Add(-24 * time.Hour))

	row := testSessionRow("ses_old", old)
	if err := st.InsertSession(ctx, row); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	insertGCTurn(t, st, "turn_old", "ses_old", "completed", old)
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO messages (id, session_id, turn_id, seq, role, content, tool_calls_json, created_at)
		VALUES ('msg_old', 'ses_old', 'turn_old', 1, 'assistant', 'hi', '[]', ?)`,
		FormatTime(old)); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO tool_calls (id, session_id, turn_id, message_id, name, arguments_json, status, created_at)
		VALUES ('call_old', 'ses_old', 'turn_old', 'msg_old', 'read_file', '{}', 'succeeded', ?)`,
		FormatTime(old)); err != nil {
		t.Fatalf("insert tool call: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO sandbox_runs (id, tool_call_id, pid, pgid, status, started_at)
		VALUES ('sbx_old', 'call_old', 1, 1, 'exited', ?)`, FormatTime(old)); err != nil {
		t.Fatalf("insert sandbox run: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO provider_calls (id, session_id, turn_id, provider, model, request_json, status, created_at)
		VALUES ('pc_old', 'ses_old', 'turn_old', 'openai', 'test', '{}', 'succeeded', ?)`,
		FormatTime(old)); err != nil {
		t.Fatalf("insert provider call: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO audit_events (event_id, ts, session_id, actor, action, outcome, prev_hash, hash)
		VALUES ('evt_old', ?, 'ses_old', 'test', 'session.create', 'ok', 'prev', 'hash-old')`,
		FormatTime(old)); err != nil {
		t.Fatalf("insert audit event: %v", err)
	}
	if err := st.CreateCredentialLease(ctx, CredentialLeaseRow{
		ID:              "lease_old",
		SessionID:       "ses_old",
		CredentialID:    "github",
		VaultSecretName: "nexus/github",
		Purpose:         "tool:http_request",
		Status:          "revoked",
		IssuedAt:        FormatTime(old),
		ExpiresAt:       FormatTime(old.Add(time.Minute)),
	}); err != nil {
		t.Fatalf("CreateCredentialLease: %v", err)
	}

	counts, err := st.CountSessionData(ctx, "ses_old")
	if err != nil {
		t.Fatalf("CountSessionData: %v", err)
	}
	wantCounts := SessionDataCounts{Turns: 1, Messages: 1, ToolCalls: 1, SandboxRuns: 1, ProviderCalls: 1}
	if counts != wantCounts {
		t.Fatalf("CountSessionData = %+v, want %+v", counts, wantCounts)
	}

	purged, gotCounts, err := st.PurgeSession(ctx, "ses_old", cutoff)
	if err != nil {
		t.Fatalf("PurgeSession: %v", err)
	}
	if !purged || gotCounts != wantCounts {
		t.Fatalf("PurgeSession = purged=%t counts=%+v, want true %+v", purged, gotCounts, wantCounts)
	}
	if _, err := st.GetSession(ctx, "ses_old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSession after purge err = %v, want ErrNotFound", err)
	}
	for _, table := range []string{"turns", "messages", "tool_calls", "sandbox_runs", "provider_calls"} {
		var n int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s rows after purge = %d, want 0", table, n)
		}
	}
	var audits, leases int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events WHERE session_id='ses_old'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Errorf("audit rows after purge = %d, want 1", audits)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM credential_leases WHERE session_id='ses_old'`).Scan(&leases); err != nil {
		t.Fatal(err)
	}
	if leases != 1 {
		t.Errorf("credential lease rows after purge = %d, want 1", leases)
	}

	if again, counts, err := st.PurgeSession(ctx, "ses_old", cutoff); err != nil || again || counts != (SessionDataCounts{}) {
		t.Fatalf("second PurgeSession = %t, %+v, %v; want false, zero, nil", again, counts, err)
	}
}

func TestPurgeSessionRefusesActiveAndRecentSessions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	cutoff := FormatTime(now.Add(-24 * time.Hour))

	for _, tc := range []struct {
		id     string
		status string
		at     time.Time
	}{
		{"ses_running", "running", old},
		{"ses_paused", "paused", old},
		{"ses_recent", "idle", now.Add(-time.Hour)},
		{"ses_queued", "idle", old},
	} {
		row := testSessionRow(tc.id, tc.at)
		row.Status = tc.status
		if err := st.InsertSession(ctx, row); err != nil {
			t.Fatalf("InsertSession %s: %v", tc.id, err)
		}
	}
	insertGCTurn(t, st, "turn_queued_guard", "ses_queued", "queued", old)

	for _, id := range []string{"ses_running", "ses_paused", "ses_recent", "ses_queued"} {
		purged, counts, err := st.PurgeSession(ctx, id, cutoff)
		if err != nil {
			t.Fatalf("PurgeSession(%s): %v", id, err)
		}
		if purged || counts != (SessionDataCounts{}) {
			t.Errorf("PurgeSession(%s) = %t, %+v; want false and zero counts", id, purged, counts)
		}
		if _, err := st.GetSession(ctx, id); err != nil {
			t.Errorf("GetSession(%s) after refused purge: %v", id, err)
		}
	}
}

func TestDeleteExpiredIdempotency(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stamp := FormatTime(now)
	rows := []struct {
		key     string
		expires time.Time
		state   string
	}{
		{"expired_complete", now.Add(-time.Minute), IdempotencyComplete},
		{"expired_pending", now, IdempotencyPending},
		{"fresh", now.Add(time.Minute), IdempotencyComplete},
	}
	for _, r := range rows {
		if _, err := st.DB().ExecContext(ctx, `
			INSERT INTO idempotency_keys
				(key, method, path, request_hash, response_code, response_body, created_at, expires_at, state)
			VALUES (?, 'POST', '/v1/sessions', 'h', 201, '{}', ?, ?, ?)`,
			r.key, FormatTime(now.Add(-2*time.Hour)), FormatTime(r.expires), r.state); err != nil {
			t.Fatalf("insert idempotency %s: %v", r.key, err)
		}
	}

	n, err := st.CountExpiredIdempotency(ctx, stamp)
	if err != nil || n != 2 {
		t.Fatalf("CountExpiredIdempotency = %d, %v; want 2, nil", n, err)
	}
	deleted, err := st.DeleteExpiredIdempotency(ctx, stamp)
	if err != nil || deleted != 2 {
		t.Fatalf("DeleteExpiredIdempotency = %d, %v; want 2, nil", deleted, err)
	}
	var remaining int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM idempotency_keys`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining idempotency rows = %d, want 1", remaining)
	}
	if _, err := st.GetIdempotency(ctx, "fresh"); err != nil {
		t.Fatalf("fresh key was removed: %v", err)
	}
	if again, err := st.DeleteExpiredIdempotency(ctx, stamp); err != nil || again != 0 {
		t.Fatalf("second DeleteExpiredIdempotency = %d, %v; want 0, nil", again, err)
	}
}
