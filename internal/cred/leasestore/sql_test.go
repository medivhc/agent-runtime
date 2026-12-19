package leasestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/store"
)

func TestStoreLeaseLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	ls := New(st)
	lease := &cred.Lease{
		ID:           "lease_1",
		CredentialID: "github",
		ExpiresAt:    time.Now().UTC().Add(time.Minute),
	}
	req := cred.LeaseRequest{
		SessionID: "ses_1",
		Purpose:   "tool:http_request",
	}
	if err := ls.CreateLease(ctx, lease, req, "nexus/github-token"); err != nil {
		t.Fatalf("CreateLease: %v", err)
	}
	if err := ls.RecordLeaseUse(ctx, lease.ID, time.Now().UTC()); err != nil {
		t.Fatalf("RecordLeaseUse: %v", err)
	}
	if err := ls.RevokeLease(ctx, lease.ID, time.Now().UTC()); err != nil {
		t.Fatalf("RevokeLease: %v", err)
	}
	if n, err := ls.ExpireActive(ctx, time.Now().UTC()); err != nil || n != 0 {
		t.Fatalf("ExpireActive = %d, %v; want 0, nil", n, err)
	}
	if err := ls.CreateLease(ctx, &cred.Lease{ID: "lease_2", CredentialID: "github", ExpiresAt: lease.ExpiresAt}, req, "nexus/github-token"); err != nil {
		t.Fatal(err)
	}
	if n, err := ls.ExpireActive(ctx, time.Now().UTC()); err != nil || n != 1 {
		t.Fatalf("ExpireActive = %d, %v; want 1, nil", n, err)
	}
	if err := ls.CreateLease(ctx, nil, req, "x"); err == nil {
		t.Fatal("CreateLease(nil) succeeded")
	}
	var zero Store
	if _, err := zero.ExpireActive(ctx, time.Now()); err == nil {
		t.Fatal("zero store succeeded")
	}
}
