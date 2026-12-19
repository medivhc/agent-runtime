package nexusvault

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
)

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func writeNexusHome(t *testing.T, addr string, mode os.FileMode) string {
	t.Helper()
	home := t.TempDir()
	daemon := map[string]string{"control_addr": addr}
	raw, err := json.Marshal(daemon)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "daemon.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "control-token"), []byte(testToken+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestNewNexusVaultAndGetSecret(t *testing.T) {
	var calls atomic.Int32
	var redirected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/elsewhere" {
			redirected.Add(1)
		}
		if r.URL.Path != "/nexus.v1.VaultService/GetSecret" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %q", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content-type = %q", got)
		}
		if got := r.Header.Get("Connect-Protocol-Version"); got != "1" {
			t.Errorf("connect version = %q", got)
		}
		if got := r.Header.Get(nexusLoopbackTokenHead); got != testToken {
			t.Errorf("token header = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]string
		if err := json.Unmarshal(body, &req); err != nil || req["name"] != "github-token" {
			t.Errorf("body = %s err=%v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"secret": base64.StdEncoding.EncodeToString([]byte("ghp_secret")),
		})
	}))
	defer server.Close()

	home := writeNexusHome(t, server.Listener.Addr().String(), 0o600)
	v, err := NewNexusVault(NexusConfig{Home: home, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewNexusVault: %v", err)
	}
	secret, err := v.GetSecret(context.Background(), "github-token")
	if err != nil {
		t.Fatalf("GetSecret: %v", err)
	}
	if string(secret) != "ghp_secret" {
		t.Fatalf("secret = %q", secret)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestNexusVaultErrorMappingRetriesAndList(t *testing.T) {
	var mode atomic.Value
	mode.Store("not_found")
	var calls atomic.Int32
	var redirected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/elsewhere" {
			redirected.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load().(string) {
		case "not_found":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"vault: no secret"}`))
		case "unauth":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"bad token"}`))
		case "invalid":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_argument","message":"bad name"}`))
		case "unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"unavailable","message":"down"}`))
		case "badbase64":
			_, _ = w.Write([]byte(`{"secret":"%%%not-base64%%%"}`))
		case "list_strings":
			if r.URL.Path != "/nexus.v1.VaultService/ListSecrets" {
				t.Errorf("list path = %q", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"secrets":["a","b"]}`))
		case "list_objects":
			_, _ = w.Write([]byte(`{"secrets":[{"name":"a"},{"name":"c"}]}`))
		case "redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	}))
	defer server.Close()

	home := writeNexusHome(t, "http://"+server.Listener.Addr().String(), 0o600)
	v, err := NewNexusVault(NexusConfig{Home: home})
	if err != nil {
		t.Fatalf("NewNexusVault: %v", err)
	}
	ctx := context.Background()

	cases := []struct {
		mode string
		want error
	}{
		{"not_found", cred.ErrCredentialNotFound},
		{"unauth", cred.ErrVaultUnauthorized},
		{"invalid", cred.ErrCredentialInvalid},
		{"badbase64", cred.ErrCredentialInvalid},
	}
	for _, tc := range cases {
		mode.Store(tc.mode)
		if _, err := v.GetSecret(ctx, "github-token"); !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.mode, err, tc.want)
		}
	}

	calls.Store(0)
	mode.Store("unavailable")
	if _, err := v.GetSecret(ctx, "github-token"); !errors.Is(err, cred.ErrVaultUnavailable) {
		t.Fatalf("unavailable error = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("unavailable retries = %d calls, want 2", calls.Load())
	}

	calls.Store(0)
	mode.Store("not_found")
	if _, err := v.GetSecret(ctx, "github-token"); !errors.Is(err, cred.ErrCredentialNotFound) {
		t.Fatalf("not_found error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("not_found should not retry: calls=%d", calls.Load())
	}

	calls.Store(0)
	mode.Store("redirect")
	if _, err := v.GetSecret(ctx, "github-token"); !errors.Is(err, cred.ErrVaultUnavailable) {
		t.Fatalf("redirect error = %v", err)
	}
	if redirected.Load() != 0 {
		t.Fatalf("redirect was followed: redirected=%d", redirected.Load())
	}
	if calls.Load() != 2 {
		t.Fatalf("redirect retry count = %d, want 2", calls.Load())
	}

	mode.Store("list_strings")
	names, err := v.ListSecrets(ctx)
	if err != nil || strings.Join(names, ",") != "a,b" {
		t.Fatalf("ListSecrets strings = %v, %v", names, err)
	}
	mode.Store("list_objects")
	names, err = v.ListSecrets(ctx)
	if err != nil || strings.Join(names, ",") != "a,c" {
		t.Fatalf("ListSecrets objects = %v, %v", names, err)
	}
}

func TestNewNexusVaultRejectsUnsafeConfig(t *testing.T) {
	tokenOK := writeNexusHome(t, "127.0.0.1:4434", 0o600)
	if _, err := NewNexusVault(NexusConfig{Home: tokenOK, Addr: "http://10.0.0.5:4434"}); err == nil {
		t.Fatal("non-loopback control address accepted")
	}
	if _, err := NewNexusVault(NexusConfig{Home: tokenOK, Addr: "http://user@127.0.0.1:4434"}); err == nil {
		t.Fatal("control address with userinfo accepted")
	}
	if _, err := NewNexusVault(NexusConfig{Home: tokenOK, Addr: "ftp://127.0.0.1:4434"}); err == nil {
		t.Fatal("unsupported scheme accepted")
	}

	wide := writeNexusHome(t, "127.0.0.1:4434", 0o644)
	if err := os.Chmod(filepath.Join(wide, "control-token"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewNexusVault(NexusConfig{Home: wide}); err == nil {
		t.Fatal("control-token with 0644 permissions accepted")
	}

	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "daemon.json"), []byte(`{"control_addr":"127.0.0.1:4434"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "control-token"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewNexusVault(NexusConfig{Home: bad}); err == nil {
		t.Fatal("short control-token accepted")
	}

	missing := t.TempDir()
	if _, err := NewNexusVault(NexusConfig{Home: missing}); err == nil {
		t.Fatal("missing daemon.json accepted")
	}
}
