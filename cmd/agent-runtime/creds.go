package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/cred/leasestore"
	"github.com/medivhc/agent-runtime/internal/cred/nexusvault"
	"github.com/medivhc/agent-runtime/internal/store"
)

// buildVault constructs the configured secret source when credentials or a
// vault-backed provider key need it. With no secret consumers the returned
// vault is nil and no nexus files are touched.
func buildVault(cfg *config.Config) (cred.Vault, error) {
	if cfg == nil {
		return nil, nil
	}
	if len(cfg.Credentials) == 0 && cfg.Provider.APIKey.Source != "vault" {
		return nil, nil
	}
	typ := strings.TrimSpace(strings.ToLower(cfg.Vault.Type))
	if typ == "" {
		typ = "nexus"
	}
	switch typ {
	case "nexus":
		v, err := nexusvault.NewNexusVault(nexusvault.NexusConfig{
			Home:    cfg.Vault.NexusHome,
			Timeout: cfg.Vault.Timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("vault: %w", err)
		}
		return v, nil
	default:
		return nil, fmt.Errorf("vault: unsupported type %q", cfg.Vault.Type)
	}
}

// buildBroker wires the credential broker when at least one credential is
// configured. The returned nil broker means no credential is available.
func buildBroker(cfg *config.Config, st *store.Store, logger audit.Logger, clk clock.Clock, vault cred.Vault) cred.Broker {
	if cfg == nil || len(cfg.Credentials) == 0 {
		return nil
	}
	var leases cred.LeaseStore
	if st != nil {
		leases = leasestore.New(st)
	}
	return cred.NewBroker(cfg.Credentials, vault, leases, logger, clk)
}

// loadVaultSecret reads one provider key from the vault, clears the byte slice
// after converting it to a string, and never logs the value.
func loadVaultSecret(ctx context.Context, vault cred.Vault, name string) (string, error) {
	if vault == nil {
		return "", fmt.Errorf("vault is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := vault.GetSecret(ctx, name)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	for i := range raw {
		raw[i] = 0
	}
	if value == "" {
		return "", cred.ErrCredentialInvalid
	}
	return value, nil
}
