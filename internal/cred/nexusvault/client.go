// Package nexusvault talks to the nexus daemon's VaultService over Connect.
package nexusvault

import (
	"context"
	"net/http"
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/errs"
)

// NexusConfig configures the local nexus vault adapter.
type NexusConfig struct {
	Home       string
	Addr       string
	HTTPClient *http.Client
	Timeout    time.Duration
}

// NexusVault is the nexus-backed Vault implementation.
type NexusVault struct {
	cfg NexusConfig
}

// NewNexusVault builds the adapter.
func NewNexusVault(cfg NexusConfig) (*NexusVault, error) {
	return nil, errs.ErrNotImplemented
}

// GetSecret fetches one secret by name.
func (v *NexusVault) GetSecret(ctx context.Context, name string) ([]byte, error) {
	return nil, errs.ErrNotImplemented
}

// ListSecrets lists secret names, never values.
func (v *NexusVault) ListSecrets(ctx context.Context) ([]string, error) {
	return nil, errs.ErrNotImplemented
}

var _ cred.Vault = (*NexusVault)(nil)
