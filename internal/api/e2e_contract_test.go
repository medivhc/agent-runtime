package api_test

// End-to-end contract coverage for P3: a real HTTP server, SQLite store,
// session manager, engine turn loop, tool registry and audit chain.

import (
	"context"
	"encoding/json"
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
)

// scriptedToolProvider walks through write_file -> read_file -> final answer.
type scriptedToolProvider struct {
	mu       sync.Mutex
	step     int
	requests []provider.ChatRequest
}

func (p *scriptedToolProvider) Name() string { return "openai" }

func (p *scriptedToolProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *scriptedToolProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *scriptedToolProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	step := p.step
	p.step++
	p.requests = append(p.requests, req)
	p.mu.Unlock()

	usage := domain.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, CostUSD: 0.001}
	emit := func(text string) error {
		if yield == nil {
			return nil
		}
		return yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: text})
	}

	switch step {
	case 0:
		if err := emit("writing "); err != nil {
			return provider.ChatResponse{}, err
		}
		call := domain.ToolCall{
			ID:        "call_write",
			Name:      "write_file",
			Arguments: json.RawMessage(`{"path":"note.txt","content":"hello e2e\n"}`),
		}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, Content: "writing ", ToolCalls: []domain.ToolCall{call}},
			ToolCalls:    []domain.ToolCall{call},
			FinishReason: domain.FinishToolCalls,
			Usage:        usage,
		}, nil
	case 1:
		if err := emit("reading "); err != nil {
			return provider.ChatResponse{}, err
		}
		call := domain.ToolCall{
			ID:        "call_read",
			Name:      "read_file",
			Arguments: json.RawMessage(`{"path":"note.txt"}`),
		}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, Content: "reading ", ToolCalls: []domain.ToolCall{call}},
			ToolCalls:    []domain.ToolCall{call},
			FinishReason: domain.FinishToolCalls,
			Usage:        usage,
		}, nil
	default:
		if err := emit("done"); err != nil {
			return provider.ChatResponse{}, err
		}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, Content: "done"},
			FinishReason: domain.FinishStop,
			Usage:        usage,
		}, nil
	}
}

func (p *scriptedToolProvider) snapshotRequests() []provider.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.ChatRequest(nil), p.requests...)
}

