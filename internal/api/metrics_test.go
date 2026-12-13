package api_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestMetricsEndpointExposesRequestLatencyAndErrors(t *testing.T) {
	env := newContractEnv(t)

	// newContractEnv already performs one authenticated healthz probe.
	status, _, body := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated healthz = %d, want 401; body=%s", status, truncate(body))
	}
	status, _, body = env.request(http.MethodPost, "/v1/sessions", []byte(`{`), nil)
	if status != http.StatusBadRequest {
		t.Fatalf("malformed create = %d, want 400; body=%s", status, truncate(body))
	}
	status, _, body = env.request(http.MethodGet, "/v1/sessions/ses_metrics_missing", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing session = %d, want 404; body=%s", status, truncate(body))
	}

	status, hdr, body := env.requestAuth(http.MethodGet, "/metrics", nil, nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200; body=%s", status, truncate(body))
	}
	if got := hdr.Get("Content-Type"); !strings.HasPrefix(got, "text/plain; version=0.0.4") {
		t.Fatalf("GET /metrics Content-Type = %q", got)
	}
	if got := hdr.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET /metrics Cache-Control = %q, want no-store", got)
	}

	text := string(body)
	wants := []string{
		`agent_runtime_api_requests_total{method="GET",route="/v1/healthz",status="200"} `,
		`agent_runtime_api_requests_total{method="GET",route="/v1/healthz",status="401"} `,
		`agent_runtime_api_requests_total{method="POST",route="/v1/sessions",status="400"} `,
		`agent_runtime_api_errors_total{code="unauthorized",method="GET",route="/v1/healthz",status="401"} `,
		`agent_runtime_api_errors_total{code="invalid_request",method="POST",route="/v1/sessions",status="400"} `,
		`agent_runtime_api_errors_total{code="session_not_found",method="GET",route="/v1/sessions/{id}",status="404"} `,
		`agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="+Inf"} `,
		`agent_runtime_api_request_duration_seconds_count{method="GET",route="/v1/healthz"} `,
		`agent_runtime_build_info{version="contract-test",commit="contract-test"} 1`,
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, `route="/metrics"`) {
		t.Fatalf("the scrape endpoint must not count itself:\n%s", text)
	}
	if got := metricValue(t, text, `agent_runtime_api_requests_total{method="GET",route="/v1/healthz",status="200"}`); got < 1 {
		t.Fatalf("healthz 200 count = %v, want >= 1", got)
	}
	if got := metricValue(t, text, `agent_runtime_api_errors_total{code="session_not_found",method="GET",route="/v1/sessions/{id}",status="404"}`); got < 1 {
		t.Fatalf("session_not_found count = %v, want >= 1", got)
	}
}

func TestMetricsEndpointRejectsUnsupportedMethodsWithoutAuth(t *testing.T) {
	env := newContractEnv(t)

	status, hdr, body := env.requestAuth(http.MethodPost, "/metrics", nil, nil, "")
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics = %d, want 405; body=%s", status, truncate(body))
	}
	if got := hdr.Get("Allow"); got != "GET" {
		t.Fatalf("POST /metrics Allow = %q, want GET", got)
	}
	var envelope errorEnvelope
	decodeJSON(t, body, &envelope)
	if envelope.Error.Code != "method_not_allowed" {
		t.Fatalf("POST /metrics error code = %q", envelope.Error.Code)
	}
}

func metricValue(t *testing.T, text, sample string) float64 {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, sample+" ") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, sample+" "))
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatalf("parse metric %q value %q: %v", sample, raw, err)
		}
		return value
	}
	t.Fatalf("metric sample %q not found:\n%s", sample, text)
	return 0
}
