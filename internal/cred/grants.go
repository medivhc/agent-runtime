package cred

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

var egressTransport = func() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Never route credential-bearing requests through an ambient proxy: the
	// broker itself enforces destination scope and private-IP policy.
	tr.Proxy = nil
	return tr
}()

type grantSet struct {
	broker  *BrokerImpl
	mu      sync.Mutex
	records []*leaseRecord
	closed  bool
}

func (g *grantSet) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if g == nil || g.broker == nil || req == nil || req.URL == nil {
		return nil, ErrCredentialInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	closed := g.closed
	records := append([]*leaseRecord(nil), g.records...)
	g.mu.Unlock()
	if closed {
		return nil, ErrLeaseExpired
	}
	if len(records) == 0 {
		return nil, ErrCredentialInvalid
	}

	target, err := parseTarget(req.URL)
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	out := req.Clone(ctx)
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	out.Method = method

	now := g.broker.now()
	var matched []*leaseRecord
	var expired []*leaseRecord
	needIPCheck := false
	activeCount := 0
	g.broker.mu.Lock()
	for _, rec := range records {
		if rec.revoked || now.After(rec.lease.ExpiresAt) || g.broker.active[rec.lease.ID] != rec {
			if rec != nil && !rec.revoked && now.After(rec.lease.ExpiresAt) &&
				g.broker.active[rec.lease.ID] == rec {
				rec.revoked = true
				clearBytes(rec.secret)
				rec.secret = nil
				delete(g.broker.active, rec.lease.ID)
				expired = append(expired, rec)
			}
			continue
		}
		activeCount++
		if !recordAllows(rec, target.host, target.authority, method, target.path) {
			continue
		}
		if !rec.config.AllowPrivateIP {
			needIPCheck = true
		}
		matched = append(matched, rec)
	}
	g.broker.mu.Unlock()
	if len(expired) > 0 {
		g.broker.finishExpired(ctx, expired, now)
	}

	if len(matched) == 0 {
		if activeCount == 0 {
			return nil, ErrLeaseExpired
		}
		g.auditDenied(ctx, records, target.host, method, "scope_denied")
		return nil, ErrScopeDenied
	}

	if needIPCheck {
		dnsIPs, err := resolveTargetIPs(ctx, target.host)
		if err != nil {
			return nil, err
		}
		blocked := containsBlockedIP(dnsIPs)
		if blocked {
			kept := matched[:0]
			for _, rec := range matched {
				if rec.config.AllowPrivateIP {
					kept = append(kept, rec)
				}
			}
			matched = kept
			if len(matched) == 0 {
				g.auditDenied(ctx, records, target.host, method, "private_ip_denied")
				return nil, ErrScopeDenied
			}
		}
	}

	// Copy header material while holding the broker lock so Close cannot clear
	// the secret concurrently.
	g.broker.mu.Lock()
	active := matched[:0]
	for _, rec := range matched {
		if rec.revoked || now.After(rec.lease.ExpiresAt) || g.broker.active[rec.lease.ID] != rec {
			continue
		}
		value := rec.config.Prefix + string(rec.secret)
		header := rec.config.Header
		if header == "" {
			header = "Authorization"
		}
		out.Header.Set(header, value)
		rec.uses++
		active = append(active, rec)
	}
	g.broker.mu.Unlock()
	matched = active
	if len(matched) == 0 {
		return nil, ErrLeaseExpired
	}

	client := &http.Client{
		Transport: egressTransport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, doErr := client.Do(out)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	outcome := "ok"
	if doErr != nil || status >= 400 {
		outcome = "error"
	}
	for _, rec := range matched {
		g.broker.recordUse(ctx, rec, now)
		detail := map[string]any{
			"host":   target.host,
			"method": method,
			"status": status,
		}
		g.broker.auditEventWithID(ctx, rec.request, rec.lease.ID, "cred.use", outcome, detail)
	}
	if doErr != nil {
		return nil, doErr
	}
	return resp, nil
}

func (g *grantSet) auditDenied(ctx context.Context, records []*leaseRecord, host, method, reason string) {
	var rec *leaseRecord
	for _, candidate := range records {
		if candidate != nil {
			rec = candidate
			break
		}
	}
	if rec == nil {
		return
	}
	g.broker.auditEventWithID(ctx, rec.request, rec.lease.ID, "cred.use", "denied", map[string]any{
		"host":   host,
		"method": method,
		"status": 0,
		"reason": reason,
	})
}

// Env is the opt-in ambient credential escape hatch. It is denied unless the
// matching credential config explicitly sets allow_ambient=true.
func (g *grantSet) Env(ctx context.Context, name string) (string, error) {
	if g == nil || g.broker == nil || strings.TrimSpace(name) == "" {
		return "", ErrCredentialInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	closed := g.closed
	records := append([]*leaseRecord(nil), g.records...)
	g.mu.Unlock()
	if closed {
		return "", ErrLeaseExpired
	}
	now := g.broker.now()
	g.broker.mu.Lock()
	defer g.broker.mu.Unlock()
	var denied *leaseRecord
	for _, rec := range records {
		if rec.revoked || now.After(rec.lease.ExpiresAt) || g.broker.active[rec.lease.ID] != rec {
			continue
		}
		if denied == nil {
			denied = rec
		}
		if rec.config.AllowAmbient {
			detail := map[string]any{"env": strings.TrimSpace(name)}
			g.broker.auditEventWithID(ctx, rec.request, rec.lease.ID, "cred.env", "ok", detail)
			return string(rec.secret), nil
		}
	}
	if denied != nil {
		g.broker.auditEventWithID(ctx, denied.request, denied.lease.ID, "cred.env", "denied", "ambient_denied")
	}
	return "", ErrScopeDenied
}

func (g *grantSet) Close() error {
	if g == nil || g.broker == nil {
		return nil
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	records := g.records
	g.records = nil
	g.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var firstErr error
	for _, rec := range records {
		if err := g.broker.Revoke(ctx, rec.lease.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type requestTarget struct {
	host      string
	authority string
	path      string
}

func parseTarget(u *url.URL) (requestTarget, error) {
	if u == nil {
		return requestTarget{}, ErrCredentialInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" || u.User != nil {
		return requestTarget{}, ErrCredentialInvalid
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	authority := strings.TrimSuffix(strings.ToLower(u.Host), ".")
	rawPath := u.EscapedPath()
	if rawPath == "" {
		rawPath = "/"
	}
	decoded, err := url.PathUnescape(rawPath)
	if err != nil {
		return requestTarget{}, ErrCredentialInvalid
	}
	clean := path.Clean("/" + strings.TrimPrefix(decoded, "/"))
	if clean == "." || clean == "" {
		clean = "/"
	}
	return requestTarget{host: host, authority: authority, path: clean}, nil
}

func resolveTargetIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("cred: resolve target host: %w", err)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

func containsBlockedIP(ips []net.IP) bool {
	for _, ip := range ips {
		if ip == nil {
			continue
		}
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return true
		}
	}
	return false
}

func recordAllows(rec *leaseRecord, host, authority, method, reqPath string) bool {
	tool := toolFromPurpose(rec.request.Purpose)
	for _, sc := range rec.lease.Scopes {
		if !scopeToolMatches(sc.Tool, tool) {
			continue
		}
		if !hostMatches(sc.Hosts, host, authority) {
			continue
		}
		if !methodMatches(sc.Methods, method) {
			continue
		}
		if !pathMatches(sc.Paths, reqPath) {
			continue
		}
		return true
	}
	return false
}

func hostMatches(patterns []string, host, authority string) bool {
	targets := []string{strings.TrimSuffix(strings.ToLower(host), ".")}
	if a := strings.TrimSuffix(strings.ToLower(authority), "."); a != "" && a != targets[0] {
		targets = append(targets, a)
	}
	for _, raw := range patterns {
		pattern := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if pattern == "" {
			continue
		}
		if pattern == "*" {
			return true
		}
		for _, target := range targets {
			if pattern == target {
				return true
			}
			if strings.HasPrefix(pattern, "*.") {
				suffix := strings.TrimPrefix(pattern, "*")
				if strings.HasSuffix(target, suffix) && len(target) > len(suffix) {
					return true
				}
			}
		}
	}
	return false
}

func methodMatches(methods []string, method string) bool {
	if len(methods) == 0 {
		return true
	}
	for _, m := range methods {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m == "*" || m == method {
			return true
		}
	}
	return false
}

func pathMatches(patterns []string, reqPath string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if p == "*" {
			return true
		}
		if strings.HasSuffix(p, "*") {
			if strings.HasPrefix(reqPath, strings.TrimSuffix(p, "*")) {
				return true
			}
			continue
		}
		base := strings.TrimSuffix(p, "/")
		if reqPath == p || reqPath == base || (base != "" && strings.HasPrefix(reqPath, base+"/")) {
			return true
		}
	}
	return false
}