func TestContractToolLoopEndToEnd(t *testing.T) {
	workspace := t.TempDir()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{}); err != nil {
		t.Fatalf("register file tools: %v", err)
	}

	prov := &scriptedToolProvider{}
	env := newStreamContractEnvWithTools(t, prov, registry)

	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":     "e2e tool loop",
		"provider":  "openai",
		"model":     "gpt-e2e",
		"workspace": workspace,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create session: status = %d; body=%s", status, truncate(body))
	}
	var created sessionResponse
	decodeJSON(t, body, &created)

	stream := openSSE(t, env, created.ID)
	turnID := env.submitTurn(t, created.ID, "write and read note.txt")

	finished := stream.waitTurnFinished(t, turnID)
	if got, _ := finished.Data["status"].(string); got != "completed" {
		t.Fatalf("turn.finished status = %q, want completed", got)
	}
	env.waitTurnStatus(t, created.ID, turnID, "completed", 5*time.Second)

	data, err := os.ReadFile(filepath.Join(workspace, "note.txt"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if string(data) != "hello e2e\n" {
		t.Fatalf("written file = %q, want %q", string(data), "hello e2e\n")
	}

	msgs := env.listMessages(t, created.ID)
	wantRoles := []string{"user", "assistant", "tool", "assistant", "tool", "assistant"}
	if len(msgs) != len(wantRoles) {
		t.Fatalf("message count = %d, want %d: %+v", len(msgs), len(wantRoles), msgs)
	}
	for i, want := range wantRoles {
		if got, _ := msgs[i]["role"].(string); got != want {
			t.Fatalf("messages[%d].role = %q, want %q: %+v", i, got, want, msgs)
		}
	}
	if got, _ := msgs[5]["content"].(string); got != "done" {
		t.Fatalf("final assistant content = %q, want done", got)
	}
	if got, _ := msgs[2]["tool_call_id"].(string); got != "call_write" {
		t.Fatalf("first tool_call_id = %q, want call_write", got)
	}
	if got, _ := msgs[4]["tool_call_id"].(string); got != "call_read" {
		t.Fatalf("second tool_call_id = %q, want call_read", got)
	}
	if got, _ := msgs[4]["content"].(string); !strings.Contains(got, "hello e2e") {
		t.Fatalf("read_file result = %q, want file content", got)
	}

	// The third provider request must contain both tool results, proving the
	// loop builds context from persisted messages rather than an in-memory list
	// only.
	requests := prov.snapshotRequests()
	if len(requests) != 3 {
		t.Fatalf("provider calls = %d, want 3", len(requests))
	}
	var sawTool bool
	for _, m := range requests[2].Messages {
		if m.Role == domain.RoleTool && strings.Contains(m.Content, "hello e2e") {
			sawTool = true
		}
	}
	if !sawTool {
		t.Fatalf("third request missing read_file result: %+v", requests[2].Messages)
	}

	sess := env.getSession(t, created.ID)
	if sess.Status != "idle" {
		t.Fatalf("session status = %q, want idle", sess.Status)
	}
	if sess.Usage == nil {
		t.Fatal("session usage is missing")
	}
	if sess.Usage.TotalTokens != 45 || sess.Usage.PromptTokens != 30 || sess.Usage.CompletionTokens != 15 {
		t.Fatalf("session usage = %+v, want prompt=30 completion=15 total=45", sess.Usage)
	}
	if sess.Usage.CostUSD <= 0 {
		t.Fatalf("session cost = %v, want > 0", sess.Usage.CostUSD)
	}

	events := env.waitSessionAudit(t, created.ID, "turn.finish", 2*time.Second)
	actions := make(map[string]int)
	for _, ev := range events {
		action, _ := ev["action"].(string)
		actions[action]++
	}
	for _, want := range []string{
		"session.create", "turn.queued", "turn.start",
		"tool.start", "tool.finish", "turn.finish",
	} {
		if actions[want] == 0 {
			t.Fatalf("audit is missing action %q: %+v", want, events)
		}
	}
	if actions["tool.start"] != 2 || actions["tool.finish"] != 2 {
		t.Fatalf("tool audit counts = start:%d finish:%d, want 2/2", actions["tool.start"], actions["tool.finish"])
	}

	status, _, body = env.request(http.MethodGet, "/v1/audit/verify", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("audit verify: status = %d; body=%s", status, truncate(body))
	}
	var verify struct {
		OK      bool  `json:"ok"`
		Checked int64 `json:"checked"`
	}
	decodeJSON(t, body, &verify)
	if !verify.OK || verify.Checked == 0 {
		t.Fatalf("audit verify = %+v, want ok with checked > 0", verify)
	}
}

// assertAuditAction waits briefly for the audit log to contain the action.
func assertAuditAction(t *testing.T, env *contractEnv, sessionID, action string) {
	t.Helper()
	env.waitSessionAudit(t, sessionID, action, 2*time.Second)
}

func (e *contractEnv) listSessionAudit(t *testing.T, sessionID string) []map[string]any {
	t.Helper()
	status, _, body := e.request(http.MethodGet, "/v1/sessions/"+sessionID+"/audit", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("session audit: status = %d; body=%s", status, truncate(body))
	}
	var out struct {
		Events []map[string]any `json:"events"`
	}
	decodeJSON(t, body, &out)
	return out.Events
}

// waitSessionAudit polls until the audit log contains the wanted action. Engine
// writes audit records synchronously with turn state, but the API client can
// still observe the SSE terminator before the read side sees the last write on
// some SQLite setups.
func (e *contractEnv) waitSessionAudit(t *testing.T, sessionID, action string, limit time.Duration) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(limit)
	var last []map[string]any
	for time.Now().Before(deadline) {
		last = e.listSessionAudit(t, sessionID)
		for _, ev := range last {
			if got, _ := ev["action"].(string); got == action {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("audit action %q did not appear within %s: %+v", action, limit, last)
	return nil
}
