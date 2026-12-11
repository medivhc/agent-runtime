package engine_test

// Recovery and multi-session concurrency tests for W-14.

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

type noopRedactor struct{}

func (noopRedactor) Redact(in []byte) []byte { return in }

type engineTestEnv struct {
	dir      string
	st       *store.Store
	sessions *session.Manager
	audit    *audit.LoggerImpl
	clk      clock.Clock
}

func newEngineTestEnv(t *testing.T) *engineTestEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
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
	return &engineTestEnv{
		dir:      dir,
		st:       st,
		sessions: session.NewManager(repo, ids, clk),
		audit:    audit.NewLogger(st, noopRedactor{}),
		clk:      clk,
	}
}

func (e *engineTestEnv) createSession(t *testing.T) *session.Session {
	t.Helper()
	s, err := e.sessions.Create(context.Background(), session.CreateOptions{
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: e.dir,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return s
}

func (e *engineTestEnv) newEngine(t *testing.T, prov provider.Provider, cfg engine.Config) *engine.Engine {
	t.Helper()
	eng, err := engine.New(engine.Deps{
		Sessions: e.sessions,
		Provider: prov,
		Audit:    e.audit,
		Clock:    e.clk,
		Config:   cfg,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	return eng
}

// start launches Start and returns a cancel function that waits for it to
// exit. It is safe to call more than once.
func (e *engineTestEnv) start(t *testing.T, eng *engine.Engine) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = eng.Start(ctx)
		close(done)
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("engine.Start did not stop within 3s")
		}
	}
	t.Cleanup(stop)
	return stop
}

func (e *engineTestEnv) auditActions(t *testing.T, sessionID string) map[string]int {
	t.Helper()
	events, err := e.audit.List(context.Background(), audit.Filter{SessionID: sessionID})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	out := make(map[string]int)
	for _, ev := range events {
		out[ev.Action]++
	}
	return out
}

func (e *engineTestEnv) waitAuditActions(t *testing.T, sessionID string, want map[string]int) map[string]int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]int
	for time.Now().Before(deadline) {
		last = e.auditActions(t, sessionID)
		ok := true
		for action, count := range want {
			if last[action] < count {
				ok = false
				break
			}
		}
		if ok {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("audit actions %+v not reached within 3s: %+v", want, last)
	return nil
}

func (e *engineTestEnv) waitGlobalAuditAction(t *testing.T, action string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		events, err := e.audit.List(context.Background(), audit.Filter{})
		if err != nil {
			t.Fatalf("list all audit: %v", err)
		}
		for _, ev := range events {
			if ev.Action == action {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("global audit action %q did not appear within 3s", action)
}

// gateProvider blocks every model call until release is closed. It records the
// highest number of concurrent calls, which is how the tests observe the
// engine's scheduling limit.
type gateProvider struct {
	mu       sync.Mutex
	calls    int
	inFlight int
	max      int
	started  chan struct{}
	release  chan struct{}
	delay    time.Duration
}

func newGateProvider() *gateProvider {
	return &gateProvider{
		started: make(chan struct{}, 16),
		release: make(chan struct{}),
	}
}

func (p *gateProvider) Name() string { return "openai" }

func (p *gateProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *gateProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *gateProvider) ChatStream(ctx context.Context, req provider.ChatRequest, _ func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	p.inFlight++
	if p.inFlight > p.max {
		p.max = p.inFlight
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()

	select {
	case p.started <- struct{}{}:
	default:
	}

	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return provider.ChatResponse{}, ctx.Err()
		}
	} else if p.delay > 0 {
		timer := time.NewTimer(p.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return provider.ChatResponse{}, ctx.Err()
		}
	}

	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: "ok"},
		FinishReason: domain.FinishStop,
	}, nil
}

func (p *gateProvider) stats() (calls, max int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, p.max
}

// staticProvider always answers with the same content and counts calls.
type staticProvider struct {
	mu      sync.Mutex
	calls   int
	content string
}

func (p *staticProvider) Name() string { return "openai" }

func (p *staticProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *staticProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *staticProvider) ChatStream(ctx context.Context, req provider.ChatRequest, _ func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: p.content},
		FinishReason: domain.FinishStop,
	}, nil
}

