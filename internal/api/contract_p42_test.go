package api_test

// P42 contract coverage: a golden snapshot of the HTTP error-code surface and
// its numeric boundaries.
//
// P38 pins the success surface (routes, schemas, Allow headers); this snapshot
// pins the failure surface that clients key their retry logic off:
//
//   - every error code reachable over HTTP: status, content type, code,
//     retryable flag, error-object field set and the documented side headers
//     (Allow, Retry-After, X-Client-Limit, WWW-Authenticate);
//   - the numeric edges where those codes start or stop: request body at
//     exactly the 1 MiB limit vs one byte over, pagination limits (default,
//     zero, negative, at max, over max, trailing garbage, int64 overflow) and
//     the per-session queue at cap vs one over.
//
// internal_error / unavailable / turn_not_found cannot be triggered from a
// black-box HTTP request; their mapping is pinned in fail_test.go and listed in
// docs/API.md §3.4, so this snapshot only records codes a client can observe
// on the wire.
//
// The committed golden file is internal/api/testdata/error-contract.golden.json.
// On drift the test writes a leaf-level report to
// out/contract-surface/error-contract/ and fails. Intentional changes are
// accepted with:
//
//	UPDATE_ERROR_CONTRACT=1 go test ./internal/api -run TestP42ContractErrorSnapshot -count=1

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/api"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
)

const (
	p42ContractVersion = 1
	p42GoldenRelPath   = "internal/api/testdata/error-contract.golden.json"
	p42ReportRelDir    = "out/contract-surface/error-contract"
	p42QuotaToken      = "p42-contract-quota-token"
	p42QueueCap        = session.DefaultQueueLimit
)

type errorContractSnapshot struct {
	Version    int                 `json:"version"`
	Errors     []errorContractCase `json:"errors"`
	Boundaries []errorContractCase `json:"boundaries"`
}

