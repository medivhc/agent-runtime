// Package config loads and validates runtime configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/auth"
	"github.com/medivhc/agent-runtime/internal/cred"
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
	MCP           map[string]MCPServerConfig
}

// ProviderConfig configures the model adapter.
type ProviderConfig struct {
	Type    string
	BaseURL string
	Model   string
	APIKey  APIKeyConfig
	Timeout time.Duration
	// MaxRetries is the number of additional attempts after the first one.
	// Set it to 0 to disable retries; the production default is 4.
	MaxRetries      int
	RetryBackoff    time.Duration
	RetryMaxBackoff time.Duration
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
	MaxOpenFiles     uint64
	MaxOutputBytes   int64
	MaxFileBytes     int64
	Landlock         string // "off" | "auto" | "require"
	CommandAllowlist []string
	EnvAllowlist     []string
}

// VaultConfig configures the credential source.
type VaultConfig struct {
	Type      string
	NexusHome string
	Timeout   time.Duration
}

// MCPServerConfig describes one stdio MCP server whose tools are registered at
// startup. Command is executed directly (never through a shell); Env overrides
// or adds variables on top of the inherited process environment.
type MCPServerConfig struct {
	Command string
	Args    []string
	Env     map[string]string
	Timeout time.Duration
}

// LimitsConfig bounds API and engine work.
type LimitsConfig struct {
	MaxTurnsPerSession    int
	MaxConcurrentSessions int
	// MaxConcurrentSessionsPerClient caps how many session workers one API
	// client may run at once. 0 disables the per-client cap.
	MaxConcurrentSessionsPerClient int
	// MaxConcurrentRequestsPerClient caps in-flight HTTP requests per client.
	// 0 disables the per-client request cap.
	MaxConcurrentRequestsPerClient int
	MaxContextBytes                int
	MaxToolResultBytes             int
	MaxRequestBody                 int64
}

var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// Default returns the built-in defaults.
func Default() *Config {
	return &Config{
		Listen:        "127.0.0.1:7419",
		DataDir:       "~/.agent-runtime",
		WorkspaceRoot: "~/.agent-runtime/workspaces",
		Provider: ProviderConfig{
			Type:            "openai",
			Timeout:         120 * time.Second,
			MaxRetries:      4,
			RetryBackoff:    500 * time.Millisecond,
			RetryMaxBackoff: 8 * time.Second,
		},
		Sandbox: SandboxConfig{
			Enabled:        true,
			MaxTimeout:     120 * time.Second,
			MemoryBytes:    512 << 20,
			CPUSeconds:     60,
			MaxProcesses:   64,
			MaxOpenFiles:   256,
			MaxOutputBytes: 1 << 20,
			MaxFileBytes:   16 << 20,
			Landlock:       "auto",
		},
		Credentials: make(map[string]cred.CredentialConfig),
		MCP:         make(map[string]MCPServerConfig),
		Vault: VaultConfig{
			Type:      "nexus",
			NexusHome: "~/.nexus",
			Timeout:   3 * time.Second,
		},
		Limits: LimitsConfig{
			MaxTurnsPerSession:             20,
			MaxConcurrentSessions:          8,
			MaxConcurrentSessionsPerClient: 4,
			MaxConcurrentRequestsPerClient: 16,
			MaxContextBytes:                1 << 20,
			MaxToolResultBytes:             64 << 10,
			MaxRequestBody:                 1 << 20,
		},
	}
}

type fileConfig struct {
	Listen        *string                   `json:"listen"`
	DataDir       *string                   `json:"data_dir"`
	WorkspaceRoot *string                   `json:"workspace_root"`
	Provider      *fileProvider             `json:"provider"`
	Sandbox       *fileSandbox              `json:"sandbox"`
	Credentials   map[string]fileCredential `json:"credentials"`
	Vault         *fileVault                `json:"vault"`
	Limits        *fileLimits               `json:"limits"`
	MCP           map[string]fileMCPServer  `json:"mcp_servers"`
}

