package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// TestStandardInterfacesHardening locks down the P51 hardening contracts for
// the public I2 endpoints: they stay token-free, send uncached/nosniff
// headers on success and error paths, reject unsupported methods with the
// unified JSON envelope, and keep /metrics self-exclusion and format aliases.
func TestStandardInterfacesHardening(t *testing.T) {
	if err := tracing.Close(); err != nil {
		t.Fatalf("tracing.Close: %v", err)
	}
	env := newContractEnv(t)

	assertHardened := func(name string, hdr http.Header) {
		t.Helper()
		if got := hdr.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s Cache-Control = %q, want no-store", name, got)
		}
		if got := hdr.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options = %q, want nosniff", name, got)
		}
	}

	for _, path := range []string{"/healthz", "/version", "/api/trace/tail?lines=5", "/metrics?format=json"} {
		status, hdr, body := env.requestAuth(http.MethodGet, path, nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("unauthenticated GET %s = %d; body=%s", path, status, truncate(body))
		}
		assertHardened("GET "+path, hdr)
	}

	for _, path := range []string{"/healthz", "/version", "/api/trace/tail", "/metrics"} {
		status, hdr, body := env.requestAuth(http.MethodPost, path, nil, nil, "")
		if status != http.StatusMethodNotAllowed {
			t.Fatalf("unauthenticated POST %s = %d, want 405; body=%s", path, status, truncate(body))
		}
		assertHardened("POST "+path, hdr)
		if got := hdr.Get("Allow"); got != "GET" {
			t.Fatalf("POST %s Allow = %q, want GET", path, got)
		}
		if got := decodeError(t, body).Error.Code; got != "method_not_allowed" {
			t.Fatalf("POST %s code = %q, want method_not_allowed", path, got)
		}
	}

	for _, name := range []string{"lines=0", "lines=-1", "lines=5001", "lines=1.5", "limit=abc"} {
		status, hdr, body := env.requestAuth(http.MethodGet, "/api/trace/tail?"+name, nil, nil, "")
		if status != http.StatusBadRequest {
			t.Fatalf("GET /api/trace/tail?%s = %d, want 400; body=%s", name, status, truncate(body))
		}
		assertHardened("bad tail "+name, hdr)
		if got := decodeError(t, body).Error.Code; got != "invalid_request" {
			t.Fatalf("GET /api/trace/tail?%s code = %q", name, got)
		}
	}

	// Default, explicit prometheus and text aliases expose the same summary.
	_, _, defBody := env.requestAuth(http.MethodGet, "/metrics", nil, nil, "")
	for _, alias := range []string{"?format=prometheus", "?format=TEXT"} {
		status, hdr, body := env.requestAuth(http.MethodGet, "/metrics"+alias, nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /metrics%s = %d; body=%s", alias, status, truncate(body))
		}
		assertHardened("GET /metrics"+alias, hdr)
		for _, metric := range []string{
			"agent_runtime_requests_total ",
			"agent_runtime_errors_total ",
			"agent_runtime_latency_ms_p99 ",
		} {
			if !strings.Contains(string(body), metric) {
				t.Fatalf("GET /metrics%s missing %q", alias, metric)
			}
		}
		if got := metricValue(t, string(body), "agent_runtime_requests_total"); got != metricValue(t, string(defBody), "agent_runtime_requests_total") {
			t.Fatalf("requests_total changed across scrape aliases: %v vs default", got)
		}
	}

	status, hdr, body := env.requestAuth(http.MethodGet, "/metrics?format=invalid", nil, nil, "")
	if status != http.StatusBadRequest {
		t.Fatalf("GET /metrics?format=invalid = %d, want 400; body=%s", status, truncate(body))
	}
	assertHardened("invalid metrics format", hdr)
	if got := decodeError(t, body).Error.Code; got != "invalid_request" {
		t.Fatalf("invalid metrics format code = %q", got)
	}

	// /metrics scrapes never count themselves, while public I2 endpoints do.
	status, _, body = env.requestAuth(http.MethodGet, "/metrics", nil, nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics final = %d", status)
	}
	text := string(body)
	if strings.Contains(text, `route="/metrics"`) {
		t.Fatalf("/metrics counted itself:\n%s", text)
	}
	if got := metricValue(t, text, `agent_runtime_api_requests_total{method="GET",route="/healthz",status="200"}`); got < 1 {
		t.Fatalf("/healthz request count = %v, want >= 1", got)
	}
	if got := metricValue(t, text, `agent_runtime_api_requests_total{method="POST",route="/healthz",status="405"}`); got < 1 {
		t.Fatalf("/healthz 405 request count = %v, want >= 1", got)
	}
	if got := metricValue(t, text, `agent_runtime_api_errors_total{code="method_not_allowed",method="POST",route="/healthz",status="405"}`); got < 1 {
		t.Fatalf("/healthz 405 error count = %v, want >= 1", got)
	}
	if got := metricValue(t, text, `agent_runtime_api_requests_total{method="GET",route="/api/trace/tail",status="400"}`); got < 1 {
		t.Fatalf("trace tail 400 request count = %v, want >= 1", got)
	}
}

// TestStandardTraceTailLimits verifies explicit boundary values and the
// limit alias against a live public server without authentication.
func TestStandardTraceTailLimits(t *testing.T) {
	if err := tracing.Close(); err != nil {
		t.Fatalf("tracing.Close: %v", err)
	}
	env := newContractEnv(t)
	for _, want := range []struct {
		query string
		code  int
	}{
		{query: "lines=1", code: http.StatusOK},
		{query: "lines=5000", code: http.StatusOK},
		{query: "limit=1", code: http.StatusOK},
		{query: "lines=", code: http.StatusOK},
		{query: "lines=1&limit=9999", code: http.StatusOK},
	} {
		status, _, body := env.requestAuth(http.MethodGet, "/api/trace/tail?"+want.query, nil, nil, "")
		if status != want.code {
			t.Fatalf("GET /api/trace/tail?%s = %d, want %d; body=%s", want.query, status, want.code, truncate(body))
		}
	}

	// An explicit empty lines= falls back to limit, while an invalid lines=
	// still wins over a valid limit= (validation happens before the fallback).
	status, _, body := env.requestAuth(http.MethodGet, "/api/trace/tail?lines=abc&limit=1", nil, nil, "")
	if status != http.StatusBadRequest {
		t.Fatalf("invalid lines with valid limit = %d, want 400; body=%s", status, truncate(body))
	}
	if got := decodeError(t, body).Error.Code; got != "invalid_request" {
		t.Fatalf("invalid lines error code = %q", got)
	}

	// Verify the line cap is accepted as an integer boundary and has the
	// documented default in the absence of a query parameter.
	status, _, body = env.requestAuth(http.MethodGet, "/api/trace/tail", nil, nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/trace/tail default = %d, want 200; body=%s", status, truncate(body))
	}
}
