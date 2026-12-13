package metrics

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestRenderCountersHistogramAndBuildInfo(t *testing.T) {
	registry := New()
	registry.ObserveRequest("GET", "/v1/healthz", 200, 3*time.Millisecond)
	registry.ObserveRequest("GET", "/v1/healthz", 200, 40*time.Millisecond)
	registry.ObserveError("GET", "/v1/healthz", "unauthorized", 401)

	var buf bytes.Buffer
	if err := registry.Render(&buf, BuildInfo{Version: "1.2.3", Commit: "abc123"}); err != nil {
		t.Fatalf("Render: %v", err)
	}
	got := buf.String()

	wants := []string{
		`agent_runtime_api_requests_total{method="GET",route="/v1/healthz",status="200"} 2`,
		`agent_runtime_api_errors_total{code="unauthorized",method="GET",route="/v1/healthz",status="401"} 1`,
		`agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="0.005"} 1`,
		`agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="0.05"} 2`,
		`agent_runtime_api_request_duration_seconds_bucket{method="GET",route="/v1/healthz",le="+Inf"} 2`,
		`agent_runtime_api_request_duration_seconds_count{method="GET",route="/v1/healthz"} 2`,
		`agent_runtime_build_info{version="1.2.3",commit="abc123"} 1`,
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in metrics output:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "# TYPE agent_runtime_api_request_duration_seconds histogram") {
		t.Fatalf("missing histogram TYPE line:\n%s", got)
	}

	// Samples must be stable across renders so scrapes diff cleanly.
	var second bytes.Buffer
	if err := registry.Render(&second, BuildInfo{Version: "1.2.3", Commit: "abc123"}); err != nil {
		t.Fatalf("second Render: %v", err)
	}
	if second.String() != got {
		t.Fatalf("render is not deterministic:\nfirst=%s\nsecond=%s", got, second.String())
	}
}

func TestRenderEscapesLabelValues(t *testing.T) {
	registry := New()
	registry.ObserveError("GET", `/v1/a"b\c`, "code\nx", 500)

	var buf bytes.Buffer
	if err := registry.Render(&buf, BuildInfo{}); err != nil {
		t.Fatalf("Render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `route="/v1/a\"b\\c"`) {
		t.Fatalf("route label not escaped:\n%s", got)
	}
	if !strings.Contains(got, `code="code\nx"`) {
		t.Fatalf("code label not escaped:\n%s", got)
	}
}
