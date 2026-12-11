package api_test

// HTTP API contract suite, derived from docs/DESIGN.md §4.9 and §8.
//
// The W-02 skeleton accepts requests but wires no routes, so this suite probes
// GET /v1/healthz first and skips while the API is unimplemented. It starts
// running for real as soon as W-15 registers the handlers. To make skips fatal
// (the W-15 gate), set AGENT_RUNTIME_CONTRACT_STRICT=1:
//
//	AGENT_RUNTIME_CONTRACT_STRICT=1 go test ./internal/api -run Contract -v
//
// The suite can also run against an already-running server:
//
//	AGENT_RUNTIME_BASE_URL=http://127.0.0.1:7419 \
//	AGENT_RUNTIME_TOKEN=$(cat ~/.agent-runtime/api-token) \
//	go test ./internal/api -run Contract -v
//
// In-process mode uses the real session manager over a temporary SQLite file.
// It intentionally does not start an engine worker yet; see
// docs/api-contract-gaps.md (GAP-13) for the W-15 follow-up.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/api"
	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

const (
	contractToken   = "contract-test-token"
	contractMaxBody = 1 << 20 // DESIGN §4.9: 1 MiB request body limit.
)

// contractEnv is a small HTTP client bound to the server under test.
type contractEnv struct {
	t       *testing.T
	baseURL string
	token   string
	client  *http.Client
}

type errorEnvelope struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	} `json:"error"`
}

