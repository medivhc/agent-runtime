package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func mustTime(t *testing.T, raw string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("parse time %q: %v", raw, err)
	}
	return v
}

func TestCredentialLeaseMetadataLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	row := CredentialLeaseRow{
		ID:              "lease_1",
		SessionID:       "ses_1",
		TurnID:          "turn_1",
		ToolCallID:      "call_1",
		CredentialID:    "github",
		VaultSecretName: "nexus/github-token",
		Purpose:         "tool:http_request",
		IssuedAt:        FormatTime(mustTime(t, "2026-12-19T10:00:00Z")),
		ExpiresAt:       FormatTime(mustTime(t, "2026-12-19T10:01:00Z")),
	}
	if err := st.CreateCredentialLease(ctx, row); err != nil {
		t.Fatalf("CreateCredentialLease: %v", err)
	}
	if err := st.RecordCredentialLeaseUse(ctx, "lease_1", FormatTime(mustTime(t, "2026-12-19T10:00:10Z"))); err != nil {
		t.Fatalf("RecordCredentialLeaseUse: %v", err)
	}
	if err := st.RevokeCredentialLease(ctx, "lease_1", FormatTime(mustTime(t, "2026-12-19T10:00:20Z"))); err != nil {
		t.Fatalf("RevokeCredentialLease: %v", err)
	}

	var status string
	var useCount int
	var lastUsed, revokedAt string
	if err := st.db.QueryRowContext(ctx, `
		SELECT status, use_count, last_used_at, revoked_at
		FROM credential_leases WHERE id = 'lease_1'`).Scan(&status, &useCount, &lastUsed, &revokedAt); err != nil {
		t.Fatalf("query lease: %v", err)
	}
	if status != "revoked" || useCount != 1 || lastUsed == "" || revokedAt == "" {
		t.Fatalf("lease row = status=%q use=%d last=%q revoked=%q", status, useCount, lastUsed, revokedAt)
	}

	// Terminal rows are not reactivated by use recording; active rows expire.
	if err := st.RecordCredentialLeaseUse(ctx, "lease_1", FormatTime(mustTime(t, "2026-12-19T10:00:30Z"))); err != nil {
		t.Fatalf("RecordCredentialLeaseUse terminal: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT use_count FROM credential_leases WHERE id = 'lease_1'`).Scan(&useCount); err != nil {
		t.Fatal(err)
	}
	if useCount != 1 {
		t.Fatalf("terminal use_count = %d, want 1", useCount)
	}

	row.ID = "lease_2"
	if err := st.CreateCredentialLease(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := st.ExpireCredentialLease(ctx, "lease_2", FormatTime(mustTime(t, "2026-12-19T10:02:00Z"))); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT status FROM credential_leases WHERE id = 'lease_2'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "expired" {
		t.Fatalf("lease_2 status = %q, want expired", status)
	}
	n, err := st.ExpireCredentialLeases(ctx, FormatTime(mustTime(t, "2026-12-19T10:03:00Z")))
	if err != nil || n != 0 {
		t.Fatalf("ExpireCredentialLeases = %d, %v; want 0, nil", n, err)
	}
}
