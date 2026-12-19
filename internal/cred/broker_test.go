package cred

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

type testVault struct {
	mu      sync.Mutex
	secrets map[string][]byte
	err     error
	calls   int
}

func (v *testVault) GetSecret(_ context.Context, name string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	if v.err != nil {
		return nil, v.err
	}
	val, ok := v.secrets[name]
	if !ok {
		return nil, ErrCredentialNotFound
	}
	return append([]byte(nil), val...), nil
}

func (v *testVault) ListSecrets(context.Context) ([]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, 0, len(v.secrets))
	for k := range v.secrets {
		out = append(out, k)
	}
	return out, nil
}

type testAudit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (a *testAudit) Emit(_ context.Context, ev audit.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, ev)
	return nil
}

func (a *testAudit) all() []audit.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]audit.Event(nil), a.events...)
}

type testLeaseStore struct {
	mu       sync.Mutex
	created  []Lease
	requests []LeaseRequest
	revoked  []string
	expired  []string
	used     []string
}

func (s *testLeaseStore) CreateLease(_ context.Context, lease *Lease, req LeaseRequest, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, cloneLease(*lease))
	s.requests = append(s.requests, req)
	return nil
}

func (s *testLeaseStore) RevokeLease(_ context.Context, leaseID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = append(s.revoked, leaseID)
	return nil
}

func (s *testLeaseStore) ExpireLease(_ context.Context, leaseID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expired = append(s.expired, leaseID)
	return nil
}

func (s *testLeaseStore) RecordLeaseUse(_ context.Context, leaseID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = append(s.used, leaseID)
	return nil
}

func (s *testLeaseStore) ExpireActive(context.Context, time.Time) (int, error) { return 0, nil }

func testConfig(allowPrivate bool, scopes ...Scope) map[string]CredentialConfig {
	return map[string]CredentialConfig{
		"github": {
			VaultSecret:    "nexus/github-token",
			Header:         "Authorization",
			Prefix:         "Bearer ",
			TTL:            30 * time.Second,
			Allow:          scopes,
			AllowPrivateIP: allowPrivate,
		},
	}
}

func acquireLease(t *testing.T, b *BrokerImpl, tool string) Lease {
	t.Helper()
	lease, err := b.Acquire(context.Background(), LeaseRequest{
		SessionID:    "ses_1",
		TurnID:       "turn_1",
		ToolCallID:   "call_1",
		CredentialID: "github",
		Purpose:      "tool:" + tool,
	})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	return lease
}

func TestBrokerAcquireScopeVaultAndAudit(t *testing.T) {
	clk := &testClock{now: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	vault := &testVault{secrets: map[string][]byte{"nexus/github-token": []byte("ghp_supersecret")}}
	aud := &testAudit{}
	ls := &testLeaseStore{}
	b := NewBroker(testConfig(false, Scope{Tool: "http_request", Hosts: []string{"api.github.com"}, Methods: []string{"GET"}}), vault, ls, aud, clk)

	lease := acquireLease(t, b, "http_request")
	if !strings.HasPrefix(lease.ID, "lease_") || lease.CredentialID != "github" {
		t.Fatalf("unexpected lease: %+v", lease)
	}
	if !lease.ExpiresAt.Equal(clk.now.Add(30 * time.Second)) {
		t.Fatalf("expires_at = %v", lease.ExpiresAt)
	}
	if len(lease.Scopes) != 1 || lease.Scopes[0].Tool != "http_request" {
		t.Fatalf("scopes = %+v", lease.Scopes)
	}
	if len(ls.created) != 1 || ls.created[0].ID != lease.ID || ls.requests[0].SessionID != "ses_1" {
		t.Fatalf("lease not persisted: %+v %+v", ls.created, ls.requests)
	}

	if _, err := b.Acquire(context.Background(), LeaseRequest{
		CredentialID: "github", Purpose: "tool:run_command",
	}); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("tool scope error = %v, want ErrScopeDenied", err)
	}
	if _, err := b.Acquire(context.Background(), LeaseRequest{
		CredentialID: "missing", Purpose: "tool:http_request",
	}); !errors.Is(err, ErrCredentialInvalid) {
		t.Fatalf("unknown credential error = %v, want ErrCredentialInvalid", err)
	}

	events := aud.all()
	if len(events) < 3 {
		t.Fatalf("audit events = %d, want at least 3", len(events))
	}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "ghp_supersecret") {
			t.Fatalf("audit leaked secret: %s", raw)
		}
	}
	var issued bool
	for _, ev := range events {
		if ev.Action == "cred.lease.issued" && ev.Outcome == "ok" && ev.Target == "github" {
			issued = true
		}
	}
	if !issued {
		t.Fatalf("missing cred.lease.issued audit: %+v", events)
	}
}