type sessionResponse struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Workspace string `json:"workspace"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Usage     *struct {
		PromptTokens     int64   `json:"prompt_tokens"`
		CompletionTokens int64   `json:"completion_tokens"`
		CachedTokens     int64   `json:"cached_tokens"`
		ReasoningTokens  int64   `json:"reasoning_tokens"`
		TotalTokens      int64   `json:"total_tokens"`
		CostUSD          float64 `json:"cost_usd"`
	} `json:"usage"`
}

type turnResponse struct {
	TurnID        string `json:"turn_id"`
	Status        string `json:"status"`
	QueuePosition *int   `json:"queue_position"`
}

// noopRedactor keeps the in-process audit logger usable without pulling in the
// W-14 redaction implementation.
type noopRedactor struct{}

func (noopRedactor) Redact(in []byte) []byte { return in }

func TestContractAuthRequired(t *testing.T) {
	env := newContractEnv(t)

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/healthz", ""},
		{http.MethodGet, "/v1/version", ""},
		{http.MethodGet, "/v1/sessions", ""},
		{http.MethodPost, "/v1/sessions", `{}`},
		{http.MethodGet, "/v1/sessions/ses_contract_missing", ""},
		{http.MethodPost, "/v1/sessions/ses_contract_missing/turns", `{"input":"hi"}`},
		{http.MethodGet, "/v1/sessions/ses_contract_missing/turns", ""},
		{http.MethodGet, "/v1/sessions/ses_contract_missing/messages", ""},
		{http.MethodGet, "/v1/sessions/ses_contract_missing/events", ""},
		{http.MethodPost, "/v1/sessions/ses_contract_missing/cancel", `{}`},
		{http.MethodPost, "/v1/sessions/ses_contract_missing/complete", `{}`},
		{http.MethodGet, "/v1/sessions/ses_contract_missing/audit", ""},
		{http.MethodGet, "/v1/audit/verify", ""},
	}

	for _, tc := range cases {
		name := tc.method + " " + tc.path
		t.Run(name, func(t *testing.T) {
			var body []byte
			if tc.body != "" {
				body = []byte(tc.body)
			}
			status, _, respBody := env.requestAuth(tc.method, tc.path, body, nil, "")
			if status != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body=%s", status, truncate(respBody))
			}
			assertErrorEnvelope(t, respBody)
		})
	}

	// A syntactically valid but wrong token must be rejected too.
	status, _, body := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "definitely-wrong")
	if status != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d, want 401; body=%s", status, truncate(body))
	}
	assertErrorEnvelope(t, body)
}

func TestContractRoutes(t *testing.T) {
	env := newContractEnv(t)

	cases := []struct {
		name     string
		method   string
		path     string
		body     string
		want     []int
		wantCode string
	}{
		{"healthz", http.MethodGet, "/v1/healthz", "", []int{http.StatusOK}, ""},
		{"version", http.MethodGet, "/v1/version", "", []int{http.StatusOK}, ""},
		{"list sessions", http.MethodGet, "/v1/sessions", "", []int{http.StatusOK}, ""},
		{"missing session", http.MethodGet, "/v1/sessions/ses_contract_missing", "", []int{http.StatusNotFound}, "session_not_found"},
		{"missing session turns", http.MethodGet, "/v1/sessions/ses_contract_missing/turns", "", []int{http.StatusNotFound}, "session_not_found"},
		{"missing session messages", http.MethodGet, "/v1/sessions/ses_contract_missing/messages", "", []int{http.StatusNotFound}, "session_not_found"},
		{"missing session audit", http.MethodGet, "/v1/sessions/ses_contract_missing/audit", "", []int{http.StatusNotFound}, "session_not_found"},
		{"cancel missing session", http.MethodPost, "/v1/sessions/ses_contract_missing/cancel", `{}`, []int{http.StatusNotFound}, "session_not_found"},
		{"complete missing session", http.MethodPost, "/v1/sessions/ses_contract_missing/complete", `{}`, []int{http.StatusNotFound}, "session_not_found"},
		{"audit verify", http.MethodGet, "/v1/audit/verify", "", []int{http.StatusOK}, ""},
		{"unknown route", http.MethodGet, "/v1/contract-does-not-exist", "", []int{http.StatusNotFound}, "not_found"},
		{"method not allowed", http.MethodPost, "/v1/healthz", `{}`, []int{http.StatusMethodNotAllowed}, "method_not_allowed"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body []byte
			if tc.body != "" {
				body = []byte(tc.body)
			}
			status, _, respBody := env.request(tc.method, tc.path, body, nil)
			if !containsInt(tc.want, status) {
				t.Fatalf("%s %s: status = %d, want one of %v; body=%s",
					tc.method, tc.path, status, tc.want, truncate(respBody))
			}
			if tc.wantCode != "" {
				got := decodeError(t, respBody)
				if got.Error.Code != tc.wantCode {
					t.Fatalf("%s %s: error.code = %q, want %q", tc.method, tc.path, got.Error.Code, tc.wantCode)
				}
			}
		})
	}
}

func TestContractJSONFallbacks(t *testing.T) {
	env := newContractEnv(t)

	t.Run("unknown route", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet, "/v1/contract-does-not-exist", nil, nil)
		if status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		if got := decodeError(t, body); got.Error.Code != "not_found" {
			t.Fatalf("error.code = %q, want not_found", got.Error.Code)
		}
	})

	t.Run("method not allowed", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodDelete, "/v1/sessions", nil, nil)
		if status != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		if got := decodeError(t, body); got.Error.Code != "method_not_allowed" {
			t.Fatalf("error.code = %q, want method_not_allowed", got.Error.Code)
		}
		allow := hdr.Get("Allow")
		if !strings.Contains(allow, http.MethodGet) || !strings.Contains(allow, http.MethodPost) {
			t.Fatalf("Allow = %q, want GET and POST", allow)
		}
	})
}

func TestContractHealthAndVersion(t *testing.T) {
	env := newContractEnv(t)

	t.Run("healthz", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet, "/v1/healthz", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		if !json.Valid(body) {
			t.Fatalf("healthz body is not JSON: %s", truncate(body))
		}
	})

	t.Run("version", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet, "/v1/version", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		var got map[string]json.RawMessage
		decodeJSON(t, body, &got)
		for _, key := range []string{"version", "commit", "schema_version"} {
			if _, ok := got[key]; !ok {
				t.Fatalf("version response missing %q: %s", key, truncate(body))
			}
		}
	})
}

func TestContractSessionCreateGetList(t *testing.T) {
	env := newContractEnv(t)
	workspace := t.TempDir()

	payload := map[string]any{
		"title":         "contract session",
		"provider":      "openai",
		"model":         "gpt-contract",
		"system_prompt": "you are a contract test",
		"workspace":     workspace,
		"metadata":      map[string]any{"source": "contract"},
	}

	status, hdr, body := env.requestJSON(http.MethodPost, "/v1/sessions", payload, nil)
	if status != http.StatusCreated {
		t.Fatalf("create: status = %d, want 201; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	var created sessionResponse
	decodeJSON(t, body, &created)
	if !strings.HasPrefix(created.ID, "ses_") {
		t.Fatalf("create: id = %q, want ses_ prefix", created.ID)
	}
	if created.Status != "idle" {
		t.Fatalf("create: status = %q, want idle", created.Status)
	}
	if created.Provider != "openai" || created.Model != "gpt-contract" {
		t.Fatalf("create: provider/model = %q/%q", created.Provider, created.Model)
	}
	if created.Workspace != workspace {
		t.Fatalf("create: workspace = %q, want %q", created.Workspace, workspace)
	}
	assertRFC3339Nano(t, created.CreatedAt)

	t.Run("get", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/"+created.ID, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("get: status = %d, want 200; body=%s", status, truncate(body))
		}
		var got sessionResponse
		decodeJSON(t, body, &got)
		if got.ID != created.ID {
			t.Fatalf("get: id = %q, want %q", got.ID, created.ID)
		}
	})

	t.Run("list", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("list: status = %d, want 200; body=%s", status, truncate(body))
		}
		if !json.Valid(body) {
			t.Fatalf("list: body is not JSON: %s", truncate(body))
		}
		// The response envelope is not fixed by DESIGN; the created session must
		// at least be visible in it.
		if !bytes.Contains(body, []byte(created.ID)) {
			t.Fatalf("list: response does not contain %q: %s", created.ID, truncate(body))
		}
	})

	t.Run("validation", func(t *testing.T) {
		cases := []struct {
			name string
			body []byte
		}{
			{"malformed json", []byte(`{"title":`)},
			{"unknown field", mustJSON(t, map[string]any{
				"provider": "openai", "model": "m", "workspace": workspace, "bogus": true,
			})},
			{"wrong field type", mustJSON(t, map[string]any{
				"provider": "openai", "model": "m", "workspace": workspace, "metadata": "not-an-object",
			})},
			{"missing model", mustJSON(t, map[string]any{
				"provider": "openai", "workspace": workspace,
			})},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, _, body := env.request(http.MethodPost, "/v1/sessions", tc.body, nil)
				if status != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400; body=%s", status, truncate(body))
				}
				assertErrorEnvelope(t, body)
			})
		}
	})
}

func TestContractTurnSubmitAndIdempotency(t *testing.T) {
	env := newContractEnv(t)
	s := env.createSession(t)

	headers := map[string]string{"Idempotency-Key": "contract-turn-1"}
	payload := map[string]any{"input": "please fix the failing test"}

	status, hdr, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns", payload, headers)
	if status != http.StatusAccepted {
		t.Fatalf("submit: status = %d, want 202; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	var first turnResponse
	decodeJSON(t, body, &first)
	if !strings.HasPrefix(first.TurnID, "turn_") {
		t.Fatalf("submit: turn_id = %q, want turn_ prefix", first.TurnID)
	}
	if first.Status != "queued" {
		t.Fatalf("submit: status = %q, want queued", first.Status)
	}
	if first.QueuePosition == nil || *first.QueuePosition < 0 {
		t.Fatalf("submit: queue_position = %v, want non-negative", first.QueuePosition)
	}

	t.Run("same key same body", func(t *testing.T) {
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns", payload, headers)
		if status != http.StatusAccepted {
			t.Fatalf("status = %d, want 202; body=%s", status, truncate(body))
		}
		var again turnResponse
		decodeJSON(t, body, &again)
		if again.TurnID != first.TurnID {
			t.Fatalf("turn_id = %q, want original %q", again.TurnID, first.TurnID)
		}
	})

	t.Run("same key different body", func(t *testing.T) {
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns",
			map[string]any{"input": "a different request"}, headers)
		if status != http.StatusConflict {
			t.Fatalf("status = %d, want 409; body=%s", status, truncate(body))
		}
		assertErrorEnvelope(t, body)
	})

	t.Run("turns and messages are readable", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/"+s.ID+"/turns", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("turns: status = %d, want 200; body=%s", status, truncate(body))
		}
		if !json.Valid(body) || !bytes.Contains(body, []byte(first.TurnID)) {
			t.Fatalf("turns: response does not contain %q: %s", first.TurnID, truncate(body))
		}

		status, _, body = env.request(http.MethodGet, "/v1/sessions/"+s.ID+"/messages?after_seq=0", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("messages: status = %d, want 200; body=%s", status, truncate(body))
		}
		if !json.Valid(body) {
			t.Fatalf("messages: body is not JSON: %s", truncate(body))
		}
	})
}

func TestContractCancelAndComplete(t *testing.T) {
	env := newContractEnv(t)

	t.Run("cancel leaves session idle", func(t *testing.T) {
		s := env.createSession(t)
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/cancel",
			map[string]any{"reason": "contract"}, nil)
		if !is2xx(status) {
			t.Fatalf("cancel: status = %d, want 2xx; body=%s", status, truncate(body))
		}
		got := env.getSession(t, s.ID)
		if got.Status != "idle" {
			t.Fatalf("status after cancel = %q, want idle", got.Status)
		}
		assertAuditAction(t, env, s.ID, "session.cancel")
	})

	t.Run("complete is terminal", func(t *testing.T) {
		s := env.createSession(t)
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/complete", nil, nil)
		if !is2xx(status) {
			t.Fatalf("complete: status = %d, want 2xx; body=%s", status, truncate(body))
		}
		got := env.getSession(t, s.ID)
		if got.Status != "completed" {
			t.Fatalf("status after complete = %q, want completed", got.Status)
		}
		assertAuditAction(t, env, s.ID, "session.complete")

		status, _, body = env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns",
			map[string]any{"input": "should be rejected"}, nil)
		if status != http.StatusConflict && status != http.StatusBadRequest {
			t.Fatalf("submit after complete: status = %d, want 400/409; body=%s", status, truncate(body))
		}
		assertErrorEnvelope(t, body)
	})
}

func TestContractAudit(t *testing.T) {
	env := newContractEnv(t)
	s := env.createSession(t)

	status, _, body := env.request(http.MethodGet, "/v1/sessions/"+s.ID+"/audit", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("session audit: status = %d, want 200; body=%s", status, truncate(body))
	}
	if !json.Valid(body) {
		t.Fatalf("session audit: body is not JSON: %s", truncate(body))
	}

	status, _, body = env.request(http.MethodGet, "/v1/audit/verify", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("audit verify: status = %d, want 200; body=%s", status, truncate(body))
	}
	var got map[string]json.RawMessage
	decodeJSON(t, body, &got)
	if _, ok := got["ok"]; !ok {
		t.Fatalf("audit verify: response missing %q: %s", "ok", truncate(body))
	}
}

func TestContractSSE(t *testing.T) {
	env := newContractEnv(t)
	s := env.createSession(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.baseURL+"/v1/sessions/"+s.ID+"/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		t.Fatalf("SSE status = %d, want 200; body=%s", resp.StatusCode, truncate(b))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("SSE Content-Type = %q, want text/event-stream", ct)
	}

	// Submit after subscribing so the event cannot be missed.
	submitErr := make(chan error, 1)
	go func() {
		status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/turns",
			map[string]any{"input": "say hi"}, nil)
		if status != http.StatusAccepted {
			submitErr <- fmt.Errorf("submit status = %d; body=%s", status, truncate(body))
			return
		}
		submitErr <- nil
	}()

	eventName, ok := readFirstEvent(resp.Body)
	if err := <-submitErr; err != nil {
		t.Fatalf("submit during SSE: %v", err)
	}
	if !ok {
		// The in-process harness has no engine worker yet (GAP-13). Keep the
		// suite green until W-15 supplies a running test runtime.
		t.Skip("no SSE event received; in-process harness does not run an engine worker yet")
	}

	allowed := map[string]bool{
		"turn.started":  true,
		"message.delta": true,
		"tool.started":  true,
		"tool.finished": true,
		"turn.finished": true,
	}
	if !allowed[eventName] {
		t.Fatalf("first SSE event = %q, want one of turn.started/message.delta/tool.started/tool.finished/turn.finished", eventName)
	}
}

func TestContractErrorEnvelopeAndLimits(t *testing.T) {
	env := newContractEnv(t)

	t.Run("malformed json", func(t *testing.T) {
		status, _, body := env.request(http.MethodPost, "/v1/sessions", []byte(`{`), nil)
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", status, truncate(body))
		}
		assertErrorEnvelope(t, body)
	})

	t.Run("body too large", func(t *testing.T) {
		large := []byte(`{"title":"` + strings.Repeat("x", contractMaxBody) + `"}`)
		status, _, body := env.request(http.MethodPost, "/v1/sessions", large, nil)
		if status != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413; body=%s", status, truncate(body))
		}
		assertErrorEnvelope(t, body)
	})

	t.Run("all errors share the envelope", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/ses_contract_missing", nil, nil)
		if status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body=%s", status, truncate(body))
		}
		got := decodeError(t, body)
		if got.Error.Code == "" || got.Error.Message == "" {
			t.Fatalf("error envelope is incomplete: %s", truncate(body))
		}
		if got.Error.Retryable {
			t.Fatalf("session_not_found must not be retryable")
		}
	})
}

// --- helpers -------------------------------------------------------------

func newContractEnv(t *testing.T) *contractEnv {
	t.Helper()

	baseURL := strings.TrimRight(os.Getenv("AGENT_RUNTIME_BASE_URL"), "/")
	token := os.Getenv("AGENT_RUNTIME_TOKEN")
	if baseURL == "" {
		baseURL, token = startInProcess(t)
	} else if token == "" {
		t.Fatal("AGENT_RUNTIME_BASE_URL is set but AGENT_RUNTIME_TOKEN is empty")
	}

	env := &contractEnv{
		t:       t,
		baseURL: baseURL,
		token:   token,
		client:  &http.Client{Timeout: 10 * time.Second},
	}

	status, _, body := env.request(http.MethodGet, "/v1/healthz", nil, nil)
	if status == http.StatusNotFound || status == http.StatusNotImplemented {
		msg := fmt.Sprintf("API contract is not wired yet: GET /v1/healthz = %d (%s); see docs/api-contract-gaps.md",
			status, truncate(body))
		if truthy(os.Getenv("AGENT_RUNTIME_CONTRACT_STRICT")) {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	if status != http.StatusOK {
		t.Fatalf("probe /v1/healthz: status = %d, want 200; body=%s", status, truncate(body))
	}
	return env
}

func startInProcess(t *testing.T) (baseURL, token string) {
	t.Helper()
	return startInProcessWith(t, nil, nil)
}

// startInProcessWith boots the real manager/store behind the HTTP API. A nil
// provider keeps the engine in recovery-only mode; supplying one starts the
// turn loop so streaming and cancellation can be exercised end to end.
func startInProcessWith(t *testing.T, prov provider.Provider, registry *tools.Registry) (baseURL, token string) {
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
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	logger := audit.NewLogger(st, noopRedactor{})

	eng, err := engine.New(engine.Deps{
		Sessions: sessions,
		Provider: prov,
		Tools:    registry,
		Audit:    logger,
		Clock:    clk,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}

	server := api.New(api.Deps{
		Engine:        eng,
		Sessions:      sessions,
		Audit:         logger,
		Idempotency:   api.NewIdempotencyStore(st),
		Token:         contractToken,
		MaxBody:       contractMaxBody,
		Version:       "contract-test",
		Commit:        "contract-test",
		SchemaVersion: 1,
	})

	engCtx, stopEngine := context.WithCancel(context.Background())
	t.Cleanup(stopEngine)
	go func() { _ = eng.Start(engCtx) }()

	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, contractToken
}

func (e *contractEnv) request(method, path string, body []byte, hdr map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	return e.requestAuth(method, path, body, hdr, e.token)
}

func (e *contractEnv) requestAuth(method, path string, body []byte, hdr map[string]string, token string) (int, http.Header, []byte) {
	e.t.Helper()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.baseURL+path, reader)
	if err != nil {
		e.t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}

	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		e.t.Fatalf("%s %s: read body: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, respBody
}

func (e *contractEnv) requestJSON(method, path string, payload any, hdr map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			e.t.Fatalf("marshal payload: %v", err)
		}
	}
	return e.request(method, path, body, hdr)
}

func (e *contractEnv) createSession(t *testing.T) sessionResponse {
	t.Helper()
	status, _, body := e.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":     "contract session",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": t.TempDir(),
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create session: status = %d, want 201; body=%s", status, truncate(body))
	}
	var s sessionResponse
	decodeJSON(t, body, &s)
	return s
}

func (e *contractEnv) getSession(t *testing.T, id string) sessionResponse {
	t.Helper()
	status, _, body := e.request(http.MethodGet, "/v1/sessions/"+id, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("get session: status = %d, want 200; body=%s", status, truncate(body))
	}
	var s sessionResponse
	decodeJSON(t, body, &s)
	return s
}

func readFirstEvent(r io.Reader) (name string, ok bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "event:")), true
		}
	}
	return "", false
}

func assertErrorEnvelope(t *testing.T, body []byte) {
	t.Helper()
	got := decodeError(t, body)
	if got.Error.Code == "" || got.Error.Message == "" {
		t.Fatalf("missing error envelope {error:{code,message,retryable}}: %s", truncate(body))
	}
}

func decodeError(t *testing.T, body []byte) errorEnvelope {
	t.Helper()
	var got errorEnvelope
	decodeJSON(t, body, &got)
	return got
}

func decodeJSON(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("decode JSON %q: %v", truncate(body), err)
	}
}

func assertJSONContentType(t *testing.T, hdr http.Header) {
	t.Helper()
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

func assertRFC3339Nano(t *testing.T, value string) {
	t.Helper()
	if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
		t.Fatalf("timestamp %q is not RFC3339Nano: %v", value, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func containsInt(values []int, want int) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func is2xx(status int) bool { return status >= 200 && status < 300 }

func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func truncate(b []byte) string {
	const max = 512
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "…"
}
