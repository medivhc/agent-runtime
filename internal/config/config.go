// Package config loads and validates runtime configuration.
package config

import (
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/errs"
)

// Config is the root runtime configuration.
type Config struct {
	Listen        string
	DataDir       string
	WorkspaceRoot string
	Provider      ProviderConfig
	Sandbox       SandboxConfig
	Credentials   map[string]cred.CredentialConfig
	Vault         VaultConfig
	Limits        LimitsConfig
}

// ProviderConfig configures the model adapter.
type ProviderConfig struct {
	Type       string
	BaseURL    string
	Model      string
	APIKey     APIKeyConfig
	Timeout    time.Duration
	MaxRetries int
}

// APIKeyConfig selects where the provider key comes from.
type APIKeyConfig struct {
	Source      string // "env" | "vault"
	Env         string
	VaultSecret string
}

// SandboxConfig configures process isolation.
type SandboxConfig struct {
	Enabled          bool
	MaxTimeout       time.Duration
	MemoryBytes      int64
	CPUSeconds       int64
	MaxProcesses     int
	MaxOutputBytes   int64
	MaxFileBytes     int64
	Landlock         string // "off" | "auto" | "require"
	CommandAllowlist []string
}

// VaultConfig configures the credential source.
type VaultConfig struct {
	Type      string
	NexusHome string
	Timeout   time.Duration
}

// LimitsConfig bounds API and engine work.
type LimitsConfig struct {
	MaxTurnsPerSession int
	MaxContextBytes    int
	MaxToolResultBytes int
	MaxRequestBody     int64
}

// Load reads the configuration file and applies defaults.
func Load(path string) (*Config, error) {
	return nil, errs.ErrNotImplemented
}

// Default returns the built-in defaults.
func Default() *Config {
	return &Config{
		Listen:        "127.0.0.1:7419",
		DataDir:       "~/.agent-runtime",
		WorkspaceRoot: "~/.agent-runtime/workspaces",
		Provider: ProviderConfig{
			Type:       "openai",
			Timeout:    120 * time.Second,
			MaxRetries: 4,
		},
		Sandbox: SandboxConfig{
			Enabled:        true,
			MaxTimeout:     120 * time.Second,
			MemoryBytes:    512 << 20,
			CPUSeconds:     60,
			MaxProcesses:   64,
			MaxOutputBytes: 1 << 20,
			MaxFileBytes:   16 << 20,
			Landlock:       "auto",
		},
		Credentials: make(map[string]cred.CredentialConfig),
		Vault: VaultConfig{
			Type:    "nexus",
			Timeout: 3 * time.Second,
		},
		Limits: LimitsConfig{
			MaxTurnsPerSession: 20,
			MaxContextBytes:    1 << 20,
			MaxToolResultBytes: 64 << 10,
			MaxRequestBody:     1 << 20,
		},
	}
}

// Validate checks required fields and value ranges.
func (c *Config) Validate() error {
	return errs.ErrNotImplemented
}
