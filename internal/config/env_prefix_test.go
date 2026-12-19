package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPLTNEnvPrefixAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{"listen":"127.0.0.1:7419","data_dir":"` + filepath.ToSlash(filepath.Join(dir, "data")) + `","workspace_root":"` + filepath.ToSlash(filepath.Join(dir, "ws")) + `"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Short fleet-wide PLTN_* names and module-scoped PLTN_AGENT_RUNTIME_*
	// names both work; PLTN_* wins when both prefixes set the same setting.
	t.Setenv("AGENT_RUNTIME_LISTEN", "127.0.0.1:7001")
	t.Setenv("PLTN_LISTEN", "127.0.0.1:7002")
	t.Setenv("PLTN_AGENT_RUNTIME_LISTEN", "127.0.0.1:7003")
	t.Setenv("PLTN_DATA_DIR", filepath.Join(dir, "pltn-data"))
	t.Setenv("PLTN_WORKSPACE_ROOT", filepath.Join(dir, "pltn-ws"))
	t.Setenv("AGENT_RUNTIME_PROVIDER_MODEL", "legacy-model")
	t.Setenv("PLTN_PROVIDER_MODEL", "pltn-model")
	t.Setenv("AGENT_RUNTIME_PROVIDER_TIMEOUT", "5s")
	t.Setenv("PLTN_PROVIDER_TIMEOUT", "12s")
	t.Setenv("AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS", "2")
	t.Setenv("PLTN_MAX_CONCURRENT_SESSIONS", "6")
	t.Setenv("AGENT_RUNTIME_SANDBOX_ENABLED", "true")
	t.Setenv("PLTN_SANDBOX_ENABLED", "false")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != "127.0.0.1:7002" {
		t.Fatalf("listen = %q, want PLTN_LISTEN to take precedence", cfg.Listen)
	}
	if cfg.DataDir != filepath.Join(dir, "pltn-data") {
		t.Fatalf("data_dir = %q", cfg.DataDir)
	}
	if cfg.WorkspaceRoot != filepath.Join(dir, "pltn-ws") {
		t.Fatalf("workspace_root = %q", cfg.WorkspaceRoot)
	}
	if cfg.Provider.Model != "pltn-model" {
		t.Fatalf("provider.model = %q, want pltn-model", cfg.Provider.Model)
	}
	if cfg.Provider.Timeout.String() != "12s" {
		t.Fatalf("provider.timeout = %s, want 12s", cfg.Provider.Timeout)
	}
	if cfg.Limits.MaxConcurrentSessions != 6 {
		t.Fatalf("max_concurrent_sessions = %d, want 6", cfg.Limits.MaxConcurrentSessions)
	}
	if cfg.Sandbox.Enabled {
		t.Fatal("sandbox.enabled = true, want PLTN_SANDBOX_ENABLED=false")
	}

	// The module-scoped PLTN_AGENT_RUNTIME_* form is also accepted.
	t.Setenv("PLTN_LISTEN", "")
	t.Setenv("PLTN_AGENT_RUNTIME_LISTEN", "127.0.0.1:7003")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load scoped: %v", err)
	}
	if cfg.Listen != "127.0.0.1:7003" {
		t.Fatalf("listen = %q, want PLTN_AGENT_RUNTIME_LISTEN", cfg.Listen)
	}

	// An empty or whitespace-only PLTN_* value does not mask the legacy var.
	t.Setenv("PLTN_LISTEN", "  ")
	t.Setenv("PLTN_AGENT_RUNTIME_LISTEN", "")
	t.Setenv("AGENT_RUNTIME_LISTEN", "127.0.0.1:7004")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load legacy fallback: %v", err)
	}
	if cfg.Listen != "127.0.0.1:7004" {
		t.Fatalf("listen = %q, want AGENT_RUNTIME_LISTEN fallback", cfg.Listen)
	}
}
