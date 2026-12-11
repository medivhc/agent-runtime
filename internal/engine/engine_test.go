package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

type sinkEvent struct {
	Event string
	Data  map[string]any
}

type captureSink struct {
	mu     sync.Mutex
	events []sinkEvent
}

func (s *captureSink) Publish(_, event string, data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, sinkEvent{Event: event, Data: data})
}

func (s *captureSink) has(event string, pred func(map[string]any) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range s.events {
		if ev.Event == event && (pred == nil || pred(ev.Data)) {
			return true
		}
	}
	return false
}

// toolProvider asks for read_file on the first call and finishes on the second.
type toolProvider struct {
	mu       sync.Mutex
	calls    int
	requests []provider.ChatRequest
}

func (p *toolProvider) Name() string { return "openai" }

func (p *toolProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *toolProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *toolProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	n := p.calls
	p.calls++
	p.requests = append(p.requests, req)
	p.mu.Unlock()

	if n == 0 {
		if yield != nil {
			if err := yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: "checking "}); err != nil {
				return provider.ChatResponse{}, err
			}
		}
		call := domain.ToolCall{ID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"hello.txt"}`)}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, Content: "checking ", ToolCalls: []domain.ToolCall{call}},
			ToolCalls:    []domain.ToolCall{call},
			FinishReason: domain.FinishToolCalls,
			Usage:        domain.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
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
		Usage:        domain.Usage{PromptTokens: 6, CompletionTokens: 1, TotalTokens: 7},
	}, nil
}

func TestTurnLoopStreamsToolsAndPersistsMessages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi from workspace\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}

	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	sess, err := sessions.Create(ctx, session.CreateOptions{
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: dir,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{}); err != nil {
		t.Fatalf("register tools: %v", err)
	}

	prov := &toolProvider{}
	eng, err := engine.New(engine.Deps{
		Sessions: sessions,
		Provider: prov,
		Tools:    registry,
		Clock:    clk,
		Config:   engine.Config{MaxStepsPerTurn: 4},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	sink := &captureSink{}
	eng.SetEventSink(sink)

	go func() { _ = eng.Start(ctx) }()
	if _, err := eng.Submit(ctx, sess.ID, "read hello.txt", engine.SubmitOptions{}); err != nil {
		t.Fatalf("submit: %v", err)
	}

	turn := waitTurn(t, sessions, sess.ID, "completed")
	if string(turn.Finish) != string(domain.FinishStop) {
		t.Fatalf("finish reason = %q, want stop", turn.Finish)
	}

	if !sink.has("message.delta", func(d map[string]any) bool { return d["text"] == "done" }) {
		t.Fatal("missing final message.delta event")
	}
	if !sink.has("tool.started", func(d map[string]any) bool { return d["name"] == "read_file" }) {
		t.Fatal("missing tool.started event")
	}
	if !sink.has("tool.finished", func(d map[string]any) bool {
		return d["name"] == "read_file" && d["status"] == "succeeded"
	}) {
		t.Fatal("missing successful tool.finished event")
	}
	if !sink.has("turn.finished", func(d map[string]any) bool {
		return d["status"] == "completed" && d["finish_reason"] == "stop"
	}) {
		t.Fatal("missing completed turn.finished event")
	}

	msgs, err := sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	var assistantDone, toolResult bool
	for _, m := range msgs {
		switch {
		case m.Role == domain.RoleAssistant && m.Content == "done":
			assistantDone = true
		case m.Role == domain.RoleTool && m.ToolCallID == "call_1":
			toolResult = strings.Contains(m.Content, "hi from workspace")
		}
	}
	if !assistantDone {
		t.Fatalf("assistant final message not persisted: %+v", msgs)
	}
	if !toolResult {
		t.Fatalf("tool result message not persisted: %+v", msgs)
	}

	usage, err := sessions.Usage(ctx, sess.ID)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage.TotalTokens != 13 || usage.PromptTokens != 10 || usage.CompletionTokens != 3 {
		t.Fatalf("usage = %+v, want prompt=10 completion=3 total=13", usage)
	}

	// The second provider call must see the tool result, proving the loop
	// appends the tool message before continuing.
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.requests) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(prov.requests))
	}
	var sawTool bool
	for _, m := range prov.requests[1].Messages {
		if m.Role == domain.RoleTool && m.ToolCallID == "call_1" {
			sawTool = true
		}
	}
	if !sawTool {
		t.Fatalf("second request missing tool result: %+v", prov.requests[1].Messages)
	}
}

func waitTurn(t *testing.T, sessions *session.Manager, sessionID, want string) *session.Turn {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := sessions.ListTurns(context.Background(), sessionID, 0, 0)
		if err == nil && len(turns) > 0 {
			last := turns[len(turns)-1]
			if string(last.Status) == want {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("turn did not reach status %q", want)
	return nil
}
