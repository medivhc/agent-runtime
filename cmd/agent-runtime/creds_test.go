package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/provider"
)

func writeFakeNexus(t *testing.T, vaultURL string) (string, string) {
	t.Helper()
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	home := t.TempDir()
	daemon, err := json.Marshal(map[string]string{"control_addr": vaultURL})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "daemon.json"), daemon, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "control-token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, token
}

func TestBuildVaultIsOptionalWithoutConsumers(t *testing.T) {
	cfg := config.Default()
	vault, err := buildVault(cfg)
	if err != nil || vault != nil {
		t.Fatalf("buildVault = %v, %v; want nil, nil", vault, err)
	}
	if broker := buildBroker(cfg, nil, nil, nil, nil); broker != nil {
		t.Fatalf("buildBroker = %v, want nil", broker)
	}
}

func TestBuildProviderLoadsAPIKeyFromNexusVault(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var gotVaultToken, gotVaultName, gotAuth string
	vaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotVaultToken = r.Header.Get("X-Nexus-Loopback-Token")
		body, _ := io.ReadAll(r.Body)
		var req map[string]string
		_ = json.Unmarshal(body, &req)
		gotVaultName = req["name"]
		_ = json.NewEncoder(w).Encode(map[string]string{
			"secret": base64.StdEncoding.EncodeToString([]byte("sk-vault-key")),
		})
	}))
	defer vaultSrv.Close()
	home, _ := writeFakeNexus(t, vaultSrv.URL)

	provSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1","object":"chat.completion","model":"m",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
		}`))
	}))
	defer provSrv.Close()

	cfg := config.Default()
	cfg.Provider.BaseURL = provSrv.URL
	cfg.Provider.Model = "m"
	cfg.Provider.APIKey = config.APIKeyConfig{Source: "vault", VaultSecret: "openai-api-key"}
	cfg.Provider.MaxRetries = 0
	cfg.Provider.Timeout = 2 * time.Second
	cfg.Vault.NexusHome = home
	cfg.Vault.Timeout = time.Second

	vault, err := buildVault(cfg)
	if err != nil {
		t.Fatalf("buildVault: %v", err)
	}
	prov, err := buildProvider(cfg, vault)
	if err != nil {
		t.Fatalf("buildProvider: %v", err)
	}
	resp, err := prov.Chat(context.Background(), provider.ChatRequest{
		Model:    "m",
		Messages: nil,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "ok" {
		t.Fatalf("response = %+v", resp)
	}
	if gotVaultToken != token || gotVaultName != "openai-api-key" || gotAuth != "Bearer sk-vault-key" {
		t.Fatalf("vault token=%q name=%q auth=%q", gotVaultToken, gotVaultName, gotAuth)
	}
}
