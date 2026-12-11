// Package cred implements credential leases and credential-injecting egress.
package cred

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/errs"
)

// Credential errors are intentionally distinct so callers can fail closed
// and audit the reason without ever seeing a secret value.
var (
	ErrCredentialNotFound = errors.New("cred: credential not found in vault")
	ErrVaultUnauthorized  = errors.New("cred: vault rejected the request")
	ErrVaultUnavailable   = errors.New("cred: vault unavailable")
	ErrCredentialInvalid  = errors.New("cred: invalid credential request")
	ErrLeaseExpired       = errors.New("cred: lease expired or revoked")
	ErrScopeDenied        = errors.New("cred: target outside lease scope")
)

// Vault is the secret source. The nexus adapter implements it.
type Vault interface {
	GetSecret(ctx context.Context, name string) ([]byte, error)
	ListSecrets(ctx context.Context) ([]string, error)
}

// Broker issues short-lived leases and builds tool-facing grants.
type Broker interface {
	Acquire(ctx context.Context, req LeaseRequest) (Lease, error)
	Revoke(ctx context.Context, leaseID string) error
	Grants(ctx context.Context, leaseIDs []string) (Grants, error)
}

// LeaseRequest asks for one configured credential.
type LeaseRequest struct {
	SessionID    string
	TurnID       string
	ToolCallID   string
	CredentialID string
	Purpose      string
	TTL          time.Duration
}

// Lease is the non-secret capability record.
type Lease struct {
	ID           string
	CredentialID string
	ExpiresAt    time.Time
	Scopes       []Scope
}

// Scope restricts where a credential may be used.
type Scope struct {
	Tool    string
	Hosts   []string
	Methods []string
	Paths   []string
}

// Grants is the tool-facing capability. It never exposes the secret value.
type Grants interface {
	Do(ctx context.Context, req *http.Request) (*http.Response, error)
	// Env is opt-in ambient injection. It is disabled by default.
	Env(ctx context.Context, name string) (string, error)
	Close() error
}

// CredentialConfig is one logical credential from config.
type CredentialConfig struct {
	ID             string
	VaultSecret    string
	Header         string
	Prefix         string
	TTL            time.Duration
	Allow          []Scope
	AllowAmbient   bool
	AllowPrivateIP bool
}

// LeaseStore persists lease metadata (never secret values).
type LeaseStore interface {
	CreateLease(ctx context.Context, lease *Lease, req LeaseRequest, vaultSecretName string) error
	RevokeLease(ctx context.Context, leaseID string, at time.Time) error
	ExpireActive(ctx context.Context, at time.Time) (int, error)
}

// BrokerImpl is the Broker implementation.
type BrokerImpl struct {
	config map[string]CredentialConfig
	vault  Vault
	leases LeaseStore
	audit  audit.Logger
	clk    clock.Clock
}

// NewBroker builds the credential broker.
func NewBroker(config map[string]CredentialConfig, vault Vault, leases LeaseStore, logger audit.Logger, clk clock.Clock) *BrokerImpl {
	return &BrokerImpl{
		config: config,
		vault:  vault,
		leases: leases,
		audit:  logger,
		clk:    clk,
	}
}

// Acquire validates scope and creates a short-lived lease.
func (b *BrokerImpl) Acquire(ctx context.Context, req LeaseRequest) (Lease, error) {
	return Lease{}, errs.ErrNotImplemented
}

// Revoke ends a lease immediately.
func (b *BrokerImpl) Revoke(ctx context.Context, leaseID string) error {
	return errs.ErrNotImplemented
}

// Grants builds tool-facing capabilities for the given leases.
func (b *BrokerImpl) Grants(ctx context.Context, leaseIDs []string) (Grants, error) {
	return nil, errs.ErrNotImplemented
}

var _ Broker = (*BrokerImpl)(nil)
