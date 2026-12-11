package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func loadTestConfig(t *testing.T, raw string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestProviderRetryPolicyDefaults(t *testing.T) {
	cfg, err := loadTestConfig(t, `{"listen":"127.0.0.1:7419"}`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Provider.Timeout != 120*time.Second {
		t.Fatalf("timeout = %v, want 120s", cfg.Provider.Timeout)
	}
	if cfg.Provider.MaxRetries != 4 {
		t.Fatalf("max retries = %d, want 4", cfg.Provider.MaxRetries)
	}
	if cfg.Provider.RetryBackoff != 500*time.Millisecond {
		t.Fatalf("retry backoff = %v, want 500ms", cfg.Provider.RetryBackoff)
	}
	if cfg.Provider.RetryMaxBackoff != 8*time.Second {
		t.Fatalf("retry max backoff = %v, want 8s", cfg.Provider.RetryMaxBackoff)
	}
}

func TestProviderRetryPolicyFromFile(t *testing.T) {
	cfg, err := loadTestConfig(t, `{
		"listen": "127.0.0.1:7419",
		"provider": {
			"type": "openai",
			"base_url": "https://example.test/v1",
			"model": "m",
			"timeout": "45s",
			"max_retries": 7,
			"retry_backoff": "250ms",
			"retry_max_backoff": "12s"
		}
	}`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Provider.Timeout != 45*time.Second {
		t.Fatalf("timeout = %v, want 45s", cfg.Provider.Timeout)
	}
	if cfg.Provider.MaxRetries != 7 {
		t.Fatalf("max retries = %d, want 7", cfg.Provider.MaxRetries)
	}
	if cfg.Provider.RetryBackoff != 250*time.Millisecond {
		t.Fatalf("retry backoff = %v, want 250ms", cfg.Provider.RetryBackoff)
	}
	if cfg.Provider.RetryMaxBackoff != 12*time.Second {
		t.Fatalf("retry max backoff = %v, want 12s", cfg.Provider.RetryMaxBackoff)
	}
}

func TestProviderRetryPolicyFromEnv(t *testing.T) {
	t.Setenv("AGENT_RUNTIME_PROVIDER_TIMEOUT", "9s")
	t.Setenv("AGENT_RUNTIME_PROVIDER_MAX_RETRIES", "0")
	t.Setenv("AGENT_RUNTIME_PROVIDER_RETRY_BACKOFF", "75ms")
	t.Setenv("AGENT_RUNTIME_PROVIDER_RETRY_MAX_BACKOFF", "3s")

	cfg, err := loadTestConfig(t, `{
		"listen": "127.0.0.1:7419",
		"provider": {"base_url": "https://example.test/v1", "model": "m"}
	}`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Provider.Timeout != 9*time.Second {
		t.Fatalf("timeout = %v, want 9s", cfg.Provider.Timeout)
	}
	if cfg.Provider.MaxRetries != 0 {
		t.Fatalf("max retries = %d, want 0", cfg.Provider.MaxRetries)
	}
	if cfg.Provider.RetryBackoff != 75*time.Millisecond {
		t.Fatalf("retry backoff = %v, want 75ms", cfg.Provider.RetryBackoff)
	}
	if cfg.Provider.RetryMaxBackoff != 3*time.Second {
		t.Fatalf("retry max backoff = %v, want 3s", cfg.Provider.RetryMaxBackoff)
	}
}

func TestProviderRetryPolicyRejectsBadValues(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		env  map[string]string
	}{
		{
			name: "bad backoff duration",
			raw:  `{"listen":"127.0.0.1:1","provider":{"retry_backoff":"soon"}}`,
		},
		{
			name: "negative retries",
			raw:  `{"listen":"127.0.0.1:1","provider":{"max_retries":-1}}`,
		},
		{
			name: "zero timeout",
			raw:  `{"listen":"127.0.0.1:1","provider":{"timeout":"0s"}}`,
		},
		{
			name: "max below base",
			raw:  `{"listen":"127.0.0.1:1","provider":{"retry_backoff":"2s","retry_max_backoff":"1s"}}`,
		},
		{
			name: "bad env timeout",
			raw:  `{"listen":"127.0.0.1:1"}`,
			env:  map[string]string{"AGENT_RUNTIME_PROVIDER_TIMEOUT": "nope"},
		},
		{
			name: "bad env retries",
			raw:  `{"listen":"127.0.0.1:1"}`,
			env:  map[string]string{"AGENT_RUNTIME_PROVIDER_MAX_RETRIES": "many"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := loadTestConfig(t, tc.raw); err == nil {
				t.Fatal("Load succeeded, want error")
			}
		})
	}
}