type fileProvider struct {
	Type            *string     `json:"type"`
	BaseURL         *string     `json:"base_url"`
	Model           *string     `json:"model"`
	APIKey          *fileAPIKey `json:"api_key"`
	Timeout         *string     `json:"timeout"`
	MaxRetries      *int        `json:"max_retries"`
	RetryBackoff    *string     `json:"retry_backoff"`
	RetryMaxBackoff *string     `json:"retry_max_backoff"`
}

type fileAPIKey struct {
	Source      string `json:"source"`
	Env         string `json:"env"`
	VaultSecret string `json:"vault_secret"`
}

type fileSandbox struct {
	Enabled          *bool    `json:"enabled"`
	MaxTimeout       *string  `json:"max_timeout"`
	MemoryBytes      *int64   `json:"memory_bytes"`
	CPUSeconds       *int64   `json:"cpu_seconds"`
	MaxProcesses     *int     `json:"max_processes"`
	MaxOpenFiles     *uint64  `json:"max_open_files"`
	MaxOutputBytes   *int64   `json:"max_output_bytes"`
	MaxFileBytes     *int64   `json:"max_file_bytes"`
	Landlock         *string  `json:"landlock"`
	CommandAllowlist []string `json:"command_allowlist"`
	EnvAllowlist     []string `json:"env_allowlist"`
}

type fileCredential struct {
	VaultSecret    string      `json:"vault_secret"`
	Header         string      `json:"header"`
	Prefix         string      `json:"prefix"`
	TTL            *string     `json:"ttl"`
	Allow          []fileScope `json:"allow"`
	AllowAmbient   *bool       `json:"allow_ambient"`
	AllowPrivateIP *bool       `json:"allow_private_ip"`
}

type fileScope struct {
	Tool    string   `json:"tool"`
	Hosts   []string `json:"hosts"`
	Methods []string `json:"methods"`
	Paths   []string `json:"paths"`
}

type fileVault struct {
	Type      *string `json:"type"`
	NexusHome *string `json:"nexus_home"`
	Timeout   *string `json:"timeout"`
}

