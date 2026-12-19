package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

func seedGCData(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	fresh := now.Add(-1 * time.Hour)
	insertSession := func(id, status string, at time.Time) {
		if err := st.InsertSession(ctx, store.SessionRow{
			ID:           id,
			Title:        "gc test",
			Status:       status,
			Provider:     "openai",
			Model:        "test",
			Workspace:    "/tmp/ws",
			ClientID:     "default",
			MetadataJSON: "{}",
			CreatedAt:    store.FormatTime(at),
			UpdatedAt:    store.FormatTime(at),
		}); err != nil {
			t.Fatalf("insert session %s: %v", id, err)
		}
	}
	insertSession("ses_gc_old", "idle", old)
	insertSession("ses_gc_recent", "idle", fresh)
	insertSession("ses_gc_running", "running", old)
	insertSession("ses_gc_queued", "idle", old)

	oldStamp := store.FormatTime(old)
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO turns (id, session_id, seq, status, input_text, input_json, queued_at)
		VALUES ('turn_gc_old', 'ses_gc_old', 1, 'completed', 'hi', '{}', ?),
		       ('turn_gc_queued', 'ses_gc_queued', 1, 'queued', 'wait', '{}', ?)`,
		oldStamp, oldStamp); err != nil {
		t.Fatalf("insert turns: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO messages (id, session_id, turn_id, seq, role, content, tool_calls_json, created_at)
		VALUES ('msg_gc_old', 'ses_gc_old', 'turn_gc_old', 1, 'assistant', 'hi', '[]', ?)`,
		oldStamp); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO tool_calls (id, session_id, turn_id, message_id, name, arguments_json, status, created_at)
		VALUES ('call_gc_old', 'ses_gc_old', 'turn_gc_old', 'msg_gc_old', 'read_file', '{}', 'succeeded', ?)`,
		oldStamp); err != nil {
		t.Fatalf("insert tool call: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO sandbox_runs (id, tool_call_id, pid, pgid, status, started_at)
		VALUES ('sbx_gc_old', 'call_gc_old', 1, 1, 'exited', ?)`, oldStamp); err != nil {
		t.Fatalf("insert sandbox run: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO provider_calls (id, session_id, turn_id, provider, model, request_json, status, created_at)
		VALUES ('pc_gc_old', 'ses_gc_old', 'turn_gc_old', 'openai', 'test', '{}', 'succeeded', ?)`,
		oldStamp); err != nil {
		t.Fatalf("insert provider call: %v", err)
	}
	if err := st.CreateCredentialLease(ctx, store.CredentialLeaseRow{
		ID:              "lease_gc_old",
		SessionID:       "ses_gc_old",
		CredentialID:    "github",
		VaultSecretName: "nexus/github",
		Purpose:         "tool:http_request",
		Status:          "revoked",
		IssuedAt:        oldStamp,
		ExpiresAt:       store.FormatTime(old.Add(time.Minute)),
	}); err != nil {
		t.Fatalf("credential lease: %v", err)
	}
	for _, row := range []struct {
		key     string
		expires time.Time
		state   string
	}{
		{"gc_expired", now.Add(-time.Minute), store.IdempotencyComplete},
		{"gc_fresh", now.Add(time.Hour), store.IdempotencyComplete},
	} {
		if _, err := st.DB().ExecContext(ctx, `
			INSERT INTO idempotency_keys
				(key, method, path, request_hash, response_code, response_body, created_at, expires_at, state)
			VALUES (?, 'POST', '/v1/sessions', 'h', 201, '{}', ?, ?, ?)`,
			row.key, oldStamp, store.FormatTime(row.expires), row.state); err != nil {
			t.Fatalf("insert idempotency %s: %v", row.key, err)
		}
	}

	logger := audit.NewLogger(st, tools.BasicRedactor{})
	if err := logger.Emit(ctx, audit.Event{
		Time:      now,
		SessionID: "ses_gc_old",
		Actor:     "test",
		Action:    "session.create",
		Outcome:   "ok",
		Target:    "ses_gc_old",
	}); err != nil {
		t.Fatalf("seed audit event: %v", err)
	}
}

func openGCStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestGCRemovesRetainedSessionsAndExpiredIdempotency(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")
	dir := t.TempDir()
	seedGCData(t, dir)

	stdout, stderr, err := runCLICapture(t,
		"gc", "--data-dir", dir, "--session-retention", "24h", "--json")
	if err != nil {
		t.Fatalf("gc failed: %v (stderr=%s)", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("gc stderr = %q, want empty", stderr)
	}
	var report gcReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode gc report: %v\n%s", err, stdout)
	}
	if report.DryRun {
		t.Fatal("report.DryRun = true, want false")
	}
	if report.SessionsRemoved != 1 || len(report.SessionIDs) != 1 || report.SessionIDs[0] != "ses_gc_old" {
		t.Fatalf("sessions = %d %v, want [ses_gc_old]", report.SessionsRemoved, report.SessionIDs)
	}
	if report.TurnsRemoved != 1 || report.MessagesRemoved != 1 || report.ToolCallsRemoved != 1 ||
		report.SandboxRunsRemoved != 1 || report.ProviderCallsRemoved != 1 {
		t.Fatalf("child counts = %+v, want all 1", report)
	}
	if report.IdempotencyKeysRemoved != 1 {
		t.Fatalf("idempotency keys removed = %d, want 1", report.IdempotencyKeysRemoved)
	}

	ctx := context.Background()
	st := openGCStore(t, dir)
	for _, id := range []string{"ses_gc_recent", "ses_gc_running", "ses_gc_queued"} {
		if _, err := st.GetSession(ctx, id); err != nil {
			t.Errorf("protected session %s missing: %v", id, err)
		}
	}
	if _, err := st.GetSession(ctx, "ses_gc_old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old session err = %v, want ErrNotFound", err)
	}
	var oldTurns, oldMessages, oldToolCalls, oldSandbox, oldProvider int
	for table, dst := range map[string]*int{
		"turns":          &oldTurns,
		"messages":       &oldMessages,
		"tool_calls":     &oldToolCalls,
		"sandbox_runs":   &oldSandbox,
		"provider_calls": &oldProvider,
	} {
		query := `SELECT COUNT(*) FROM ` + table
		if table == "turns" {
			query = `SELECT COUNT(*) FROM turns WHERE session_id='ses_gc_old'`
		} else if table == "messages" {
			query = `SELECT COUNT(*) FROM messages WHERE session_id='ses_gc_old'`
		} else if table == "tool_calls" {
			query = `SELECT COUNT(*) FROM tool_calls WHERE session_id='ses_gc_old'`
		} else if table == "provider_calls" {
			query = `SELECT COUNT(*) FROM provider_calls WHERE session_id='ses_gc_old'`
		} else if table == "sandbox_runs" {
			query = `SELECT COUNT(*) FROM sandbox_runs`
		}
		if err := st.DB().QueryRowContext(ctx, query).Scan(dst); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if *dst != 0 {
			t.Errorf("%s rows for purged session = %d, want 0", table, *dst)
		}
	}

	var leases int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM credential_leases WHERE session_id='ses_gc_old'`).Scan(&leases); err != nil {
		t.Fatal(err)
	}
	if leases != 1 {
		t.Fatalf("credential lease rows after gc = %d, want 1", leases)
	}
	if _, err := st.GetIdempotency(ctx, "gc_fresh"); err != nil {
		t.Fatalf("fresh idempotency key removed: %v", err)
	}
	if _, err := st.GetIdempotency(ctx, "gc_expired"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired idempotency key err = %v, want ErrNotFound", err)
	}

	logger := audit.NewLogger(st, tools.BasicRedactor{})
	res, err := logger.Verify(ctx)
	if err != nil || !res.OK || res.Checked != 3 {
		t.Fatalf("audit verify = %+v, %v; want OK with 3 events", res, err)
	}
	events, err := logger.List(ctx, audit.Filter{Limit: 10})
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	actions := make([]string, 0, len(events))
	for _, ev := range events {
		actions = append(actions, ev.Action)
	}
	if strings.Join(actions, ",") != "session.create,session.delete,gc.run" {
		t.Fatalf("audit actions = %v, want session.create,session.delete,gc.run", actions)
	}
}

