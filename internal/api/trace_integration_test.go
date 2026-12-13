package api_test

// End-to-end trace integration: a real HTTP API, session manager, engine turn
// loop and tool registry emit tracekit events for session lifecycle, tool
// execution, errors and cancellation. The test also proves that API responses
// and audit records can be correlated with the emitted trace via X-Trace-Id.
//
// TestTracekitIntegrationKeyEvents doubles as the coverage contract for the
// four key categories it drives (api, session, engine, tool): it asserts each
// category's key events exist and that at least three categories are complete.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tools"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

type apiTraceEvent struct {
	Level  string         `json:"level"`
	Trace  string         `json:"trace"`
	Span   string         `json:"span"`
	Parent string         `json:"parent"`
	Event  string         `json:"event"`
	KV     map[string]any `json:"kv"`
}

func readAPITrace(t *testing.T, dir string) []apiTraceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []apiTraceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev apiTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode %s: %v (%q)", name, err, line)
			}
			out = append(out, ev)
		}
		if err := sc.Err(); err != nil {
			_ = f.Close()
			t.Fatalf("scan %s: %v", name, err)
		}
		_ = f.Close()
	}
	return out
}

func findAPITraceEvent(events []apiTraceEvent, name string) (apiTraceEvent, bool) {
	for _, ev := range events {
		if ev.Event == name {
			return ev, true
		}
	}
	return apiTraceEvent{}, false
}

func requireAPITraceEvent(t *testing.T, events []apiTraceEvent, name string) apiTraceEvent {
	t.Helper()
	ev, ok := findAPITraceEvent(events, name)
	if !ok {
		t.Fatalf("missing trace event %q; got %+v", name, events)
	}
	if ev.Trace == "" || ev.Trace == "0" {
		t.Fatalf("trace event %q has no trace id: %+v", name, ev)
	}
	return ev
}

func findAPIRequest(events []apiTraceEvent, path string, status int64) (apiTraceEvent, bool) {
	for _, ev := range events {
		if ev.Event != "api.request" || ev.KV["path"] != path {
			continue
		}
		if traceInt(ev.KV["status"]) == status {
			return ev, true
		}
	}
	return apiTraceEvent{}, false
}

func traceInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}

// traceErrorTool always fails, which drives the tool.error path without
// depending on provider-specific HTTP behavior.
type traceErrorTool struct{}

func (traceErrorTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "trace_error",
		Description: "always fails for trace integration coverage",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (traceErrorTool) Call(context.Context, tools.Call) (tools.Result, error) {
	return tools.Result{}, errors.New("trace integration failure")
}

// traceErrorProvider asks for the failing tool once, then produces a final
// assistant message so the turn completes after the tool error is observed.
type traceErrorProvider struct {
	mu   sync.Mutex
	step int
}

func (p *traceErrorProvider) Name() string { return "openai" }

func (p *traceErrorProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *traceErrorProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *traceErrorProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	step := p.step
	p.step++
	p.mu.Unlock()

	usage := domain.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5, CostUSD: 0.001}
	if step == 0 {
		call := domain.ToolCall{
			ID:        "call_trace_error",
			Name:      "trace_error",
			Arguments: json.RawMessage(`{}`),
		}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, ToolCalls: []domain.ToolCall{call}},
			ToolCalls:    []domain.ToolCall{call},
			FinishReason: domain.FinishToolCalls,
			Usage:        usage,
		}, nil
	}
	if yield != nil {
		if err := yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: "done"}); err != nil {
			return provider.ChatResponse{}, err
		}
	}
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: "done"},
		FinishReason: domain.FinishStop,
		Usage:        usage,
	}, nil
}

