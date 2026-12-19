package cred

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
)

const (
	defaultLeaseTTL = 60 * time.Second
	maxLeaseTTL     = 5 * time.Minute
	maxSecretBytes  = 1 << 20
	maxAuditDetail  = 4 << 10
)

// leaseRecord is the in-memory capability behind a Lease. The secret is kept
// only here and inside short-lived outbound request headers; it is never part
// of Lease, audit details or errors.
type leaseRecord struct {
	lease   Lease
	request LeaseRequest
	config  CredentialConfig
	secret  []byte
	revoked bool
	uses    int64
}

func cloneScopes(in []Scope) []Scope {
	if len(in) == 0 {
		return nil
	}
	out := make([]Scope, len(in))
	for i, s := range in {
		out[i] = Scope{
			Tool:    s.Tool,
			Hosts:   append([]string(nil), s.Hosts...),
			Methods: append([]string(nil), s.Methods...),
			Paths:   append([]string(nil), s.Paths...),
		}
	}
	return out
}

func cloneLease(l Lease) Lease {
	l.Scopes = cloneScopes(l.Scopes)
	return l
}

func (b *BrokerImpl) now() time.Time {
	if b != nil && b.clk != nil {
		return b.clk.Now().UTC()
	}
	return time.Now().UTC()
}

func toolFromPurpose(purpose string) string {
	p := strings.TrimSpace(purpose)
	p = strings.TrimPrefix(p, "tool:")
	return strings.TrimSpace(p)
}

func scopeToolMatches(scopeTool, tool string) bool {
	if tool == "" {
		return false
	}
	if scopeTool == "*" {
		return true
	}
	return scopeTool == tool
}

func configAllowsTool(scopes []Scope, tool string) bool {
	for _, sc := range scopes {
		if scopeToolMatches(sc.Tool, tool) {
			return true
		}
	}
	return false
}

func newLeaseID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("cred: generate lease id: %w", err)
	}
	return "lease_" + hex.EncodeToString(raw[:]), nil
}

// Acquire validates configuration and scope, fetches the secret from the
// vault, persists non-secret lease metadata and returns a short-lived lease.
func (b *BrokerImpl) Acquire(ctx context.Context, req LeaseRequest) (Lease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if b == nil {
		return Lease{}, ErrCredentialInvalid
	}
	req.CredentialID = strings.TrimSpace(req.CredentialID)
	tool := toolFromPurpose(req.Purpose)
	if req.CredentialID == "" || tool == "" || req.TTL < 0 {
		return Lease{}, ErrCredentialInvalid
	}
	cfg, ok := b.config[req.CredentialID]
	if !ok {
		b.auditEvent(ctx, req, "cred.lease.denied", "denied", "credential_not_configured")
		return Lease{}, fmt.Errorf("%w: unknown credential %q", ErrCredentialInvalid, req.CredentialID)
	}
	if !configAllowsTool(cfg.Allow, tool) {
		b.auditEvent(ctx, req, "cred.lease.denied", "denied", "scope_denied")
		return Lease{}, ErrScopeDenied
	}
	if b.vault == nil {
		b.auditEvent(ctx, req, "cred.lease.denied", "error", "vault_unavailable")
		return Lease{}, ErrVaultUnavailable
	}

	ttl := b.config[req.CredentialID].TTL
	if ttl <= 0 {
		ttl = defaultLeaseTTL
	}
	if req.TTL > 0 && req.TTL < ttl {
		ttl = req.TTL
	}
	if ttl > maxLeaseTTL {
		ttl = maxLeaseTTL
	}

	secret, err := b.vault.GetSecret(ctx, cfg.VaultSecret)
	if err != nil {
		b.auditEvent(ctx, req, "cred.lease.denied", "error", "vault_error")
		switch {
		case errors.Is(err, ErrCredentialNotFound),
			errors.Is(err, ErrVaultUnauthorized),
			errors.Is(err, ErrVaultUnavailable),
			errors.Is(err, ErrCredentialInvalid):
			return Lease{}, err
		case ctx.Err() != nil:
			return Lease{}, ctx.Err()
		default:
			return Lease{}, fmt.Errorf("%w: %v", ErrVaultUnavailable, err)
		}
	}
	if len(secret) == 0 || len(secret) > maxSecretBytes {
		clearBytes(secret)
		b.auditEvent(ctx, req, "cred.lease.denied", "error", "secret_invalid")
		return Lease{}, ErrCredentialInvalid
	}

	id, err := newLeaseID()
	if err != nil {
		clearBytes(secret)
		return Lease{}, err
	}
	now := b.now()
	lease := Lease{
		ID:           id,
		CredentialID: cfg.ID,
		ExpiresAt:    now.Add(ttl),
		Scopes:       cloneScopes(cfg.Allow),
	}
	if b.leases != nil {
		if err := b.leases.CreateLease(ctx, &lease, req, cfg.VaultSecret); err != nil {
			clearBytes(secret)
			b.auditEvent(ctx, req, "cred.lease.denied", "error", "lease_store_error")
			return Lease{}, fmt.Errorf("cred: persist lease: %w", err)
		}
	}
	rec := &leaseRecord{lease: lease, request: req, config: cfg, secret: secret}
	b.mu.Lock()
	b.active[lease.ID] = rec
	b.mu.Unlock()
	b.auditEvent(ctx, req, "cred.lease.issued", "ok", map[string]any{
		"lease_id":   lease.ID,
		"tool":       tool,
		"ttl_ms":     ttl.Milliseconds(),
		"expires_at": lease.ExpiresAt.Format(time.RFC3339Nano),
	})
	return cloneLease(lease), nil
}