type fileMCPServer struct {
	Command *string           `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Timeout *string           `json:"timeout"`
}

type fileLimits struct {
	MaxTurnsPerSession             *int   `json:"max_turns_per_session"`
	MaxConcurrentSessions          *int   `json:"max_concurrent_sessions"`
	MaxConcurrentSessionsPerClient *int   `json:"max_concurrent_sessions_per_client"`
	MaxConcurrentRequestsPerClient *int   `json:"max_concurrent_requests_per_client"`
	MaxContextBytes                *int   `json:"max_context_bytes"`
	MaxToolResultBytes             *int   `json:"max_tool_result_bytes"`
	MaxRequestBody                 *int64 `json:"max_request_body_bytes"`
}

// Load reads the configuration file (if any), applies defaults and environment
// overrides, then validates the result.
func Load(path string) (*Config, error) {
	cfg := Default()

	if strings.TrimSpace(path) != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("config: open %q: %w", path, err)
		}
		defer f.Close()
		dec := json.NewDecoder(f)
		dec.DisallowUnknownFields()
		var fc fileConfig
		if err := dec.Decode(&fc); err != nil {
			return nil, fmt.Errorf("config: decode %q: %w", path, err)
		}
		if err := applyFile(cfg, &fc); err != nil {
			return nil, err
		}
	}

	if err := applyEnv(cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyFile(cfg *Config, fc *fileConfig) error {
	if fc.Listen != nil {
		cfg.Listen = *fc.Listen
	}
	if fc.DataDir != nil {
		cfg.DataDir = *fc.DataDir
	}
	if fc.WorkspaceRoot != nil {
		cfg.WorkspaceRoot = *fc.WorkspaceRoot
	}
	if fp := fc.Provider; fp != nil {
		if fp.Type != nil {
			cfg.Provider.Type = *fp.Type
		}
		if fp.BaseURL != nil {
			cfg.Provider.BaseURL = *fp.BaseURL
		}
		if fp.Model != nil {
			cfg.Provider.Model = *fp.Model
		}
		if fp.APIKey != nil {
			cfg.Provider.APIKey = APIKeyConfig{
				Source:      fp.APIKey.Source,
				Env:         fp.APIKey.Env,
				VaultSecret: fp.APIKey.VaultSecret,
			}
		}
		if fp.Timeout != nil {
			d, err := parseDuration("provider.timeout", *fp.Timeout)
			if err != nil {
				return err
			}
			cfg.Provider.Timeout = d
		}
		if fp.MaxRetries != nil {
			cfg.Provider.MaxRetries = *fp.MaxRetries
		}
		if fp.RetryBackoff != nil {
			d, err := parseDuration("provider.retry_backoff", *fp.RetryBackoff)
			if err != nil {
				return err
			}
			cfg.Provider.RetryBackoff = d
		}
		if fp.RetryMaxBackoff != nil {
			d, err := parseDuration("provider.retry_max_backoff", *fp.RetryMaxBackoff)
			if err != nil {
				return err
			}
			cfg.Provider.RetryMaxBackoff = d
		}
	}
	if fs := fc.Sandbox; fs != nil {
		if fs.Enabled != nil {
			cfg.Sandbox.Enabled = *fs.Enabled
		}
		if fs.MaxTimeout != nil {
			d, err := parseDuration("sandbox.max_timeout", *fs.MaxTimeout)
			if err != nil {
				return err
			}
			cfg.Sandbox.MaxTimeout = d
		}
		if fs.MemoryBytes != nil {
			cfg.Sandbox.MemoryBytes = *fs.MemoryBytes
		}
		if fs.CPUSeconds != nil {
			cfg.Sandbox.CPUSeconds = *fs.CPUSeconds
		}
		if fs.MaxProcesses != nil {
			cfg.Sandbox.MaxProcesses = *fs.MaxProcesses
		}
		if fs.MaxOpenFiles != nil {
			cfg.Sandbox.MaxOpenFiles = *fs.MaxOpenFiles
		}
		if fs.MaxOutputBytes != nil {
			cfg.Sandbox.MaxOutputBytes = *fs.MaxOutputBytes
		}
		if fs.MaxFileBytes != nil {
			cfg.Sandbox.MaxFileBytes = *fs.MaxFileBytes
		}
		if fs.Landlock != nil {
			cfg.Sandbox.Landlock = *fs.Landlock
		}
		if fs.CommandAllowlist != nil {
			cfg.Sandbox.CommandAllowlist = append([]string(nil), fs.CommandAllowlist...)
		}
		if fs.EnvAllowlist != nil {
			cfg.Sandbox.EnvAllowlist = append([]string(nil), fs.EnvAllowlist...)
		}
	}
	for id, fc := range fc.Credentials {
		ttl := 60 * time.Second
		if fc.TTL != nil {
			d, err := parseDuration("credentials."+id+".ttl", *fc.TTL)
			if err != nil {
				return err
			}
			ttl = d
		}
		cc := cred.CredentialConfig{
			ID:           id,
			VaultSecret:  fc.VaultSecret,
			Header:       fc.Header,
			Prefix:       fc.Prefix,
			TTL:          ttl,
			AllowAmbient: boolValue(fc.AllowAmbient),
		}
		if fc.AllowPrivateIP != nil {
			cc.AllowPrivateIP = *fc.AllowPrivateIP
		}
		for _, sc := range fc.Allow {
			cc.Allow = append(cc.Allow, cred.Scope{
				Tool:    sc.Tool,
				Hosts:   append([]string(nil), sc.Hosts...),
				Methods: append([]string(nil), sc.Methods...),
				Paths:   append([]string(nil), sc.Paths...),
			})
		}
		cfg.Credentials[id] = cc
	}
	if fv := fc.Vault; fv != nil {
		if fv.Type != nil {
			cfg.Vault.Type = *fv.Type
		}
		if fv.NexusHome != nil {
			cfg.Vault.NexusHome = *fv.NexusHome
		}
		if fv.Timeout != nil {
			d, err := parseDuration("vault.timeout", *fv.Timeout)
			if err != nil {
				return err
			}
			cfg.Vault.Timeout = d
		}
	}
	if fc.MCP != nil {
		cfg.MCP = make(map[string]MCPServerConfig, len(fc.MCP))
		for name, ms := range fc.MCP {
			server := MCPServerConfig{
				Timeout: 30 * time.Second,
				Args:    append([]string(nil), ms.Args...),
			}
			if ms.Command != nil {
				server.Command = *ms.Command
			}
			if len(ms.Env) > 0 {
				server.Env = make(map[string]string, len(ms.Env))
				for k, v := range ms.Env {
					server.Env[k] = v
				}
			}
			if ms.Timeout != nil {
				d, err := parseDuration("mcp_servers."+name+".timeout", *ms.Timeout)
				if err != nil {
					return err
				}
				server.Timeout = d
			}
			cfg.MCP[name] = server
		}
	}
	if fl := fc.Limits; fl != nil {
		if fl.MaxTurnsPerSession != nil {
			cfg.Limits.MaxTurnsPerSession = *fl.MaxTurnsPerSession
		}
		if fl.MaxConcurrentSessions != nil {
			cfg.Limits.MaxConcurrentSessions = *fl.MaxConcurrentSessions
		}
		if fl.MaxConcurrentSessionsPerClient != nil {
			cfg.Limits.MaxConcurrentSessionsPerClient = *fl.MaxConcurrentSessionsPerClient
		}
		if fl.MaxConcurrentRequestsPerClient != nil {
			cfg.Limits.MaxConcurrentRequestsPerClient = *fl.MaxConcurrentRequestsPerClient
		}
		if fl.MaxContextBytes != nil {
			cfg.Limits.MaxContextBytes = *fl.MaxContextBytes
		}
		if fl.MaxToolResultBytes != nil {
			cfg.Limits.MaxToolResultBytes = *fl.MaxToolResultBytes
		}
		if fl.MaxRequestBody != nil {
			cfg.Limits.MaxRequestBody = *fl.MaxRequestBody
		}
	}
	return nil
}

func applyEnv(cfg *Config) error {
	overrideString(&cfg.Listen, "AGENT_RUNTIME_LISTEN")
	overrideString(&cfg.DataDir, "AGENT_RUNTIME_DATA_DIR")
	overrideString(&cfg.WorkspaceRoot, "AGENT_RUNTIME_WORKSPACE_ROOT")
	overrideString(&cfg.Provider.Type, "AGENT_RUNTIME_PROVIDER_TYPE")
	overrideString(&cfg.Provider.BaseURL, "AGENT_RUNTIME_PROVIDER_BASE_URL")
	overrideString(&cfg.Provider.Model, "AGENT_RUNTIME_PROVIDER_MODEL")
	overrideString(&cfg.Provider.APIKey.Source, "AGENT_RUNTIME_PROVIDER_API_KEY_SOURCE")
	overrideString(&cfg.Provider.APIKey.Env, "AGENT_RUNTIME_PROVIDER_API_KEY_ENV")

	if err := overrideDuration(&cfg.Provider.Timeout, "AGENT_RUNTIME_PROVIDER_TIMEOUT"); err != nil {
		return err
	}
	if err := overrideDuration(&cfg.Provider.RetryBackoff, "AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF"); err != nil {
		return err
	}
	if err := overrideDuration(&cfg.Provider.RetryMaxBackoff, "AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF"); err != nil {
		return err
	}
	if err := overrideInt(&cfg.Provider.MaxRetries, "AGENT_RUNTIME_PROVIDER_MAX_RETRIES"); err != nil {
		return err
	}
	if err := overrideInt(&cfg.Limits.MaxConcurrentSessions, "AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS"); err != nil {
		return err
	}
	if err := overrideInt(&cfg.Limits.MaxConcurrentSessionsPerClient, "AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS_PER_CLIENT"); err != nil {
		return err
	}
	if err := overrideInt(&cfg.Limits.MaxConcurrentRequestsPerClient, "AGENT_RUNTIME_MAX_CONCURRENT_REQUESTS_PER_CLIENT"); err != nil {
		return err
	}
	if err := overrideInt64(&cfg.Limits.MaxRequestBody, "AGENT_RUNTIME_MAX_REQUEST_BODY"); err != nil {
		return err
	}
	if err := overrideBool(&cfg.Sandbox.Enabled, "AGENT_RUNTIME_SANDBOX_ENABLED"); err != nil {
		return err
	}
	if err := overrideDuration(&cfg.Sandbox.MaxTimeout, "AGENT_RUNTIME_SANDBOX_MAX_TIMEOUT"); err != nil {
		return err
	}
	if err := overrideInt64(&cfg.Sandbox.MemoryBytes, "AGENT_RUNTIME_SANDBOX_MEMORY_BYTES"); err != nil {
		return err
	}
	if err := overrideInt64(&cfg.Sandbox.CPUSeconds, "AGENT_RUNTIME_SANDBOX_CPU_SECONDS"); err != nil {
		return err
	}
	if err := overrideInt(&cfg.Sandbox.MaxProcesses, "AGENT_RUNTIME_SANDBOX_MAX_PROCESSES"); err != nil {
		return err
	}
	if err := overrideUint64(&cfg.Sandbox.MaxOpenFiles, "AGENT_RUNTIME_SANDBOX_MAX_OPEN_FILES"); err != nil {
		return err
	}
	if err := overrideInt64(&cfg.Sandbox.MaxOutputBytes, "AGENT_RUNTIME_SANDBOX_MAX_OUTPUT_BYTES"); err != nil {
		return err
	}
	if err := overrideInt64(&cfg.Sandbox.MaxFileBytes, "AGENT_RUNTIME_SANDBOX_MAX_FILE_BYTES"); err != nil {
		return err
	}
	overrideString(&cfg.Sandbox.Landlock, "AGENT_RUNTIME_SANDBOX_LANDLOCK")
	overrideStringList(&cfg.Sandbox.CommandAllowlist, "AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST")
	overrideStringList(&cfg.Sandbox.EnvAllowlist, "AGENT_RUNTIME_SANDBOX_ENV_ALLOWLIST")
	return nil
}

// envCandidates returns the lookup order for a legacy AGENT_RUNTIME_* name.
// The fleet-wide PLTN_ prefix takes precedence, with both the shared short form
// (PLTN_PROVIDER_MODEL) and the module-scoped form
// (PLTN_AGENT_RUNTIME_PROVIDER_MODEL) accepted before the historical variable.
func envCandidates(legacy string) []string {
	names := make([]string, 0, 3)
	if strings.HasPrefix(legacy, "AGENT_RUNTIME_") {
		suffix := strings.TrimPrefix(legacy, "AGENT_RUNTIME_")
		names = append(names, "PLTN_"+suffix, "PLTN_AGENT_RUNTIME_"+suffix)
	}
	return append(names, legacy)
}

func lookupEnv(legacy string) (raw, name string, ok bool) {
	for _, candidate := range envCandidates(legacy) {
		v, found := os.LookupEnv(candidate)
		if !found || strings.TrimSpace(v) == "" {
			continue
		}
		return v, candidate, true
	}
	return "", "", false
}

func overrideDuration(dst *time.Duration, env string) error {
	raw, name, ok := lookupEnv(env)
	if !ok {
		return nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	*dst = d
	return nil
}

func overrideInt(dst *int, env string) error {
	raw, name, ok := lookupEnv(env)
	if !ok {
		return nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	*dst = v
	return nil
}

func overrideInt64(dst *int64, env string) error {
	raw, name, ok := lookupEnv(env)
	if !ok {
		return nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	*dst = v
	return nil
}

func overrideUint64(dst *uint64, env string) error {
	raw, name, ok := lookupEnv(env)
	if !ok {
		return nil
	}
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	*dst = v
	return nil
}

func overrideString(dst *string, env string) {
	if v, _, ok := lookupEnv(env); ok {
		*dst = v
	}
}

func overrideStringList(dst *[]string, env string) {
	if raw, _, ok := lookupEnv(env); ok {
		*dst = splitList(raw)
	}
}

func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func overrideBool(dst *bool, env string) error {
	raw, name, ok := lookupEnv(env)
	if !ok {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	*dst = v
	return nil
}

// Validate checks required fields and value ranges.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("config: nil")
	}
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Listen == "" {
		return errors.New("config: listen is required")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("config: invalid listen address %q: %w", c.Listen, err)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("config: data_dir is required")
	}
	if strings.TrimSpace(c.WorkspaceRoot) == "" {
		return errors.New("config: workspace_root is required")
	}
	c.DataDir = ExpandHome(c.DataDir)
	c.WorkspaceRoot = ExpandHome(c.WorkspaceRoot)
	c.Vault.NexusHome = ExpandHome(c.Vault.NexusHome)

	if c.Provider.Type == "" {
		c.Provider.Type = "openai"
	}
	if c.Provider.BaseURL != "" {
		u, err := url.Parse(c.Provider.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("config: invalid provider.base_url %q", c.Provider.BaseURL)
		}
	}
	switch c.Provider.APIKey.Source {
	case "", "env", "vault":
	default:
		return fmt.Errorf("config: unsupported provider.api_key.source %q", c.Provider.APIKey.Source)
	}
	if c.Provider.APIKey.Source == "env" && c.Provider.APIKey.Env == "" {
		return errors.New("config: provider.api_key.env is required when source=env")
	}
	if c.Provider.APIKey.Source == "vault" && c.Provider.APIKey.VaultSecret == "" {
		return errors.New("config: provider.api_key.vault_secret is required when source=vault")
	}
	if c.Provider.Timeout <= 0 {
		return errors.New("config: provider.timeout must be > 0")
	}
	if c.Provider.MaxRetries < 0 {
		return errors.New("config: provider.max_retries must be >= 0")
	}
	if c.Provider.RetryBackoff <= 0 {
		return errors.New("config: provider.retry_backoff must be > 0")
	}
	if c.Provider.RetryMaxBackoff < c.Provider.RetryBackoff {
		return errors.New("config: provider.retry_max_backoff must be >= provider.retry_backoff")
	}
	switch c.Sandbox.Landlock {
	case "", "off", "auto", "require":
	default:
		return fmt.Errorf("config: unsupported sandbox.landlock %q", c.Sandbox.Landlock)
	}
	if c.Sandbox.MaxTimeout <= 0 {
		return errors.New("config: sandbox.max_timeout must be > 0")
	}
	if c.Sandbox.MemoryBytes < 0 {
		return errors.New("config: sandbox.memory_bytes must be >= 0")
	}
	if c.Sandbox.CPUSeconds < 0 {
		return errors.New("config: sandbox.cpu_seconds must be >= 0")
	}
	if c.Sandbox.MaxProcesses < 0 {
		return errors.New("config: sandbox.max_processes must be >= 0")
	}
	if c.Sandbox.MaxOpenFiles == 0 {
		return errors.New("config: sandbox.max_open_files must be > 0")
	}
	if c.Sandbox.MaxOutputBytes <= 0 {
		return errors.New("config: sandbox.max_output_bytes must be > 0")
	}
	if c.Sandbox.MaxFileBytes <= 0 {
		return errors.New("config: sandbox.max_file_bytes must be > 0")
	}
	for i, cmd := range c.Sandbox.CommandAllowlist {
		cmd = strings.TrimSpace(cmd)
		if cmd == "" || strings.IndexByte(cmd, 0) >= 0 {
			return fmt.Errorf("config: sandbox.command_allowlist[%d] is invalid", i)
		}
		c.Sandbox.CommandAllowlist[i] = cmd
	}
	for i, key := range c.Sandbox.EnvAllowlist {
		key = strings.TrimSpace(key)
		if key == "" || strings.ContainsRune(key, '=') || strings.IndexByte(key, 0) >= 0 {
			return fmt.Errorf("config: sandbox.env_allowlist[%d] is invalid", i)
		}
		c.Sandbox.EnvAllowlist[i] = key
	}
	switch strings.ToLower(strings.TrimSpace(c.Vault.Type)) {
	case "", "nexus":
	default:
		return fmt.Errorf("config: unsupported vault.type %q", c.Vault.Type)
	}
	if c.Vault.Timeout <= 0 {
		return errors.New("config: vault.timeout must be > 0")
	}
	for id, cc := range c.Credentials {
		if strings.TrimSpace(id) == "" {
			return errors.New("config: credential id is required")
		}
		if strings.TrimSpace(cc.VaultSecret) == "" {
			return fmt.Errorf("config: credentials.%s.vault_secret is required", id)
		}
		if cc.TTL <= 0 || cc.TTL > 5*time.Minute {
			return fmt.Errorf("config: credentials.%s.ttl must be in (0, 5m]", id)
		}
	}
	for name, ms := range c.MCP {
		if !mcpServerNamePattern.MatchString(name) {
			return fmt.Errorf("config: invalid mcp server name %q", name)
		}
		ms.Command = strings.TrimSpace(ms.Command)
		if ms.Command == "" {
			return fmt.Errorf("config: mcp_servers.%s.command is required", name)
		}
		if strings.IndexByte(ms.Command, 0) >= 0 {
			return fmt.Errorf("config: mcp_servers.%s.command contains NUL", name)
		}
		for i, arg := range ms.Args {
			if strings.IndexByte(arg, 0) >= 0 {
				return fmt.Errorf("config: mcp_servers.%s.args[%d] contains NUL", name, i)
			}
		}
		for key, val := range ms.Env {
			if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '=') || strings.IndexByte(key, 0) >= 0 {
				return fmt.Errorf("config: mcp_servers.%s.env has invalid key %q", name, key)
			}
			if strings.IndexByte(val, 0) >= 0 {
				return fmt.Errorf("config: mcp_servers.%s.env[%s] contains NUL", name, key)
			}
		}
		if ms.Timeout <= 0 {
			return fmt.Errorf("config: mcp_servers.%s.timeout must be > 0", name)
		}
		c.MCP[name] = ms
	}
	if c.Limits.MaxRequestBody <= 0 {
		return errors.New("config: limits.max_request_body_bytes must be > 0")
	}
	if c.Limits.MaxTurnsPerSession <= 0 {
		return errors.New("config: limits.max_turns_per_session must be > 0")
	}
	if c.Limits.MaxConcurrentSessions <= 0 {
		return errors.New("config: limits.max_concurrent_sessions must be > 0")
	}
	if c.Limits.MaxConcurrentSessionsPerClient < 0 {
		return errors.New("config: limits.max_concurrent_sessions_per_client must be >= 0")
	}
	if c.Limits.MaxConcurrentRequestsPerClient < 0 {
		return errors.New("config: limits.max_concurrent_requests_per_client must be >= 0")
	}
	if c.Limits.MaxContextBytes <= 0 {
		return errors.New("config: limits.max_context_bytes must be > 0")
	}
	if c.Limits.MaxToolResultBytes <= 0 {
		return errors.New("config: limits.max_tool_result_bytes must be > 0")
	}
	return nil
}

// ExpandHome expands a leading "~" using the current user's home directory.
func ExpandHome(path string) string {
	path = strings.TrimSpace(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// TokenPath returns the API token path for a data directory.
func TokenPath(dataDir string) string {
	return filepath.Join(ExpandHome(dataDir), "api-token")
}

// EnsureAPIToken reads or creates the loopback API token. The file is created
// with 0600 permissions and an existing wider mode is rejected. Additional
// client/rotation entries are supported by internal/auth.
func EnsureAPIToken(dataDir string) (string, error) {
	return auth.Ensure(TokenPath(dataDir))
}

func parseDuration(name, raw string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s %q: %w", name, raw, err)
	}
	return d, nil
}

func boolValue(v *bool) bool { return v != nil && *v }