func TestBrokerAcquireVaultFailuresFailClosed(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"not_found", ErrCredentialNotFound, ErrCredentialNotFound},
		{"unauthorized", ErrVaultUnauthorized, ErrVaultUnauthorized},
		{"unavailable", errors.New("connection refused"), ErrVaultUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vault := &testVault{secrets: map[string][]byte{}, err: tc.err}
			aud := &testAudit{}
			b := NewBroker(testConfig(false, Scope{Tool: "http_request", Hosts: []string{"api.github.com"}}), vault, nil, aud, &testClock{now: time.Now()})
			_, err := b.Acquire(context.Background(), LeaseRequest{CredentialID: "github", Purpose: "tool:http_request"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), "ghp_") {
				t.Fatalf("error leaked secret: %v", err)
			}
			events := aud.all()
			if len(events) == 0 || events[len(events)-1].Action != "cred.lease.denied" {
				t.Fatalf("missing denied audit: %+v", events)
			}
		})
	}
}

func TestBrokerDoInjectsScopedHeaderAndRecordsUse(t *testing.T) {
	var gotAuth, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("X-Test", "ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("pong"))
	}))
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "http://")
	clk := &testClock{now: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	vault := &testVault{secrets: map[string][]byte{"nexus/github-token": []byte("ghp_supersecret")}}
	aud := &testAudit{}
	ls := &testLeaseStore{}
	cfg := testConfig(true, Scope{
		Tool:    "http_request",
		Hosts:   []string{host},
		Methods: []string{"GET"},
		Paths:   []string{"/repos/*"},
	})
	b := NewBroker(cfg, vault, ls, aud, clk)
	lease := acquireLease(t, b, "http_request")
	g, err := b.Grants(context.Background(), []string{lease.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	defer g.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/repos/acme", nil)
	resp, err := g.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(raw) != "pong" || gotAuth != "Bearer ghp_supersecret" || gotPath != "/repos/acme" {
		t.Fatalf("response=%q auth=%q path=%q", raw, gotAuth, gotPath)
	}
	if len(ls.used) != 1 || ls.used[0] != lease.ID {
		t.Fatalf("use metadata not recorded: %+v", ls.used)
	}
	var useEvent *audit.Event
	for _, ev := range aud.all() {
		if ev.Action == "cred.use" {
			copy := ev
			useEvent = &copy
		}
	}
	if useEvent == nil || useEvent.Outcome != "ok" {
		t.Fatalf("missing cred.use audit: %+v", aud.all())
	}
	detail := string(useEvent.Detail)
	if !strings.Contains(detail, `"host"`) || !strings.Contains(detail, `"status":200`) || strings.Contains(detail, "ghp_supersecret") {
		t.Fatalf("bad cred.use detail: %s", detail)
	}

	// Scope violations are denied before sending anything.
	for _, tc := range []struct {
		name   string
		method string
		path   string
	}{
		{"method", http.MethodPost, "/repos/acme"},
		{"path", http.MethodGet, "/orgs/acme"},
		{"traversal", http.MethodGet, "/repos/../orgs/acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, server.URL+tc.path, nil)
			if _, err := g.Do(context.Background(), req); !errors.Is(err, ErrScopeDenied) {
				t.Fatalf("error = %v, want ErrScopeDenied", err)
			}
		})
	}

	if err := g.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := g.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if len(ls.revoked) != 1 || ls.revoked[0] != lease.ID {
		t.Fatalf("revoked = %+v", ls.revoked)
	}
	if _, err := g.Do(context.Background(), req); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("Do after Close error = %v, want ErrLeaseExpired", err)
	}
	if len(ls.revoked) != 1 {
		t.Fatalf("Close must be idempotent: %+v", ls.revoked)
	}
}