// Revoke ends a lease immediately, clears its secret and removes the in-memory
// capability. Unknown or already revoked lease IDs are a no-op so cleanup is
// idempotent.
func (b *BrokerImpl) Revoke(ctx context.Context, leaseID string) error {
	if b == nil || strings.TrimSpace(leaseID) == "" {
		return ErrCredentialInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := b.now()
	b.mu.Lock()
	rec := b.active[leaseID]
	if rec == nil {
		b.mu.Unlock()
		return nil
	}
	delete(b.active, leaseID)
	rec.revoked = true
	clearBytes(rec.secret)
	rec.secret = nil
	req := rec.request
	b.mu.Unlock()

	var err error
	if b.leases != nil {
		err = b.leases.RevokeLease(ctx, leaseID, now)
	}
	b.auditEventWithID(ctx, req, leaseID, "cred.lease.revoked", "ok", nil)
	return err
}

// Grants builds a tool-facing capability for the given active leases.
func (b *BrokerImpl) Grants(ctx context.Context, leaseIDs []string) (Grants, error) {
	if b == nil || len(leaseIDs) == 0 {
		return nil, ErrCredentialInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := b.now()
	seen := make(map[string]bool, len(leaseIDs))
	records := make([]*leaseRecord, 0, len(leaseIDs))
	var expired []*leaseRecord

	b.mu.Lock()
	for _, id := range leaseIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		rec := b.active[id]
		if rec == nil || rec.revoked || now.After(rec.lease.ExpiresAt) {
			if rec != nil && !rec.revoked {
				rec.revoked = true
				clearBytes(rec.secret)
				rec.secret = nil
				delete(b.active, id)
				expired = append(expired, rec)
			}
			b.mu.Unlock()
			b.finishExpired(ctx, expired, now)
			return nil, ErrLeaseExpired
		}
		records = append(records, rec)
	}
	b.mu.Unlock()
	if len(records) == 0 {
		return nil, ErrCredentialInvalid
	}
	return &grantSet{broker: b, records: records}, nil
}

func (b *BrokerImpl) finishExpired(ctx context.Context, expired []*leaseRecord, now time.Time) {
	for _, rec := range expired {
		if exp, ok := b.leases.(interface {
			ExpireLease(context.Context, string, time.Time) error
		}); ok {
			_ = exp.ExpireLease(ctx, rec.lease.ID, now)
		} else if b.leases != nil {
			_ = b.leases.RevokeLease(ctx, rec.lease.ID, now)
		}
		b.auditEventWithID(ctx, rec.request, rec.lease.ID, "cred.lease.expired", "ok", nil)
	}
}

func (b *BrokerImpl) recordUse(ctx context.Context, rec *leaseRecord, now time.Time) {
	if b == nil || rec == nil {
		return
	}
	recorder, ok := b.leases.(interface {
		RecordLeaseUse(context.Context, string, time.Time) error
	})
	if !ok {
		return
	}
	_ = recorder.RecordLeaseUse(ctx, rec.lease.ID, now)
}

func (b *BrokerImpl) auditEvent(ctx context.Context, req LeaseRequest, action, outcome string, detail any) {
	b.auditEventWithID(ctx, req, "", action, outcome, detail)
}

func (b *BrokerImpl) auditEventWithID(ctx context.Context, req LeaseRequest, leaseID, action, outcome string, detail any) {
	if b == nil || b.audit == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var payload map[string]any
	switch v := detail.(type) {
	case map[string]any:
		payload = v
	case string:
		payload = map[string]any{"reason": v}
	case nil:
		payload = map[string]any{}
	default:
		payload = map[string]any{"detail": fmt.Sprint(v)}
	}
	if leaseID != "" {
		payload["lease_id"] = leaseID
	}
	if payload["tool"] == nil {
		if tool := toolFromPurpose(req.Purpose); tool != "" {
			payload["tool"] = tool
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > maxAuditDetail {
		raw = []byte(`{}`)
	}
	_ = b.audit.Emit(ctx, audit.Event{
		SessionID:  req.SessionID,
		TurnID:     req.TurnID,
		ToolCallID: req.ToolCallID,
		Actor:      "cred",
		Action:     action,
		Outcome:    outcome,
		Target:     req.CredentialID,
		Detail:     json.RawMessage(raw),
	})
}

func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
