// Package nexusvault talks to the nexus daemon's VaultService over Connect.
package nexusvault

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/cred"
)

const (
	defaultTimeout         = 3 * time.Second
	defaultNexusHome       = "~/.nexus"
	maxVaultResponseBytes  = 2 << 20
	maxVaultSecretBytes    = 1 << 20
	defaultRetryBackoff    = 50 * time.Millisecond
	connectProtocolVersion = "1"
	nexusLoopbackTokenHead = "X-Nexus-Loopback-Token"
	vaultServicePath       = "/nexus.v1.VaultService/"
	connectContentType     = "application/json"
	vaultTokenHexLength    = 64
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
	baseURL string
	token   string
	client  *http.Client
}

type daemonConfig struct {
	ControlAddr string `json:"control_addr"`
}

type connectError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// NewNexusVault builds the adapter. It resolves the loopback control address,
// reads the 0600 control token and refuses any non-loopback destination.
func NewNexusVault(cfg NexusConfig) (*NexusVault, error) {
	home := strings.TrimSpace(cfg.Home)
	if home == "" {
		home = defaultNexusHome
	}
	home, err := expandHome(home)
	if err != nil {
		return nil, fmt.Errorf("nexusvault: resolve home: %w", err)
	}
	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		raw, err := os.ReadFile(filepath.Join(home, "daemon.json"))
		if err != nil {
			return nil, fmt.Errorf("nexusvault: read daemon.json: %w", err)
		}
		var dc daemonConfig
		if err := json.Unmarshal(raw, &dc); err != nil {
			return nil, fmt.Errorf("nexusvault: decode daemon.json: %w", err)
		}
		addr = strings.TrimSpace(dc.ControlAddr)
		if addr == "" {
			return nil, errors.New("nexusvault: daemon.json has no control_addr")
		}
	}
	baseURL, err := parseLoopbackBase(addr)
	if err != nil {
		return nil, err
	}
	token, err := readControlToken(filepath.Join(home, "control-token"))
	if err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	var client http.Client
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
	} else {
		client = http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}
	if client.Timeout <= 0 {
		client.Timeout = timeout
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &NexusVault{baseURL: baseURL, token: token, client: &client}, nil
}

func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, path[2:]), nil
}

func parseLoopbackBase(addr string) (string, error) {
	raw := addr
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("nexusvault: invalid control address %q", addr)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("nexusvault: unsupported control scheme %q", u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("nexusvault: control address must not contain userinfo")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("nexusvault: control address %q is not loopback", addr)
		}
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return strings.TrimRight(u.String(), "/"), nil
}

func readControlToken(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("nexusvault: stat control-token: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("nexusvault: control-token is not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("nexusvault: control-token permissions must be 0600")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("nexusvault: read control-token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) != vaultTokenHexLength || !isHex(token) {
		return "", errors.New("nexusvault: control-token must be 64 hex characters")
	}
	return token, nil
}

func isHex(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

// GetSecret fetches one secret by name. The returned bytes are owned by the
// caller, who is responsible for clearing them after building the lease.
func (v *NexusVault) GetSecret(ctx context.Context, name string) ([]byte, error) {
	if v == nil {
		return nil, cred.ErrVaultUnavailable
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, cred.ErrCredentialInvalid
	}
	var out struct {
		Secret string `json:"secret"`
	}
	if err := v.call(ctx, "GetSecret", map[string]any{"name": name}, &out); err != nil {
		return nil, err
	}
	if out.Secret == "" {
		return nil, cred.ErrCredentialInvalid
	}
	secret, err := base64.StdEncoding.DecodeString(out.Secret)
	if err != nil {
		return nil, cred.ErrCredentialInvalid
	}
	if len(secret) == 0 || len(secret) > maxVaultSecretBytes {
		for i := range secret {
			secret[i] = 0
		}
		return nil, cred.ErrCredentialInvalid
	}
	return secret, nil
}

// ListSecrets lists secret names, never values. It accepts both a flat string
// list and the protobuf-JSON shape of secret summaries.
func (v *NexusVault) ListSecrets(ctx context.Context) ([]string, error) {
	if v == nil {
		return nil, cred.ErrVaultUnavailable
	}
	var out struct {
		Secrets json.RawMessage `json:"secrets"`
		Names   []string        `json:"names"`
	}
	if err := v.call(ctx, "ListSecrets", map[string]any{}, &out); err != nil {
		return nil, err
	}
	if len(out.Secrets) > 0 && string(out.Secrets) != "null" {
		var names []string
		if err := json.Unmarshal(out.Secrets, &names); err == nil {
			return names, nil
		}
		var items []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(out.Secrets, &items); err != nil {
			return nil, fmt.Errorf("%w: decode secret list", cred.ErrVaultUnavailable)
		}
		names = make([]string, 0, len(items))
		for _, item := range items {
			if name := strings.TrimSpace(item.Name); name != "" {
				names = append(names, name)
			}
		}
		return names, nil
	}
	if out.Names != nil {
		return out.Names, nil
	}
	return []string{}, nil
}

func (v *NexusVault) call(ctx context.Context, method string, payload any, dst any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if v == nil || v.client == nil || v.baseURL == "" {
		return cred.ErrVaultUnavailable
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		err := v.callOnce(ctx, method, payload, dst)
		if err == nil {
			return nil
		}
		lastErr = err
		if !errors.Is(err, cred.ErrVaultUnavailable) || attempt == 1 {
			return err
		}
		timer := time.NewTimer(defaultRetryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (v *NexusVault) callOnce(ctx context.Context, method string, payload any, dst any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return cred.ErrCredentialInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.baseURL+vaultServicePath+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("nexusvault: build request: %w", err)
	}
	req.Header.Set("Content-Type", connectContentType)
	req.Header.Set("Accept", connectContentType)
	req.Header.Set("Connect-Protocol-Version", connectProtocolVersion)
	req.Header.Set(nexusLoopbackTokenHead, v.token)

	resp, err := v.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", cred.ErrVaultUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxVaultResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%w: read response: %v", cred.ErrVaultUnavailable, err)
	}
	if len(raw) > maxVaultResponseBytes {
		return fmt.Errorf("%w: response exceeds %d bytes", cred.ErrVaultUnavailable, maxVaultResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mapConnectError(resp.StatusCode, raw)
	}
	if dst == nil {
		return nil
	}
	var probe struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.Code) != "" {
		return mapConnectError(resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%w: decode response: %v", cred.ErrVaultUnavailable, err)
	}
	return nil
}

func mapConnectError(status int, raw []byte) error {
	var ce connectError
	_ = json.Unmarshal(raw, &ce)
	code := strings.ToLower(strings.TrimSpace(ce.Code))
	switch code {
	case "not_found":
		return cred.ErrCredentialNotFound
	case "unauthenticated", "permission_denied":
		return cred.ErrVaultUnauthorized
	case "invalid_argument":
		return cred.ErrCredentialInvalid
	case "unavailable", "internal", "unknown", "resource_exhausted":
		return fmt.Errorf("%w: %s", cred.ErrVaultUnavailable, code)
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return cred.ErrVaultUnauthorized
	case status == http.StatusNotFound:
		return cred.ErrCredentialNotFound
	case status == http.StatusBadRequest:
		return cred.ErrCredentialInvalid
	default:
		return fmt.Errorf("%w: http %d", cred.ErrVaultUnavailable, status)
	}
}

var _ cred.Vault = (*NexusVault)(nil)