func TestGCDryRunWritesNothing(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")
	dir := t.TempDir()
	seedGCData(t, dir)

	stdout, stderr, err := runCLICapture(t,
		"gc", "--data-dir", dir, "--session-retention", "24h", "--dry-run", "--json")
	if err != nil {
		t.Fatalf("gc dry-run failed: %v (stderr=%s)", err, stderr)
	}
	var report gcReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode gc report: %v\n%s", err, stdout)
	}
	if !report.DryRun || report.SessionsRemoved != 1 || report.IdempotencyKeysRemoved != 1 ||
		len(report.SessionIDs) != 1 || report.SessionIDs[0] != "ses_gc_old" {
		t.Fatalf("dry-run report = %+v", report)
	}

	ctx := context.Background()
	st := openGCStore(t, dir)
	if _, err := st.GetSession(ctx, "ses_gc_old"); err != nil {
		t.Fatalf("dry-run removed session: %v", err)
	}
	if _, err := st.GetIdempotency(ctx, "gc_expired"); err != nil {
		t.Fatalf("dry-run removed idempotency key: %v", err)
	}
	var audits int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit events after dry-run = %d, want 1 (no writes)", audits)
	}
}

func TestGCHumanOutputAndIdempotencyToggle(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")
	dir := t.TempDir()
	seedGCData(t, dir)

	stdout, stderr, err := runCLICapture(t,
		"gc", "--data-dir", dir, "--session-retention", "24h", "--idempotency=false")
	if err != nil {
		t.Fatalf("gc failed: %v (stderr=%s)", err, stderr)
	}
	if !strings.Contains(stdout, "removed 1 session(s) and 0 expired idempotency key(s)") {
		t.Fatalf("stdout missing summary:\n%s", stdout)
	}
	if !strings.Contains(stdout, "session_ids: ses_gc_old") ||
		!strings.Contains(stdout, "audit: retained") {
		t.Fatalf("stdout missing detail:\n%s", stdout)
	}
	ctx := context.Background()
	st := openGCStore(t, dir)
	if _, err := st.GetIdempotency(ctx, "gc_expired"); err != nil {
		t.Fatalf("--idempotency=false removed expired key: %v", err)
	}
}

func TestGCArgumentValidation(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"negative retention", []string{"gc", "--session-retention=-1h"}, "--session-retention must be >= 0"},
		{"unexpected args", []string{"gc", "extra"}, "gc: unexpected arguments"},
		{"unknown flag", []string{"gc", "--bogus"}, "flag provided but not defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, _, err := runCLICapture(t, tc.args...)
			if err == nil {
				t.Fatalf("%s returned nil error", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s error = %q, want contains %q", tc.name, err, tc.want)
			}
			if stdout != "" {
				t.Fatalf("%s stdout = %q, want empty", tc.name, stdout)
			}
		})
	}
}
