package engine_test

// P21 GA hardening: timeout and recovery paths. These tests prove that a tool
// or provider deadline ends the turn with the documented timeout code without
// wedging the session, and that the next turn is accepted and completes.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// blockingTool never returns until its context deadline fires. The engine
// enforces DefaultToolTimeout through tools.InvokeOptions.Timeout.
type blockingTool struct{}

func (blockingTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "read_file",
		Description: "blocks until the tool deadline",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (blockingTool) Call(ctx context.Context, _ tools.Call) (tools.Result, error) {
	<-ctx.Done()
	return tools.Result{}, ctx.Err()
}

// timeoutOnceProvider simulates a provider deadline on the first call and then
// answers normally, mirroring a transient upstream timeout.
type timeoutOnceProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *timeoutOnceProvider) Name() string { return "openai" }

func (p *timeoutOnceProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *timeoutOnceProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *timeoutOnceProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	n := p.calls
	p.calls++
	p.mu.Unlock()

	if n == 0 {
		return provider.ChatResponse{}, context.DeadlineExceeded
	}
	if yield != nil {
		_ = yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: "recovered"})
	}
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: "recovered"},
		FinishReason: domain.FinishStop,
	}, nil
}

// TestToolTimeoutDoesNotWedgeSession drives a tool past DefaultToolTimeout and
// verifies the tool result is a timeout, the turn still completes, and a later
// turn on the same session runs.
func TestToolTimeoutDoesNotWedgeSession(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()
	sess := env.createSession(t)

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := registry.Register(blockingTool{}); err != nil {
		t.Fatalf("register blocking tool: %v", err)
	}
	prov := &toolProvider{}
	eng, err := engine.New(engine.Deps{
		Sessions: env.sessions,
		Provider: prov,
		Tools:    registry,
		Audit:    env.audit,
		Clock:    env.clk,
		Config:   engine.Config{MaxStepsPerTurn: 4, DefaultToolTimeout: 25 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	sink := &captureSink{}
	eng.SetEventSink(sink)
	env.start(t, eng)

	first, err := eng.Submit(ctx, sess.ID, "use the slow tool", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit first turn: %v", err)
	}
	waitForTurn(t, env.sessions, sess.ID, first.TurnID, "completed")

	if !sink.has("tool.finished", func(d map[string]any) bool {
		return d["error_code"] == "timeout" && d["status"] == "failed"
	}) {
		t.Fatal("missing timed-out tool.finished event")
	}

	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	var sawTimeout bool
	for _, m := range msgs {
		if m.Role == domain.RoleTool && strings.Contains(m.Content, `"timeout"`) {
			sawTimeout = true
		}
	}
	if !sawTimeout {
		t.Fatalf("tool timeout not persisted: %+v", msgs)
	}
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")

	second, err := eng.Submit(ctx, sess.ID, "continue", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit after tool timeout: %v", err)
	}
	waitForTurn(t, env.sessions, sess.ID, second.TurnID, "completed")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")
}

// TestProviderTimeoutTurnFailsAndRecovers verifies the provider error path:
// context.DeadlineExceeded is persisted as error_code=timeout, the session
// returns to idle, and the following turn succeeds.
func TestProviderTimeoutTurnFailsAndRecovers(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()
	sess := env.createSession(t)

	prov := &timeoutOnceProvider{}
	eng := env.newEngine(t, prov, engine.Config{MaxStepsPerTurn: 2})
	env.start(t, eng)

	first, err := eng.Submit(ctx, sess.ID, "first", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit first turn: %v", err)
	}
	failed := waitForTurn(t, env.sessions, sess.ID, first.TurnID, "failed")
	if failed.ErrorCode != "timeout" {
		t.Fatalf("error code = %q, want timeout", failed.ErrorCode)
	}
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")

	second, err := eng.Submit(ctx, sess.ID, "second", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit after provider timeout: %v", err)
	}
	waitForTurn(t, env.sessions, sess.ID, second.TurnID, "completed")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")

	prov.mu.Lock()
	calls := prov.calls
	prov.mu.Unlock()
	if calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
}
