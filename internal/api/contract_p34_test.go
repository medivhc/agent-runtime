package api_test

// P34 contract coverage for the endpoint pairs that were still only covered on
// their happy path:
//
//   - every route rejects unsupported methods with the same JSON envelope and
//     an exact, sorted Allow header (P28 only sampled five routes);
//   - POST /turns and GET /events validate the session before touching the
//     body or cursor, and the SSE route never leaks stream headers on a 404;
//   - POST /turns rejects malformed/unknown/empty input as invalid_request;
//   - GET /events has an explicit handshake contract (status, stream headers
//     and the absence of the replay-truncation header on a fresh stream).
//
// The success matrix lives in contract_p28_test.go and the reconnect/timeout
// semantics in contract_p33_test.go; this file only adds the missing negative
// and handshake edges.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestP34ContractMethodMatrix(t *testing.T) {
	env := newContractEnv(t)
	base := env.createSession(t)

	cases := []struct {
		name   string
		method string
		path   string
		allow  string
	}{
		{"healthz", http.MethodDelete, "/v1/healthz", "GET"},
		{"version", http.MethodPost, "/v1/version", "GET"},
		{"sessions", http.MethodPut, "/v1/sessions", "GET, POST"},
		{"session detail", http.MethodDelete, "/v1/sessions/" + base.ID, "GET"},
		{"turns", http.MethodDelete, "/v1/sessions/" + base.ID + "/turns", "GET, POST"},
		{"messages", http.MethodPost, "/v1/sessions/" + base.ID + "/messages", "GET"},
		{"events", http.MethodPost, "/v1/sessions/" + base.ID + "/events", "GET"},
		{"cancel", http.MethodGet, "/v1/sessions/" + base.ID + "/cancel", "POST"},
		{"complete", http.MethodGet, "/v1/sessions/" + base.ID + "/complete", "POST"},
		{"session audit", http.MethodPost, "/v1/sessions/" + base.ID + "/audit", "GET"},
		{"audit verify", http.MethodPost, "/v1/audit/verify", "GET"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, hdr, body := env.request(tc.method, tc.path, nil, nil)
			assertJSONContentType(t, hdr)
			assertErrorCode(t, status, body, http.StatusMethodNotAllowed, "method_not_allowed", false)
			if got := hdr.Get("Allow"); got != tc.allow {
				t.Fatalf("%s %s: Allow = %q, want %q", tc.method, tc.path, got, tc.allow)
			}
		})
	}
}

func TestP34ContractSessionRouteErrorPaths(t *testing.T) {
	env := newContractEnv(t)
	base := env.createSession(t)
	missing := "ses_p34_missing"

	t.Run("submit turn checks session before body", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodPost,
			"/v1/sessions/"+missing+"/turns", []byte(`{`), nil)
		assertJSONContentType(t, hdr)
		assertErrorCode(t, status, body, http.StatusNotFound, "session_not_found", false)
	})

	t.Run("events checks session before stream headers", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet,
			"/v1/sessions/"+missing+"/events", nil,
			map[string]string{"Last-Event-ID": "not-a-number"})
		assertJSONContentType(t, hdr)
		assertErrorCode(t, status, body, http.StatusNotFound, "session_not_found", false)
		if got := hdr.Get("Cache-Control"); got == "no-cache" {
			t.Fatalf("404 SSE response leaked Cache-Control: no-cache")
		}
		if got := hdr.Get("X-Accel-Buffering"); got != "" {
			t.Fatalf("404 SSE response leaked X-Accel-Buffering: %q", got)
		}
	})

	t.Run("submit turn body validation", func(t *testing.T) {
		cases := []struct {
			name string
			body []byte
		}{
			{"malformed json", []byte(`{`)},
			{"multiple json values", []byte(`{"input":"ok"} {}`)},
			{"unknown field", []byte(`{"input":"ok","bogus":true}`)},
			{"wrong input type", []byte(`{"input":42}`)},
			{"missing input", []byte(`{}`)},
			{"blank input", []byte(`{"input":"   "}`)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, hdr, body := env.request(http.MethodPost,
					"/v1/sessions/"+base.ID+"/turns", tc.body, nil)
				assertJSONContentType(t, hdr)
				assertErrorCode(t, status, body, http.StatusBadRequest, "invalid_request", false)
			})
		}
	})
}

func TestP34ContractSSEHandshakeHead(t *testing.T) {
	env := newContractEnv(t)
	base := env.createSession(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		env.baseURL+"/v1/sessions/"+base.ID+"/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	wantHeaders := map[string]string{
		"Cache-Control":     "no-cache",
		"Connection":        "keep-alive",
		"X-Accel-Buffering": "no",
	}
	for name, want := range wantHeaders {
		if got := resp.Header.Get(name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if got := resp.Header.Get("X-SSE-Replay-Truncated"); got != "" {
		t.Fatalf("fresh stream sent X-SSE-Replay-Truncated = %q", got)
	}
}
