package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLoadDefaultsAndOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := map[string]any{
		"listen":         "127.0.0.1:7419",
		"data_dir":       filepath.Join(dir, "data"),
		"workspace_root": filepath.Join(dir, "ws"),
		"provider": map[string]any{
			"type":        "openai",
			"base_url":    "https://example.test/v1",
			"model":       "m",
			"timeout":     "30s",
			"max_retries": 2,
		},
		"limits": map[string]any{
			"max_request_body_bytes":             2048,
			"max_concurrent_sessions":            3,
			"max_concurrent_sessions_per_client": 2,
			"max_concurrent_requests_per_client": 7,
		},
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Provider.Timeout != 30*time.Second || cfg.Provider.MaxRetries != 2 {
		t.Fatalf("provider = %+v", cfg.Provider)
	}
	if cfg.Limits.MaxRequestBody != 2048 {
		t.Fatalf("max body = %d", cfg.Limits.MaxRequestBody)
	}
	if cfg.Limits.MaxConcurrentSessions != 3 {
		t.Fatalf("max concurrent sessions = %d, want 3", cfg.Limits.MaxConcurrentSessions)
	}
	if cfg.Limits.MaxConcurrentSessionsPerClient != 2 || cfg.Limits.MaxConcurrentRequestsPerClient != 7 {
		t.Fatalf("per-client limits = %+v", cfg.Limits)
	}
	if cfg.Sandbox.MemoryBytes != 512<<20 {
		t.Fatalf("default sandbox not applied: %+v", cfg.Sandbox)
	}

	t.Setenv("AGENT_RUNTIME_LISTEN", "127.0.0.1:9999")
	t.Setenv("AGENT_RUNTIME_PROVIDER_MODEL", "env-model")
	t.Setenv("AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS", "5")
	t.Setenv("AGENT_RUNTIME_MAX_CONCURRENT_SESSIONS_PER_CLIENT", "1")
	t.Setenv("AGENT_RUNTIME_MAX_CONCURRENT_REQUESTS_PER_CLIENT", "9")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9999" || cfg.Provider.Model != "env-model" {
		t.Fatalf("env override not applied: %s %s", cfg.Listen, cfg.Provider.Model)
	}
	if cfg.Limits.MaxConcurrentSessions != 5 {
		t.Fatalf("max concurrent sessions = %d, want env override 5", cfg.Limits.MaxConcurrentSessions)
	}
	if cfg.Limits.MaxConcurrentSessionsPerClient != 1 || cfg.Limits.MaxConcurrentRequestsPerClient != 9 {
		t.Fatalf("per-client env overrides = %+v", cfg.Limits)
	}
}

func TestLoadRejectsUnknownAndBadValues(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		raw  string
	}{
		{"unknown field", `{"listen":"127.0.0.1:1","bogus":true}`},
		{"bad landlock", `{"listen":"127.0.0.1:1","sandbox":{"landlock":"maybe"}}`},
		{"bad api key source", `{"listen":"127.0.0.1:1","provider":{"api_key":{"source":"file"}}}`},
		{"bad concurrency", `{"listen":"127.0.0.1:1","limits":{"max_concurrent_sessions":0}}`},
		{"bad client concurrency", `{"listen":"127.0.0.1:1","limits":{"max_concurrent_sessions_per_client":-1}}`},
		{"bad client requests", `{"listen":"127.0.0.1:1","limits":{"max_concurrent_requests_per_client":-1}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load succeeded, want error")
			}
		})
	}
}

func TestEnsureAPIToken(t *testing.T) {
	dir := t.TempDir()
	token, err := EnsureAPIToken(dir)
	if err != nil {
		t.Fatalf("EnsureAPIToken: %v", err)
	}
	if len(token) < 32 {
		t.Fatalf("token too short: %q", token)
	}
	info, err := os.Stat(TokenPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("mode = %04o, want 0600", got)
		}
	}

	again, err := EnsureAPIToken(dir)
	if err != nil || again != token {
		t.Fatalf("second call = %q, %v; want stable token", again, err)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(TokenPath(dir), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureAPIToken(dir); err == nil {
			t.Fatal("accepted token with wide permissions")
		}
	}
}