func TestBrokerPrivateIPPolicyAndRedirects(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("final"))
	}))
	defer server.Close()

	// Default configuration refuses loopback/private destinations.
	clk := &testClock{now: time.Now().UTC()}
	vault := &testVault{secrets: map[string][]byte{"nexus/github-token": []byte("tok")}}
	strict := NewBroker(testConfig(false, Scope{Tool: "http_request", Hosts: []string{"127.0.0.1"}}), vault, nil, nil, clk)
	lease := acquireLease(t, strict, "http_request")
	g, err := strict.Grants(context.Background(), []string{lease.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/repos/acme", nil)
	if _, err := g.Do(context.Background(), req); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("private IP error = %v, want ErrScopeDenied", err)
	}
	if hits != 0 {
		t.Fatalf("private target was contacted %d times", hits)
	}
	_ = g.Close()

	// With explicit allow_private_ip, redirects still must not be followed.
	open := NewBroker(testConfig(false, Scope{Tool: "http_request", Hosts: []string{"127.0.0.1"}}), vault, nil, nil, clk)
	cfg := open.config["github"]
	cfg.AllowPrivateIP = true
	open.config["github"] = cfg
	lease = acquireLease(t, open, "http_request")
	g, err = open.Grants(context.Background(), []string{lease.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	defer g.Close()
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/start", nil)
	resp, err := g.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hits != 1 {
		t.Fatalf("redirect followed: status=%d hits=%d", resp.StatusCode, hits)
	}
}

func TestBrokerLeaseExpiryRevocationAndEnv(t *testing.T) {
	clk := &testClock{now: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	vault := &testVault{secrets: map[string][]byte{"nexus/github-token": []byte("tok")}}
	aud := &testAudit{}
	ls := &testLeaseStore{}
	cfg := testConfig(false, Scope{Tool: "http_request", Hosts: []string{"api.github.com"}})
	cc := cfg["github"]
	cc.TTL = 10 * time.Second
	cfg["github"] = cc
	b := NewBroker(cfg, vault, ls, aud, clk)
	lease := acquireLease(t, b, "http_request")
	g, err := b.Grants(context.Background(), []string{lease.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if _, err := g.Env(context.Background(), "GITHUB_TOKEN"); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("Env default error = %v, want ErrScopeDenied", err)
	}

	clk.now = clk.now.Add(11 * time.Second)
	if _, err := g.Do(context.Background(), mustRequest("https://api.github.com/")); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("expired Do error = %v, want ErrLeaseExpired", err)
	}
	if len(ls.expired) != 1 || ls.expired[0] != lease.ID {
		t.Fatalf("expired lease metadata = %+v", ls.expired)
	}
	if _, err := b.Grants(context.Background(), []string{lease.ID}); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("Grants after expiry = %v, want ErrLeaseExpired", err)
	}

	// Revoke is idempotent and makes existing grants unusable.
	lease2 := acquireLease(t, b, "http_request")
	g2, err := b.Grants(context.Background(), []string{lease2.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if err := b.Revoke(context.Background(), lease2.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := b.Revoke(context.Background(), lease2.ID); err != nil {
		t.Fatalf("second Revoke: %v", err)
	}
	if _, err := g2.Do(context.Background(), mustRequest("https://api.github.com/")); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("revoked Do error = %v, want ErrLeaseExpired", err)
	}
	_ = g.Close()

	// Ambient access is explicitly opt-in.
	cfg2 := testConfig(false, Scope{Tool: "http_request", Hosts: []string{"api.github.com"}})
	cc = cfg2["github"]
	cc.AllowAmbient = true
	cfg2["github"] = cc
	aud2 := &testAudit{}
	b2 := NewBroker(cfg2, vault, nil, aud2, clk)
	l3 := acquireLease(t, b2, "http_request")
	g3, err := b2.Grants(context.Background(), []string{l3.ID})
	if err != nil {
		t.Fatalf("Grants: %v", err)
	}
	secret, err := g3.Env(context.Background(), "GITHUB_TOKEN")
	if err != nil || secret != "tok" {
		t.Fatalf("Env = %q, %v", secret, err)
	}
	for _, ev := range aud2.all() {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "tok") && !strings.Contains(string(raw), "token") {
			t.Fatalf("env audit leaked secret: %s", raw)
		}
		if ev.Action == "cred.env" && ev.Outcome != "ok" {
			t.Fatalf("cred.env outcome = %q", ev.Outcome)
		}
	}
	_ = g3.Close()
}

func mustRequest(raw string) *http.Request {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		panic(err)
	}
	return req
}

func TestScopeMatchers(t *testing.T) {
	if !hostMatches([]string{"*.example.com"}, "api.example.com", "api.example.com") {
		t.Fatal("wildcard subdomain did not match")
	}
	if hostMatches([]string{"*.example.com"}, "example.com", "example.com") {
		t.Fatal("bare domain must not match wildcard subdomain")
	}
	if !hostMatches([]string{"api.example.com:8443"}, "api.example.com", "api.example.com:8443") {
		t.Fatal("authority host:port did not match")
	}
	if hostMatches([]string{"api.example.com:8443"}, "api.example.com", "api.example.com:9443") {
		t.Fatal("wrong port matched")
	}
	if !methodMatches([]string{"get"}, http.MethodGet) || methodMatches([]string{"POST"}, http.MethodGet) {
		t.Fatal("method matching wrong")
	}
	if !pathMatches([]string{"/repos/*"}, "/repos/a/b") || pathMatches([]string{"/repos/*"}, "/orgs/a") {
		t.Fatal("path wildcard matching wrong")
	}
	if !pathMatches([]string{"/repos/"}, "/repos/a") || pathMatches([]string{"/repos/"}, "/repos2") {
		t.Fatal("path prefix matching wrong")
	}
	if !pathMatches([]string{"/repos"}, "/repos/a") || pathMatches([]string{"/repos"}, "/repos2") {
		t.Fatal("bare path prefix matching wrong")
	}
	if !pathMatches(nil, "/anything") {
		t.Fatal("empty path scope should match all paths")
	}
}
