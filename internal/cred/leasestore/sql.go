// Package leasestore adapts the SQLite store to cred.LeaseStore without
// coupling the cred broker to persistence details.
package leasestore

import (
	"context"
	"errors"
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/store"
)

// Store persists lease metadata in credential_leases.
type Store struct {
	st *store.Store
}

// New builds the adapter.
func New(st *store.Store) *Store {
	return &Store{st: st}
}

// CreateLease persists one active lease.
func (s *Store) CreateLease(ctx context.Context, lease *cred.Lease, req cred.LeaseRequest, vaultSecretName string) error {
	if s == nil || s.st == nil || lease == nil {
		return errors.New("leasestore: nil store or lease")
	}
	now := time.Now().UTC()
	return s.st.CreateCredentialLease(ctx, store.CredentialLeaseRow{
		ID:              lease.ID,
		SessionID:       req.SessionID,
		TurnID:          req.TurnID,
		ToolCallID:      req.ToolCallID,
		CredentialID:    lease.CredentialID,
		VaultSecretName: vaultSecretName,
		Purpose:         req.Purpose,
		Status:          "active",
		IssuedAt:        store.FormatTime(now),
		ExpiresAt:       store.FormatTime(lease.ExpiresAt),
	})
}

// RevokeLease marks a lease revoked.
func (s *Store) RevokeLease(ctx context.Context, leaseID string, at time.Time) error {
	if s == nil || s.st == nil {
		return errors.New("leasestore: nil store")
	}
	return s.st.RevokeCredentialLease(ctx, leaseID, store.FormatTime(at))
}

// RecordLeaseUse updates use_count/last_used_at and marks the lease used.
func (s *Store) RecordLeaseUse(ctx context.Context, leaseID string, at time.Time) error {
	if s == nil || s.st == nil {
		return errors.New("leasestore: nil store")
	}
	return s.st.RecordCredentialLeaseUse(ctx, leaseID, store.FormatTime(at))
}

// ExpireLease marks one lease expired.
func (s *Store) ExpireLease(ctx context.Context, leaseID string, at time.Time) error {
	if s == nil || s.st == nil {
		return errors.New("leasestore: nil store")
	}
	return s.st.ExpireCredentialLease(ctx, leaseID, store.FormatTime(at))
}

// ExpireActive closes all active leases and returns how many were changed.
func (s *Store) ExpireActive(ctx context.Context, at time.Time) (int, error) {
	if s == nil || s.st == nil {
		return 0, errors.New("leasestore: nil store")
	}
	return s.st.ExpireCredentialLeases(ctx, store.FormatTime(at))
}

var _ cred.LeaseStore = (*Store)(nil)