// errorContractCase is deliberately shape-only: message text is free-form and
// IDs/timestamps change per run, so only the parts clients branch on are
// recorded.
type errorContractCase struct {
	Name        string            `json:"name"`
	Request     string            `json:"request"`
	Status      int               `json:"status"`
	Code        string            `json:"code,omitempty"`
	Retryable   bool              `json:"retryable"`
	ContentType string            `json:"content_type,omitempty"`
	BodyKeys    []string          `json:"body_keys,omitempty"`
	ErrorKeys   []string          `json:"error_keys,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
}

func TestP42ContractErrorSnapshot(t *testing.T) {
	snapshot := collectErrorContract(t)
	got, err := canonicalErrorContractJSON(snapshot)
	if err != nil {
		t.Fatalf("marshal error contract snapshot: %v", err)
	}

	root := p42RepoRoot(t)
	goldenPath := filepath.Join(root, p42GoldenRelPath)
	if os.Getenv("UPDATE_ERROR_CONTRACT") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("write golden snapshot: %v", err)
		}
		t.Logf("updated error contract snapshot: %s", goldenPath)
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read error contract golden %s: %v\nrun UPDATE_ERROR_CONTRACT=1 go test ./internal/api -run TestP42ContractErrorSnapshot -count=1", goldenPath, err)
	}
	if bytes.Equal(want, got) {
		return
	}

	diff := buildSurfaceDiff(want, got)
	if err := writeErrorContractReport(filepath.Join(root, p42ReportRelDir), p42GoldenRelPath, diff); err != nil {
		t.Fatalf("write error contract diff report: %v", err)
	}
	t.Fatalf("HTTP error contract drifted from %s\n%s\nreport: %s\naccept an intentional change with UPDATE_ERROR_CONTRACT=1 go test ./internal/api -run TestP42ContractErrorSnapshot -count=1",
		p42GoldenRelPath, diff.Summary(), filepath.Join(root, p42ReportRelDir))
}

func collectErrorContract(t *testing.T) *errorContractSnapshot {
	t.Helper()

	env := newContractEnv(t)
	snap := &errorContractSnapshot{Version: p42ContractVersion}

	record := func(dst *[]errorContractCase, name, request string, status int, hdr http.Header, body []byte) errorContractCase {
		t.Helper()
		tc, err := errorContractCaseOf(name, request, status, hdr, body)
		if err != nil {
			t.Fatalf("%s: %v; body=%s", name, err, truncate(body))
		}
		*dst = append(*dst, tc)
		return tc
	}

	// --- error codes -----------------------------------------------------

	unauthStatus, unauthHdr, unauthBody := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "")
	record(&snap.Errors, "unauthorized", "GET /v1/healthz (no bearer token)",
		unauthStatus, unauthHdr, unauthBody)

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"invalid_request_malformed_json", http.MethodPost, "/v1/sessions", []byte(`{`)},
		{"invalid_request_unknown_field", http.MethodPost, "/v1/sessions", []byte(`{"bogus":true}`)},
		{"invalid_request_limit_syntax", http.MethodGet, "/v1/sessions?limit=not-a-number", nil},
		{"invalid_request_limit_trailing_garbage", http.MethodGet, "/v1/sessions?limit=1x", nil},
	} {
		status, hdr, body := env.request(tc.method, tc.path, tc.body, nil)
		record(&snap.Errors, tc.name, tc.method+" "+tc.path, status, hdr, body)
	}

	sess := env.createSession(t)
	status, hdr, body := env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/turns?after_seq=abc", nil, nil)
	record(&snap.Errors, "invalid_request_nested_cursor", "GET /v1/sessions/{id}/turns?after_seq=abc",
		status, hdr, body)

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/turns?after_seq=9223372036854775808", nil, nil)
	record(&snap.Errors, "invalid_request_after_seq_overflow",
		"GET /v1/sessions/{id}/turns?after_seq=9223372036854775808", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/events", nil,
		map[string]string{"Last-Event-ID": "not-a-number"})
	record(&snap.Errors, "bad_request_sse_cursor", "GET /v1/sessions/{id}/events (Last-Event-ID: not-a-number)",
		status, hdr, body)

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/ses_p42_missing", nil, nil)
	record(&snap.Errors, "session_not_found", "GET /v1/sessions/{missing}", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet, "/v1/p42-missing", nil, nil)
	record(&snap.Errors, "not_found", "GET /v1/{unknown}", status, hdr, body)

	status, hdr, body = env.request(http.MethodDelete, "/v1/sessions", nil, nil)
	record(&snap.Errors, "method_not_allowed", "DELETE /v1/sessions", status, hdr, body)

	// Idempotency conflict: same key, different body.
	idemSess := env.createSession(t)
	idemPath := "/v1/sessions/" + idemSess.ID + "/turns"
	idemHdr := map[string]string{"Idempotency-Key": "p42-error-contract"}
	if status, _, body := env.requestJSON(http.MethodPost, idemPath, map[string]any{"input": "first"}, idemHdr); status != http.StatusAccepted {
		t.Fatalf("idempotency first submit = %d; body=%s", status, truncate(body))
	}
	status, hdr, body = env.requestJSON(http.MethodPost, idemPath, map[string]any{"input": "second"}, idemHdr)
	record(&snap.Errors, "idempotency_conflict", "POST /v1/sessions/{id}/turns (reused Idempotency-Key)",
		status, hdr, body)

	// Session terminal: complete, then submit.
	doneSess := env.createSession(t)
	if status, _, body := env.requestJSON(http.MethodPost,
		"/v1/sessions/"+doneSess.ID+"/complete", nil, nil); !is2xx(status) {
		t.Fatalf("complete = %d; body=%s", status, truncate(body))
	}
	status, hdr, body = env.requestJSON(http.MethodPost,
		"/v1/sessions/"+doneSess.ID+"/turns", map[string]any{"input": "late"}, nil)
	record(&snap.Errors, "session_terminal", "POST /v1/sessions/{completed}/turns", status, hdr, body)

	// Body limit: exact limit passes, one byte over is payload_too_large.
	maxBody := exactBodyLimitPayload(t)
	if len(maxBody) != contractMaxBody {
		t.Fatalf("body limit fixture = %d bytes, want %d", len(maxBody), contractMaxBody)
	}
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions", maxBody, nil)
	record(&snap.Boundaries, "body_bytes_at_limit", "POST /v1/sessions (body = 1 MiB)", status, hdr, body)
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions", append(append([]byte(nil), maxBody...), ' '), nil)
	over := record(&snap.Boundaries, "body_bytes_over_limit", "POST /v1/sessions (body = 1 MiB + 1)", status, hdr, body)
	snap.Errors = append(snap.Errors, over)

	// Pagination limits: 0 and negative mean default, over the max clamps.
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"sessions_limit_omitted", ""},
		{"sessions_limit_zero", "?limit=0"},
		{"sessions_limit_negative", "?limit=-1"},
		{"sessions_limit_at_max", "?limit=200"},
		{"sessions_limit_over_max", "?limit=201"},
	} {
		status, hdr, body := env.request(http.MethodGet, "/v1/sessions"+tc.query, nil, nil)
		record(&snap.Boundaries, tc.name, "GET /v1/sessions"+tc.query, status, hdr, body)
	}

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/turns?after_seq=-1", nil, nil)
	record(&snap.Boundaries, "turns_after_seq_negative", "GET /v1/sessions/{id}/turns?after_seq=-1",
		status, hdr, body)

	// Queue depth: submissions at the cap are accepted; one more is queue_full.
	queueSess := env.createSession(t)
	queuePath := "/v1/sessions/" + queueSess.ID + "/turns"
	for i := 1; i < p42QueueCap; i++ {
		if status, _, body := env.requestJSON(http.MethodPost, queuePath,
			map[string]any{"input": "queued"}, nil); status != http.StatusAccepted {
			t.Fatalf("queue depth %d = %d, want 202; body=%s", i, status, truncate(body))
		}
	}
	status, hdr, body = env.requestJSON(http.MethodPost, queuePath, map[string]any{"input": "queued"}, nil)
	queued := record(&snap.Boundaries, "queue_depth_at_cap", "POST /v1/sessions/{id}/turns (queue depth = cap)",
		status, hdr, body)
	if queued.Status != http.StatusAccepted {
		t.Fatalf("queue depth %d = %d, want 202 (session.DefaultQueueLimit changed?)", p42QueueCap, queued.Status)
	}
	status, hdr, body = env.requestJSON(http.MethodPost, queuePath, map[string]any{"input": "over cap"}, nil)
	over = record(&snap.Boundaries, "queue_depth_over_cap", "POST /v1/sessions/{id}/turns (queue depth + 1)", status, hdr, body)
	snap.Errors = append(snap.Errors, over)

	// Quota: one held SSE stream fills the per-client slot; the next request
	// observes 429 with Retry-After and X-Client-Limit.
	snap.Errors = append(snap.Errors, p42QuotaCase(t))

	return snap
}

// exactBodyLimitPayload builds a valid create-session body of exactly
// contractMaxBody bytes by padding the free-form title field.
func exactBodyLimitPayload(t *testing.T) []byte {
	t.Helper()
	prefix := fmt.Sprintf(`{"provider":"openai","model":"p42","workspace":%q,"title":"`, t.TempDir())
	const suffix = `"}`
	pad := contractMaxBody - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatalf("workspace path too long for body limit fixture (%d > %d)", len(prefix)+len(suffix), contractMaxBody)
	}
	return []byte(prefix + strings.Repeat("x", pad) + suffix)
}

func p42QuotaCase(t *testing.T) errorContractCase {
	t.Helper()

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}

	clk := clock.System{}
	ids := id.New()
	sessions := session.NewManager(session.NewSQLRepository(st, ids, clk), ids, clk)
	srv := api.New(api.Deps{
		Sessions:             sessions,
		Token:                p42QuotaToken,
		MaxRequestsPerClient: 1,
		Version:              "p42-contract",
		SchemaVersion:        1,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	sess, err := sessions.Create(ctx, session.CreateOptions{
		Provider:  "openai",
		Model:     "p42",
		Workspace: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Hold the only per-client slot open with an SSE request.
	sseCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet,
		ts.URL+"/v1/sessions/"+sess.ID+"/events", nil)
	if err != nil {
		t.Fatalf("sse request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+p42QuotaToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	health, err := http.NewRequest(http.MethodGet, ts.URL+"/v1/healthz", nil)
	if err != nil {
		t.Fatalf("healthz request: %v", err)
	}
	health.Header.Set("Authorization", "Bearer "+p42QuotaToken)
	qresp, err := http.DefaultClient.Do(health)
	if err != nil {
		t.Fatalf("quota request: %v", err)
	}
	defer qresp.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(qresp.Body); err != nil {
		t.Fatalf("read quota body: %v", err)
	}

	tc, err := errorContractCaseOf("client_quota_exceeded", "GET /v1/healthz (per-client slot held by SSE)",
		qresp.StatusCode, qresp.Header, body.Bytes())
	if err != nil {
		t.Fatalf("quota case: %v", err)
	}
	return tc
}

func errorContractCaseOf(name, request string, status int, hdr http.Header, body []byte) (errorContractCase, error) {
	tc := errorContractCase{
		Name:        name,
		Request:     request,
		Status:      status,
		ContentType: hdr.Get("Content-Type"),
	}
	for _, h := range []string{"Allow", "WWW-Authenticate", "Retry-After", "X-Client-Limit"} {
		if v := hdr.Get(h); v != "" {
			if tc.Headers == nil {
				tc.Headers = map[string]string{}
			}
			tc.Headers[h] = v
		}
	}
	if status < 400 {
		return tc, nil
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return tc, fmt.Errorf("decode error envelope: %w", err)
	}
	tc.BodyKeys = sortedKeys(envelope)
	var errBody map[string]json.RawMessage
	if raw, ok := envelope["error"]; ok {
		if err := json.Unmarshal(raw, &errBody); err != nil {
			return tc, fmt.Errorf("decode error object: %w", err)
		}
		tc.ErrorKeys = sortedKeys(errBody)
		if raw, ok := errBody["code"]; ok {
			_ = json.Unmarshal(raw, &tc.Code)
		}
		if raw, ok := errBody["retryable"]; ok {
			_ = json.Unmarshal(raw, &tc.Retryable)
		}
	}
	return tc, nil
}

func p42RepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func canonicalErrorContractJSON(s *errorContractSnapshot) ([]byte, error) {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func writeErrorContractReport(dir, golden string, d *surfaceDiff) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	d.Golden = golden
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(dir, "error-contract-report.json"), raw, 0o644); err != nil {
		return err
	}

	var md strings.Builder
	fmt.Fprintf(&md, "# HTTP error contract drift\n\n")
	fmt.Fprintf(&md, "Golden: `%s`\n\n", golden)
	fmt.Fprintf(&md, "- Added: %d\n- Removed: %d\n- Changed: %d\n\n", len(d.Added), len(d.Removed), len(d.Changed))
	writeRows := func(title string, rows []surfaceLeaf) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(&md, "## %s\n\n| Path | Value |\n|---|---|\n", title)
		for _, leaf := range rows {
			fmt.Fprintf(&md, "| `%s` | `%v` |\n", leaf.Path, leaf.Value)
		}
		md.WriteString("\n")
	}
	writeRows("Added", d.Added)
	writeRows("Removed", d.Removed)
	if len(d.Changed) > 0 {
		md.WriteString("## Changed\n\n| Path | Old | New |\n|---|---|---|\n")
		for _, c := range d.Changed {
			fmt.Fprintf(&md, "| `%s` | `%v` | `%v` |\n", c.Path, c.Old, c.New)
		}
		md.WriteString("\n")
	}
	return os.WriteFile(filepath.Join(dir, "error-contract-report.md"), []byte(md.String()), 0o644)
}
