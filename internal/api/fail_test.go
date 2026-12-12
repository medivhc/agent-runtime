package api

// Unit coverage for the domain-to-HTTP error mapping. These are the codes that
// are hard to trigger deterministically over the wire (500/503) plus the
// turn_not_found sentinel, which has no standalone endpoint.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
)

func TestFailMapsEveryDocumentedErrorCode(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		status    int
		code      string
		retryable bool
	}{
		{"nil becomes internal", nil, http.StatusInternalServerError, "internal_error", false},
		{"unknown becomes internal", errors.New("boom"), http.StatusInternalServerError, "internal_error", false},
		{"deadline is retryable", context.DeadlineExceeded, http.StatusServiceUnavailable, "unavailable", true},
		{"bad request", fmt.Errorf("%w: bad", errBadRequest), http.StatusBadRequest, "invalid_request", false},
		{"session not found", session.ErrSessionNotFound, http.StatusNotFound, "session_not_found", false},
		{"store not found", store.ErrNotFound, http.StatusNotFound, "session_not_found", false},
		{"turn not found", session.ErrTurnNotFound, http.StatusNotFound, "turn_not_found", false},
		{"invalid argument", fmt.Errorf("%w: x", session.ErrInvalidArgument), http.StatusBadRequest, "invalid_request", false},
		{"invalid status", fmt.Errorf("%w: x", session.ErrInvalidStatus), http.StatusBadRequest, "invalid_request", false},
		{"invalid turn status", fmt.Errorf("%w: x", session.ErrInvalidTurnStatus), http.StatusBadRequest, "invalid_request", false},
		{"invalid transition", fmt.Errorf("%w: x", session.ErrInvalidTransition), http.StatusBadRequest, "invalid_request", false},
		{"session terminal", fmt.Errorf("%w: x", session.ErrSessionTerminal), http.StatusConflict, "session_terminal", false},
		{"queue full", fmt.Errorf("%w: x", session.ErrQueueFull), http.StatusConflict, "queue_full", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{}
			rec := httptest.NewRecorder()
			s.fail(rec, tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
			}
			var env errorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v; body=%s", err, rec.Body.String())
			}
			if env.Error.Code != tc.code {
				t.Fatalf("code = %q, want %q", env.Error.Code, tc.code)
			}
			if env.Error.Message == "" {
				t.Fatal("error message is empty")
			}
			if env.Error.Retryable != tc.retryable {
				t.Fatalf("retryable = %v, want %v", env.Error.Retryable, tc.retryable)
			}
		})
	}
}
