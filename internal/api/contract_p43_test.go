package api_test

// P43 contract coverage: the error-code boundaries that P42 did not pin.
//
// P42 records one representative request per client-observable error code plus
// the body/limit/queue caps. This snapshot adds the adjacent edges where the
// mapping can silently drift:
//
//   - cancelling a session with no running/queued work leaves it idle, so a
//     later submit is still accepted (202) rather than session_terminal;
//   - an over-limit body wins over JSON validation, so a malformed oversized
//     request is 413 payload_too_large rather than 400 invalid_request;
//   - integer parsing boundaries for pagination: int overflow is 400, an
//     explicit `+` sign is accepted, and the max int64 cursor is a valid empty
//     page (200) instead of a syntax error;
//   - HEAD on a GET-only route follows net/http's GET/HEAD rule, while the
//     documented `Allow` header stays method-exact.
//
// turn_not_found / internal_error / unavailable still have no black-box trigger
// (see fail_test.go); the docs-sync test in internal/docs pins their documented
// status mapping.
//
// The committed golden file is
// internal/api/testdata/error-boundaries.golden.json. On drift the test writes a
// report to out/contract-surface/error-boundaries/ and fails. Intentional
// changes are accepted with:
//
//	UPDATE_ERROR_BOUNDARIES=1 go test ./internal/api -run TestP43ContractErrorBoundarySnapshot -count=1

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	p43ContractVersion = 1
	p43GoldenRelPath   = "internal/api/testdata/error-boundaries.golden.json"
	p43ReportRelDir    = "out/contract-surface/error-boundaries"
)

func TestP43ContractErrorBoundarySnapshot(t *testing.T) {
	snapshot := collectErrorBoundaries(t)
	got, err := canonicalP43JSON(snapshot)
	if err != nil {
		t.Fatalf("marshal error boundary snapshot: %v", err)
	}

	root := p42RepoRoot(t)
	goldenPath := filepath.Join(root, p43GoldenRelPath)
	if os.Getenv("UPDATE_ERROR_BOUNDARIES") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("write golden snapshot: %v", err)
		}
		t.Logf("updated error boundary snapshot: %s", goldenPath)
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read error boundary golden %s: %v\nrun UPDATE_ERROR_BOUNDARIES=1 go test ./internal/api -run TestP43ContractErrorBoundarySnapshot -count=1", goldenPath, err)
	}
	if bytes.Equal(want, got) {
		return
	}

	diff := buildSurfaceDiff(want, got)
	if err := writeErrorContractReport(filepath.Join(root, p43ReportRelDir), p43GoldenRelPath, diff); err != nil {
		t.Fatalf("write error boundary diff report: %v", err)
	}
	t.Fatalf("HTTP error boundary contract drifted from %s\n%s\nreport: %s\naccept an intentional change with UPDATE_ERROR_BOUNDARIES=1 go test ./internal/api -run TestP43ContractErrorBoundarySnapshot -count=1",
		p43GoldenRelPath, diff.Summary(), filepath.Join(root, p43ReportRelDir))
}

func collectErrorBoundaries(t *testing.T) *errorContractSnapshot {
	t.Helper()

	env := newContractEnv(t)
	snap := &errorContractSnapshot{Version: p43ContractVersion}
	record := func(dst *[]errorContractCase, name, request string, status int, hdr http.Header, body []byte) {
		t.Helper()
		tc, err := errorContractCaseOf(name, request, status, hdr, body)
		if err != nil {
			t.Fatalf("%s: %v; body=%s", name, err, truncate(body))
		}
		*dst = append(*dst, tc)
	}

	// cancel only cancels running/queued turns; with neither, the session stays
	// idle and remains submittable. This is the edge before the terminal state.
	cancelSess := env.createSession(t)
	if st, _, bd := env.requestJSON(http.MethodPost,
		"/v1/sessions/"+cancelSess.ID+"/cancel", nil, nil); !is2xx(st) {
		t.Fatalf("cancel = %d; body=%s", st, truncate(bd))
	}
	status, hdr, body := env.requestJSON(http.MethodPost,
		"/v1/sessions/"+cancelSess.ID+"/turns", map[string]any{"input": "after idle cancel"}, nil)
	record(&snap.Boundaries, "cancel_idle_then_submit", "POST /v1/sessions/{idle}/turns after cancel", status, hdr, body)

	// Body limit is enforced while decoding, before JSON/field validation: an
	// unterminated string that runs past the limit must be 413, not 400.
	malformedOver := []byte(`{"title":"` + strings.Repeat("x", contractMaxBody) + `"}`)
	if len(malformedOver) <= contractMaxBody {
		t.Fatalf("oversized fixture = %d bytes, want > %d", len(malformedOver), contractMaxBody)
	}
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions", malformedOver, nil)
	record(&snap.Errors, "payload_too_large_over_json",
		"POST /v1/sessions (body > 1 MiB, unterminated JSON string)", status, hdr, body)

	sess := env.createSession(t)

	// Integer parsing boundaries on list endpoints.
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions?limit=9223372036854775808", nil, nil)
	record(&snap.Errors, "invalid_request_limit_overflow", "GET /v1/sessions?limit=9223372036854775808",
		status, hdr, body)

	status, hdr, body = env.request(http.MethodGet, "/v1/sessions?limit=%2B1", nil, nil)
	record(&snap.Boundaries, "sessions_limit_explicit_plus", "GET /v1/sessions?limit=%2B1", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/turns?after_seq=9223372036854775807", nil, nil)
	record(&snap.Boundaries, "turns_after_seq_max_int64",
		"GET /v1/sessions/{id}/turns?after_seq=9223372036854775807", status, hdr, body)

	// net/http treats HEAD as GET for a `GET /path` pattern; the response must
	// stay a normal 200 with no error envelope.
	status, hdr, body = env.request(http.MethodHead, "/v1/healthz", nil, nil)
	record(&snap.Boundaries, "head_healthz", "HEAD /v1/healthz", status, hdr, body)

	return snap
}

func canonicalP43JSON(s *errorContractSnapshot) ([]byte, error) {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