func TestTracekitIntegrationKeyEvents(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := registry.Register(traceErrorTool{}); err != nil {
		t.Fatalf("register trace_error: %v", err)
	}
	env := newStreamContractEnvWithTools(t, &traceErrorProvider{}, registry)

	workspace := t.TempDir()
	status, createHeaders, body := env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":     "trace integration",
		"provider":  "openai",
		"model":     "gpt-trace",
		"workspace": workspace,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create session: status = %d; body=%s", status, truncate(body))
	}
	var created sessionResponse
	decodeJSON(t, body, &created)
	createTrace := createHeaders.Get("X-Trace-Id")
	if createTrace == "" {
		t.Fatal("create session response is missing X-Trace-Id")
	}

	turnStatus, submitHeaders, submitBody := env.requestJSON(
		http.MethodPost, "/v1/sessions/"+created.ID+"/turns",
		map[string]any{"input": "trigger an error"}, nil)
	if turnStatus != http.StatusAccepted {
		t.Fatalf("submit turn: status = %d; body=%s", turnStatus, truncate(submitBody))
	}
	var submitted turnResponse
	decodeJSON(t, submitBody, &submitted)
	turnID := submitted.TurnID
	submitTrace := submitHeaders.Get("X-Trace-Id")
	if submitTrace == "" {
		t.Fatal("submit turn response is missing X-Trace-Id")
	}
	env.waitTurnStatus(t, created.ID, turnID, "completed", 5*time.Second)

	status, errorHeaders, _ := env.request(http.MethodGet, "/v1/sessions/ses_trace_missing", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing session: status = %d, want 404", status)
	}
	errorTrace := errorHeaders.Get("X-Trace-Id")
	if errorTrace == "" {
		t.Fatal("404 response is missing X-Trace-Id")
	}

	status, cancelHeaders, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+created.ID+"/cancel", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("cancel session: status = %d; body=%s", status, truncate(body))
	}
	cancelTrace := cancelHeaders.Get("X-Trace-Id")
	if cancelTrace == "" {
		t.Fatal("cancel response is missing X-Trace-Id")
	}

	if err := tracing.Flush(); err != nil {
		t.Fatalf("tracing.Flush: %v", err)
	}
	events := readAPITrace(t, dir)

	// Category 1: session lifecycle. The event inherits the API request span.
	createdEvent := requireAPITraceEvent(t, events, "session.create")
	if createdEvent.Trace != createTrace {
		t.Fatalf("session.create trace = %q, want request trace %q", createdEvent.Trace, createTrace)
	}
	if createdEvent.KV["session"] != created.ID {
		t.Fatalf("session.create kv = %+v", createdEvent.KV)
	}
	apiCreate, ok := findAPIRequest(events, "/v1/sessions", http.StatusCreated)
	if !ok {
		t.Fatalf("missing api.request for POST /v1/sessions")
	}
	if apiCreate.Trace != createTrace {
		t.Fatalf("api.request trace = %q, want %q", apiCreate.Trace, createTrace)
	}

	// Category 2: tool execution, including the error outcome. The engine
	// worker runs asynchronously, but it must reuse the submitting request's
	// trace so a client can follow the turn from POST /turns into tool and
	// provider work.
	toolCall := requireAPITraceEvent(t, events, "tool.call")
	toolError := requireAPITraceEvent(t, events, "tool.error")
	if toolCall.Trace != toolError.Trace {
		t.Fatalf("tool.call trace = %q, tool.error trace = %q", toolCall.Trace, toolError.Trace)
	}
	if toolCall.Trace != submitTrace {
		t.Fatalf("tool.call trace = %q, want submit request trace %q", toolCall.Trace, submitTrace)
	}
	if toolCall.KV["tool"] != "trace_error" || toolCall.KV["call"] != "call_trace_error" {
		t.Fatalf("tool.call kv = %+v", toolCall.KV)
	}
	if toolError.KV["outcome"] != "error" || toolError.Level != "error" {
		t.Fatalf("tool.error = %+v", toolError)
	}
	turnStart := requireAPITraceEvent(t, events, "engine.turn.start")
	if turnStart.Trace != toolCall.Trace {
		t.Fatalf("engine.turn.start trace = %q, tool.call trace = %q", turnStart.Trace, toolCall.Trace)
	}
	if turnStart.Trace != submitTrace {
		t.Fatalf("engine.turn.start trace = %q, want submit request trace %q", turnStart.Trace, submitTrace)
	}
	if turnStart.KV["session"] != created.ID {
		t.Fatalf("engine.turn.start kv = %+v", turnStart.KV)
	}

	// Category 3: cancellation, correlated with the cancel request.
	cancelEvent := requireAPITraceEvent(t, events, "session.cancel")
	engineCancel := requireAPITraceEvent(t, events, "engine.cancel")
	if cancelEvent.Trace != cancelTrace || engineCancel.Trace != cancelTrace {
		t.Fatalf("cancel traces = %q/%q, want %q", cancelEvent.Trace, engineCancel.Trace, cancelTrace)
	}
	if engineCancel.KV["session"] != created.ID {
		t.Fatalf("engine.cancel kv = %+v", engineCancel.KV)
	}

	// Category 4: API error. The 404 is traced and linked to its response.
	apiError, ok := findAPIRequest(events, "/v1/sessions/ses_trace_missing", http.StatusNotFound)
	if !ok {
		t.Fatalf("missing api.request for the 404 response")
	}
	if apiError.Trace != errorTrace {
		t.Fatalf("404 api.request trace = %q, want %q", apiError.Trace, errorTrace)
	}
	if apiError.Level != "warn" {
		t.Fatalf("404 api.request level = %q, want warn", apiError.Level)
	}

	// Audit records carry the same trace id, so persisted history can be joined
	// with tracekit segments.
	audits := env.listSessionAudit(t, created.ID)
	var auditTrace string
	for _, ev := range audits {
		if ev["action"] != "session.create" {
			continue
		}
		if detail, ok := ev["detail"].(map[string]any); ok {
			auditTrace, _ = detail["trace_id"].(string)
		}
	}
	if auditTrace != createTrace {
		t.Fatalf("session.create audit trace_id = %q, want %q", auditTrace, createTrace)
	}

	// Coverage contract: the end-to-end path must exercise at least three
	// distinct key-event categories, and each listed category must emit all of
	// its key events. This keeps a refactor from silently dropping a whole
	// category (for example all engine scheduling events) while the remaining
	// assertions still pass.
	categories := []struct {
		name   string
		events []string
	}{
		{"api", []string{"api.request"}},
		{"session", []string{"session.create", "session.cancel"}},
		{"engine", []string{"engine.turn.start", "engine.cancel"}},
		{"tool", []string{"tool.call", "tool.error"}},
	}
	covered := 0
	for _, cat := range categories {
		complete := true
		for _, name := range cat.events {
			if _, ok := findAPITraceEvent(events, name); !ok {
				complete = false
				t.Logf("trace category %s: missing key event %q", cat.name, name)
			}
		}
		if complete {
			covered++
		}
	}
	if covered < 3 {
		t.Fatalf("trace integration covered %d/%d key-event categories, want >= 3", covered, len(categories))
	}
	t.Logf("trace integration covered %d key-event categories (api, session, engine, tool)", covered)
}
