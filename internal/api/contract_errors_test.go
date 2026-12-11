package api_test

// Contract coverage for the documented error-code table (docs/API.md §3.4).
// Every code that a client can observe over HTTP is asserted here; the
// remaining sentinel mappings (503/500/turn_not_found) are covered by the
// in-package unit test in fail_test.go.

import (
	"net/http"
	"strings"
	"testing"
)

func TestContractErrorCodes(t *testing.T) {
	env := newContractEnv(t)

	t.Run("unauthorized", func(t *testing.T) {
		status, _, body := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "")
		assertErrorCode(t, status, body, http.StatusUnauthorized, "unauthorized", false)
	})

	t.Run("invalid_request", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			body   []byte
		}{
			{"malformed json", http.MethodPost, "/v1/sessions", []byte(`{`)},
			{"multiple json values", http.MethodPost, "/v1/sessions", []byte(`{} {}`)},
			{"unknown field", http.MethodPost, "/v1/sessions", []byte(`{"bogus":true}`)},
			{"wrong field type", http.MethodPost, "/v1/sessions", []byte(`{"metadata":"nope"}`)},
			{"invalid limit", http.MethodGet, "/v1/sessions?limit=not-a-number", nil},
			{"invalid status filter", http.MethodGet, "/v1/sessions?status=not-a-status", nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, _, body := env.request(tc.method, tc.path, tc.body, nil)
				assertErrorCode(t, status, body, http.StatusBadRequest, "invalid_request", false)
			})
		}

		// Pagination parameters are validated on nested list endpoints too.
		s := env.createSession(t)
		for _, path := range []string{
			"/v1/sessions/" + s.ID + "/turns?after_seq=abc",
			"/v1/sessions/" + s.ID + "/messages?limit=abc",
			"/v1/sessions/" + s.ID + "/audit?after_seq=abc",
		} {
			status, _, body := env.request(http.MethodGet, path, nil, nil)
			assertErrorCode(t, status, body, http.StatusBadRequest, "invalid_request", false)
		}
	})

	t.Run("payload_too_large", func(t *testing.T) {
		large := []byte(`{"title":"` + strings.Repeat("x", contractMaxBody) + `"}`)
		status, _, body := env.request(http.MethodPost, "/v1/sessions", large, nil)
		assertErrorCode(t, status, body, http.StatusRequestEntityTooLarge, "payload_too_large", false)
	})

	t.Run("session_not_found", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/ses_contract_missing", nil, nil)
		assertErrorCode(t, status, body, http.StatusNotFound, "session_not_found", false)
	})

	t.Run("not_found", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/contract-missing", nil, nil)
		assertErrorCode(t, status, body, http.StatusNotFound, "not_found", false)
	})

	t.Run("method_not_allowed", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodDelete, "/v1/sessions", nil, nil)
		assertErrorCode(t, status, body, http.StatusMethodNotAllowed, "method_not_allowed", false)
		if allow := hdr.Get("Allow"); !strings.Contains(allow, http.MethodGet) || !strings.Contains(allow, http.MethodPost) {
			t.Fatalf("Allow = %q, want GET and POST", allow)
		}
	})

	t.Run("idempotency_conflict", func(t *testing.T) {
		s := env.createSession(t)
		headers := map[string]string{"Idempotency-Key": "contract-error-conflict"}
		path := "/v1/sessions/" + s.ID + "/turns"
		status, _, body := env.requestJSON(http.MethodPost, path, map[string]any{"input": "first"}, headers)
		if status != http.StatusAccepted {
			t.Fatalf("first submit: status = %d, want 202; body=%s", status, truncate(body))
		}
		status, _, body = env.requestJSON(http.MethodPost, path, map[string]any{"input": "second"}, headers)
		assertErrorCode(t, status, body, http.StatusConflict, "idempotency_conflict", false)
	})

	t.Run("session_terminal", func(t *testing.T) {
		s := env.createSession(t)
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/complete", nil, nil)
		if !is2xx(status) {
			t.Fatalf("complete: status = %d; body=%s", status, truncate(body))
		}
		status, _, body = env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns",
			map[string]any{"input": "should be rejected"}, nil)
		assertErrorCode(t, status, body, http.StatusConflict, "session_terminal", false)
	})

	t.Run("queue_full", func(t *testing.T) {
		// The default harness has no provider worker, so queued turns stay
		// queued and the per-session queue limit is observable.
		s := env.createSession(t)
		path := "/v1/sessions/" + s.ID + "/turns"
		for i := 0; i < 8; i++ {
			status, _, body := env.requestJSON(http.MethodPost, path,
				map[string]any{"input": "queued turn"}, nil)
			if status != http.StatusAccepted {
				t.Fatalf("submit %d: status = %d, want 202; body=%s", i, status, truncate(body))
			}
		}
		status, _, body := env.requestJSON(http.MethodPost, path,
			map[string]any{"input": "over the limit"}, nil)
		assertErrorCode(t, status, body, http.StatusConflict, "queue_full", false)
	})
}

func assertErrorCode(t *testing.T, status int, body []byte, wantStatus int, wantCode string, wantRetryable bool) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", status, wantStatus, truncate(body))
	}
	got := decodeError(t, body)
	if got.Error.Code != wantCode {
		t.Fatalf("error.code = %q, want %q; body=%s", got.Error.Code, wantCode, truncate(body))
	}
	if got.Error.Message == "" {
		t.Fatalf("error.message is empty: %s", truncate(body))
	}
	if got.Error.Retryable != wantRetryable {
		t.Fatalf("error.retryable = %v, want %v; body=%s", got.Error.Retryable, wantRetryable, truncate(body))
	}
}
