package store

import (
	"context"
	"fmt"
)

// CredentialLeaseRow is the persisted, non-secret metadata of one lease.
// Secret values never enter SQLite; only the vault secret name is stored.
type CredentialLeaseRow struct {
	ID              string
	SessionID       string
	TurnID          string
	ToolCallID      string
	CredentialID    string
	VaultSecretName string
	Purpose         string
	Status          string
	IssuedAt        string
	ExpiresAt       string
	RevokedAt       string
	UseCount        int64
	LastUsedAt      string
}

// CreateCredentialLease inserts an active lease row.
func (s *Store) CreateCredentialLease(ctx context.Context, r CredentialLeaseRow) error {
	if r.Status == "" {
		r.Status = "active"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO credential_leases (
			id, session_id, turn_id, tool_call_id, credential_id,
			vault_secret_name, purpose, status, issued_at, expires_at,
			use_count
		) VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.SessionID, r.TurnID, r.ToolCallID, r.CredentialID,
		r.VaultSecretName, r.Purpose, r.Status, r.IssuedAt, r.ExpiresAt,
		r.UseCount,
	)
	if err != nil {
		return fmt.Errorf("store: create credential lease: %w", err)
	}
	return nil
}

// RecordCredentialLeaseUse increments use metadata for an active lease and
// marks it used. Terminal rows are left untouched.
func (s *Store) RecordCredentialLeaseUse(ctx context.Context, leaseID, at string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE credential_leases
		SET status = CASE WHEN status = 'active' THEN 'used' ELSE status END,
		    use_count = use_count + 1,
		    last_used_at = ?
		WHERE id = ? AND status IN ('active', 'used')`, at, leaseID)
	if err != nil {
		return fmt.Errorf("store: record credential lease use: %w", err)
	}
	return nil
}

// ExpireCredentialLease marks one active lease expired.
func (s *Store) ExpireCredentialLease(ctx context.Context, leaseID, at string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE credential_leases
		SET status = 'expired', revoked_at = ?
		WHERE id = ? AND status IN ('active', 'used')`, at, leaseID)
	if err != nil {
		return fmt.Errorf("store: expire credential lease: %w", err)
	}
	return nil
}

// RevokeCredentialLease marks an active or used lease revoked. The operation
// is idempotent for already-terminal rows.
func (s *Store) RevokeCredentialLease(ctx context.Context, leaseID, at string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE credential_leases
		SET status = 'revoked', revoked_at = ?
		WHERE id = ? AND status IN ('active', 'used')`, at, leaseID)
	if err != nil {
		return fmt.Errorf("store: revoke credential lease: %w", err)
	}
	return nil
}

// ExpireCredentialLeases closes all active leases at startup recovery or
// periodic cleanup and returns the number of affected rows.
func (s *Store) ExpireCredentialLeases(ctx context.Context, at string) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE credential_leases
		SET status = 'expired', revoked_at = ?
		WHERE status = 'active'`, at)
	if err != nil {
		return 0, fmt.Errorf("store: expire credential leases: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: expire credential leases rows: %w", err)
	}
	return int(n), nil
}
