// Command mock-cred provides a local fake nexus VaultService and a protected
// HTTP target for the credential-proxy acceptance scenario. It writes
// daemon.json and a 0600 control-token so the real nexusvault adapter can talk
// to it over loopback. The target checks the injected Authorization header
// and returns only a success marker; neither the vault nor the target ever
// logs or echoes the secret value.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	connectProtocolVersion = "1"
	nexusLoopbackTokenHead = "X-Nexus-Loopback-Token"
)

type options struct {
	vaultAddr   string
	targetAddr  string
	vaultHome   string
	secret      string
	vaultSecret string
}

func main() {
	var opts options
	flag.StringVar(&opts.vaultAddr, "vault-addr", "127.0.0.1:7421", "fake nexus vault listen address")
	flag.StringVar(&opts.targetAddr, "target-addr", "127.0.0.1:7422", "protected HTTP target listen address")
	flag.StringVar(&opts.vaultHome, "vault-home", "", "directory for daemon.json and control-token (required)")
	flag.StringVar(&opts.secret, "secret", "", "secret returned by the vault and required by the target (required)")
	flag.StringVar(&opts.vaultSecret, "vault-secret", "acceptance/api-token", "secret name served by GetSecret")
	flag.Parse()

	if strings.TrimSpace(opts.vaultHome) == "" {
		log.Fatal("mock-cred: -vault-home is required")
	}
	if opts.secret == "" {
		log.Fatal("mock-cred: -secret is required")
	}
	if strings.TrimSpace(opts.vaultSecret) == "" {
		log.Fatal("mock-cred: -vault-secret must not be empty")
	}
	if err := run(opts); err != nil {
		log.Fatalf("mock-cred: %v", err)
	}
}

func run(opts options) error {
	token, err := newControlToken()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(opts.vaultHome, 0o700); err != nil {
		return fmt.Errorf("create vault home: %w", err)
	}
	if err := os.Chmod(opts.vaultHome, 0o700); err != nil {
		return fmt.Errorf("chmod vault home: %w", err)
	}

	vaultLn, err := net.Listen("tcp", opts.vaultAddr)
	if err != nil {
		return fmt.Errorf("listen vault: %w", err)
	}
	defer vaultLn.Close()
	targetLn, err := net.Listen("tcp", opts.targetAddr)
	if err != nil {
		return fmt.Errorf("listen target: %w", err)
	}
	defer targetLn.Close()

	daemon, err := json.Marshal(map[string]string{
		"control_addr": "http://" + vaultLn.Addr().String(),
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(opts.vaultHome, "daemon.json"), append(daemon, '\n'), 0o600); err != nil {
		return fmt.Errorf("write daemon.json: %w", err)
	}
	tokenPath := filepath.Join(opts.vaultHome, "control-token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("write control-token: %w", err)
	}
	if err := os.Chmod(tokenPath, 0o600); err != nil {
		return fmt.Errorf("chmod control-token: %w", err)
	}

	vault := &vaultHandler{token: token, secretName: opts.vaultSecret, secret: opts.secret}
	target := &targetHandler{secret: opts.secret}

	vaultSrv := &http.Server{
		Handler:           vault,
		ReadHeaderTimeout: 5 * time.Second,
	}
	targetSrv := &http.Server{
		Handler:           target,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errs := make(chan error, 2)
	go func() {
		errs <- vaultSrv.Serve(vaultLn)
	}()
	go func() {
		errs <- targetSrv.Serve(targetLn)
	}()
	log.Printf("mock-cred vault=%s target=%s home=%s", vaultLn.Addr(), targetLn.Addr(), opts.vaultHome)

	err = <-errs
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = vaultSrv.Shutdown(shutdownCtx)
	_ = targetSrv.Shutdown(shutdownCtx)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func newControlToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate control token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

type vaultHandler struct {
	token      string
	secretName string
	secret     string
}

func (v *vaultHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "invalid_argument", "message": "POST required"})
		return
	}
	gotToken := r.Header.Get(nexusLoopbackTokenHead)
	if subtle.ConstantTimeCompare([]byte(gotToken), []byte(v.token)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"code":    "unauthenticated",
			"message": "invalid loopback token",
		})
		return
	}
	if r.Header.Get("Connect-Protocol-Version") != connectProtocolVersion {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "invalid_argument",
			"message": "unsupported Connect protocol version",
		})
		return
	}
	switch r.URL.Path {
	case "/nexus.v1.VaultService/GetSecret":
		v.getSecret(w, r)
	case "/nexus.v1.VaultService/ListSecrets":
		writeJSON(w, http.StatusOK, map[string]any{"secrets": []string{v.secretName}})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "message": "unknown method"})
	}
}

func (v *vaultHandler) getSecret(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_argument", "message": "read request"})
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_argument", "message": "invalid JSON"})
		return
	}
	if req.Name != v.secretName {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "message": "secret not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"secret": base64.StdEncoding.EncodeToString([]byte(v.secret)),
	})
}

type targetHandler struct {
	secret       string
	allowed      atomic.Int64
	forbidden    atomic.Int64
	unauthorized atomic.Int64
}

type targetStats struct {
	AllowedHits      int64 `json:"allowed_hits"`
	ForbiddenHits    int64 `json:"forbidden_hits"`
	UnauthorizedHits int64 `json:"unauthorized_hits"`
}

func (t *targetHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case "/__stats":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusOK, targetStats{
			AllowedHits:      t.allowed.Load(),
			ForbiddenHits:    t.forbidden.Load(),
			UnauthorizedHits: t.unauthorized.Load(),
		})
	case "/v1/allowed":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		want := "Bearer " + t.secret
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			t.unauthorized.Add(1)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "authorized": false})
			return
		}
		t.allowed.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "must-be-stripped", Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Mock-Target", "credential-acceptance")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"authorized":true,"resource":"allowed"}`))
	case "/v1/forbidden":
		t.forbidden.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "authorized": true, "resource": "forbidden"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not found"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
