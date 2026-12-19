package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/api"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

func TestStandardIntegrationInterfaces(t *testing.T) {
	// Start with tracing disabled so the trace tail endpoint must still respond
	// 200 text/plain with an empty body.
	if err := tracing.Close(); err != nil {
		t.Fatalf("tracing.Close: %v", err)
	}
	env := newContractEnv(t)

	t.Run("healthz", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodGet, "/healthz", nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /healthz = %d; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		var payload map[string]any
		decodeJSON(t, body, &payload)
		if len(payload) != 4 {
			t.Fatalf("healthz keys = %v, want exactly ok/status/uptime/version", payload)
		}
		if payload["ok"] != true || payload["status"] != "ok" {
			t.Fatalf("healthz body = %v", payload)
		}
		if up, ok := payload["uptime"].(float64); !ok || up < 0 {
			t.Fatalf("healthz uptime = %#v", payload["uptime"])
		}
		if payload["version"] != "contract-test" {
			t.Fatalf("healthz version = %v", payload["version"])
		}
	})

	t.Run("version", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodGet, "/version", nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /version = %d; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		var payload map[string]any
		decodeJSON(t, body, &payload)
		if len(payload) != 1 || payload["version"] != "contract-test" {
			t.Fatalf("version body = %v, want {version: contract-test}", payload)
		}
	})

	t.Run("method not allowed", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodPost, "/healthz", []byte(`{}`), nil, "")
		if status != http.StatusMethodNotAllowed {
			t.Fatalf("POST /healthz = %d; body=%s", status, truncate(body))
		}
		if hdr.Get("Allow") != "GET" {
			t.Fatalf("POST /healthz Allow = %q", hdr.Get("Allow"))
		}
		if got := decodeError(t, body).Error.Code; got != "method_not_allowed" {
			t.Fatalf("POST /healthz code = %q", got)
		}
	})

	t.Run("metrics summary", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodGet, "/metrics", nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /metrics = %d; body=%s", status, truncate(body))
		}
		if !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain; version=0.0.4") {
			t.Fatalf("GET /metrics Content-Type = %q", hdr.Get("Content-Type"))
		}
		text := string(body)
		for _, name := range []string{
			"agent_runtime_requests_total ",
			"agent_runtime_errors_total ",
			"agent_runtime_latency_ms_p99 ",
		} {
			if !strings.Contains(text, name) {
				t.Fatalf("metrics missing %q:\n%s", name, text)
			}
		}
		if got := metricValue(t, text, "agent_runtime_requests_total"); got < 1 {
			t.Fatalf("requests_total = %v, want >= 1", got)
		}
		if got := metricValue(t, text, "agent_runtime_latency_ms_p99"); got <= 0 {
			t.Fatalf("latency_ms_p99 = %v, want > 0", got)
		}

		status, hdr, body = env.requestAuth(http.MethodGet, "/metrics?format=json", nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /metrics?format=json = %d; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		var payload map[string]any
		decodeJSON(t, body, &payload)
		for _, key := range []string{"requests_total", "errors_total", "latency_ms_p99"} {
			if _, ok := payload[key].(float64); !ok {
				t.Fatalf("metrics JSON missing numeric %q: %v", key, payload)
			}
		}
	})

	t.Run("trace tail disabled", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodGet, "/api/trace/tail?lines=200", nil, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /api/trace/tail = %d; body=%s", status, truncate(body))
		}
		if !strings.HasPrefix(hdr.Get("Content-Type"), "text/plain") {
			t.Fatalf("trace tail Content-Type = %q", hdr.Get("Content-Type"))
		}
		if len(body) != 0 {
			t.Fatalf("trace tail while disabled = %q, want empty", body)
		}

		status, _, body = env.requestAuth(http.MethodGet, "/api/trace/tail?lines=0", nil, nil, "")
		if status != http.StatusBadRequest {
			t.Fatalf("GET /api/trace/tail?lines=0 = %d; body=%s", status, truncate(body))
		}
		if got := decodeError(t, body).Error.Code; got != "invalid_request" {
			t.Fatalf("bad lines error code = %q", got)
		}
	})

	t.Run("trace tail active", func(t *testing.T) {
		dir := t.TempDir()
		if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace, Capacity: 256}); err != nil {
			t.Fatalf("tracing.Init: %v", err)
		}
		t.Cleanup(func() { _ = tracing.Close() })
		tracing.Event(nil, tracing.LevelInfo, "synthetic.a", tracing.Str("k", "1"))
		tracing.Event(nil, tracing.LevelInfo, "synthetic.b", tracing.Str("k", "2"))

		server := api.New(api.Deps{Version: "contract-test"})
		ts := httptest.NewServer(server.Handler())
		t.Cleanup(ts.Close)

		resp, err := http.Get(ts.URL + "/api/trace/tail?lines=1")
		if err != nil {
			t.Fatalf("GET trace tail: %v", err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read trace tail: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET trace tail = %d; body=%s", resp.StatusCode, body)
		}
		lines := strings.Split(strings.TrimSpace(string(body)), "\n")
		if len(lines) != 1 || !json.Valid([]byte(lines[0])) {
			t.Fatalf("trace tail lines = %q, want one valid NDJSON line", body)
		}
		var ev map[string]any
		decodeJSON(t, []byte(lines[0]), &ev)
		if ev["event"] == "" {
			t.Fatalf("trace tail event = %v", ev)
		}
	})
}