func (p *staticProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func waitForTurn(t *testing.T, sessions *session.Manager, sessionID, turnID, want string) *session.Turn {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last *session.Turn
	for time.Now().Before(deadline) {
		turns, err := sessions.ListTurns(context.Background(), sessionID, 0, 0)
		if err == nil {
			for _, turn := range turns {
				if turn.ID == turnID {
					last = turn
					if string(turn.Status) == want {
						return turn
					}
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if last == nil {
		t.Fatalf("turn %s never appeared", turnID)
	}
	t.Fatalf("turn %s status = %q, want %q", turnID, last.Status, want)
	return nil
}

func waitForSessionStatus(t *testing.T, sessions *session.Manager, sessionID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s, err := sessions.Get(context.Background(), sessionID)
		if err == nil && string(s.Status) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s did not reach status %q", sessionID, want)
}

func waitStarted(t *testing.T, ch <-chan struct{}, want int) {
	t.Helper()
	for i := 0; i < want; i++ {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d/%d model calls started", i, want)
		}
	}
}

func expectNoStart(t *testing.T, ch <-chan struct{}, wait time.Duration) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("unexpected model call started while the concurrency limit was full")
	case <-time.After(wait):
	}
}

func TestStartupRecoveryInterruptsRunningTurnAndRepairsToolCalls(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()

	sess := env.createSession(t)
	turn, err := env.sessions.EnqueueTurn(ctx, sess.ID, "write the file")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, err := env.sessions.ClaimNextTurn(ctx, sess.ID)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	// Simulate a crash after the assistant tool call was persisted but before
	// the tool result was written.
	call := domain.ToolCall{
		ID:        "call_crash",
		Name:      "write_file",
		Arguments: json.RawMessage(`{"path":"note.txt","content":"x"}`),
	}
	if _, err := env.sessions.AppendMessage(ctx, domain.Message{
		SessionID: sess.ID,
		TurnID:    turn.ID,
		Role:      domain.RoleAssistant,
		Content:   "working",
		ToolCalls: []domain.ToolCall{call},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	prov := &staticProvider{content: "must not run"}
	eng := env.newEngine(t, prov, engine.Config{})
	env.start(t, eng)

	waitForTurn(t, env.sessions, sess.ID, turn.ID, "interrupted")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")

	if got := prov.count(); got != 0 {
		t.Fatalf("provider calls after recovery = %d, want 0 (tools must not replay)", got)
	}
	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	var synthetic bool
	for _, msg := range msgs {
		if msg.Role == domain.RoleTool && msg.ToolCallID == "call_crash" {
			synthetic = msg.Content == `{"error":"interrupted"}`
		}
	}
	if !synthetic {
		t.Fatalf("missing synthetic interrupted tool result: %+v", msgs)
	}

	actions := env.waitAuditActions(t, sess.ID, map[string]int{
		"turn.interrupted": 1,
		"tool.finish":      1,
	})
	if actions["turn.interrupted"] != 1 {
		t.Fatalf("audit turn.interrupted = %d, want 1: %+v", actions["turn.interrupted"], actions)
	}
	if actions["tool.finish"] != 1 {
		t.Fatalf("audit tool.finish = %d, want 1: %+v", actions["tool.finish"], actions)
	}
	env.waitGlobalAuditAction(t, "session.recover")
}

func TestStartupResumesQueuedTurns(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()
	sess := env.createSession(t)
	turn, err := env.sessions.EnqueueTurn(ctx, sess.ID, "resume me")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	prov := &staticProvider{content: "recovered answer"}
	eng := env.newEngine(t, prov, engine.Config{})
	env.start(t, eng)

	waitForTurn(t, env.sessions, sess.ID, turn.ID, "completed")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")
	if got := prov.count(); got != 1 {
		t.Fatalf("provider calls = %d, want 1", got)
	}
	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != domain.RoleUser || msgs[1].Role != domain.RoleAssistant {
		t.Fatalf("messages = %+v, want user then assistant", msgs)
	}
	if msgs[1].Content != "recovered answer" {
		t.Fatalf("assistant content = %q", msgs[1].Content)
	}
}

func TestConcurrentSessionsRunInParallel(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.createSession(t)
	b := env.createSession(t)

	prov := newGateProvider()
	eng := env.newEngine(t, prov, engine.Config{MaxConcurrentSessions: 2})
	env.start(t, eng)

	ctx := context.Background()
	ta, err := eng.Submit(ctx, a.ID, "a", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit a: %v", err)
	}
	tb, err := eng.Submit(ctx, b.ID, "b", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit b: %v", err)
	}

	waitStarted(t, prov.started, 2)
	if _, max := prov.stats(); max != 2 {
		t.Fatalf("max concurrent model calls = %d, want 2", max)
	}
	close(prov.release)

	waitForTurn(t, env.sessions, a.ID, ta.TurnID, "completed")
	waitForTurn(t, env.sessions, b.ID, tb.TurnID, "completed")
	if calls, _ := prov.stats(); calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
}

func TestConcurrencyLimitAppliesBackpressure(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.createSession(t)
	b := env.createSession(t)
	ctx := context.Background()
	ta, err := env.sessions.EnqueueTurn(ctx, a.ID, "a")
	if err != nil {
		t.Fatalf("enqueue a: %v", err)
	}
	tb, err := env.sessions.EnqueueTurn(ctx, b.ID, "b")
	if err != nil {
		t.Fatalf("enqueue b: %v", err)
	}

	prov := newGateProvider()
	eng := env.newEngine(t, prov, engine.Config{MaxConcurrentSessions: 1})
	env.start(t, eng)

	waitStarted(t, prov.started, 1)
	expectNoStart(t, prov.started, 250*time.Millisecond)
	if _, max := prov.stats(); max != 1 {
		t.Fatalf("max concurrent model calls = %d, want 1", max)
	}

	close(prov.release)
	waitForTurn(t, env.sessions, a.ID, ta.ID, "completed")
	waitForTurn(t, env.sessions, b.ID, tb.ID, "completed")
	if calls, max := prov.stats(); calls != 2 || max != 1 {
		t.Fatalf("provider calls/max = %d/%d, want 2/1", calls, max)
	}
}

func TestSameSessionTurnsAreSerialized(t *testing.T) {
	env := newEngineTestEnv(t)
	sess := env.createSession(t)
	ctx := context.Background()
	first, err := env.sessions.EnqueueTurn(ctx, sess.ID, "first")
	if err != nil {
		t.Fatalf("enqueue first: %v", err)
	}
	second, err := env.sessions.EnqueueTurn(ctx, sess.ID, "second")
	if err != nil {
		t.Fatalf("enqueue second: %v", err)
	}

	prov := newGateProvider()
	prov.release = nil
	prov.delay = 20 * time.Millisecond
	eng := env.newEngine(t, prov, engine.Config{MaxConcurrentSessions: 4})
	env.start(t, eng)

	waitForTurn(t, env.sessions, sess.ID, first.ID, "completed")
	waitForTurn(t, env.sessions, sess.ID, second.ID, "completed")
	if calls, max := prov.stats(); calls != 2 || max != 1 {
		t.Fatalf("provider calls/max = %d/%d, want 2/1", calls, max)
	}

	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4: %+v", len(msgs), msgs)
	}
	want := []domain.Role{domain.RoleUser, domain.RoleAssistant, domain.RoleUser, domain.RoleAssistant}
	for i, role := range want {
		if msgs[i].Role != role {
			t.Fatalf("messages[%d].role = %q, want %q: %+v", i, msgs[i].Role, role, msgs)
		}
	}
	if msgs[0].TurnID != first.ID || msgs[3].TurnID != second.ID {
		t.Fatalf("turn message grouping is wrong: %+v", msgs)
	}
}

type engineTraceEvent struct {
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func TestEngineRecoveryAndWorkersEmitTrace(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelDebug}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	env := newEngineTestEnv(t)
	sess := env.createSession(t)
	turn, err := env.sessions.EnqueueTurn(context.Background(), sess.ID, "trace me")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	eng := env.newEngine(t, &staticProvider{content: "done"}, engine.Config{MaxConcurrentSessions: 2})
	stop := env.start(t, eng)
	waitForTurn(t, env.sessions, sess.ID, turn.ID, "completed")
	stop()
	if err := tracing.Flush(); err != nil {
		t.Fatalf("tracing.Flush: %v", err)
	}

	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil || len(files) == 0 {
		t.Fatalf("trace segments: %v, %v", files, err)
	}
	seen := make(map[string]string)
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open trace: %v", err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev engineTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode trace: %v", err)
			}
			if ev.Trace != "" {
				seen[ev.Event] = ev.Trace
			}
		}
		_ = f.Close()
	}
	for _, want := range []string{
		"engine.recover", "engine.start", "engine.worker.start",
		"engine.turn.start", "engine.worker.stop",
	} {
		if seen[want] == "" {
			t.Fatalf("trace event %q missing or has no trace id: %+v", want, seen)
		}
	}
}
