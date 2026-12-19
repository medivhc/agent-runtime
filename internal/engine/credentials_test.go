package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

type fakeBroker struct {
	mu           sync.Mutex
	acquireErr   error
	acquireReqs  []cred.LeaseRequest
	grantsCalls  [][]string
	revoked      []string
	active       map[string]bool
	next         int
	grantsClosed []bool
}

func newFakeBroker() *fakeBroker {
	return &fakeBroker{active: map[string]bool{}}
}

func (b *fakeBroker) Acquire(_ context.Context, req cred.LeaseRequest) (cred.Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.acquireReqs = append(b.acquireReqs, req)
	if b.acquireErr != nil {
		return cred.Lease{}, b.acquireErr
	}
	b.next++
	id := "lease_test_" + string(rune('0'+b.next))
	b.active[id] = true
	return cred.Lease{ID: id, CredentialID: req.CredentialID}, nil
}

func (b *fakeBroker) Revoke(_ context.Context, leaseID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revoked = append(b.revoked, leaseID)
	delete(b.active, leaseID)
	return nil
}

func (b *fakeBroker) Grants(_ context.Context, leaseIDs []string) (cred.Grants, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.grantsCalls = append(b.grantsCalls, append([]string(nil), leaseIDs...))
	g := &fakeEngineGrants{broker: b, open: true}
	b.grantsClosed = append(b.grantsClosed, false)
	g.closeIndex = len(b.grantsClosed) - 1
	return g, nil
}

type fakeEngineGrants struct {
	broker     *fakeBroker
	open       bool
	closeIndex int
}

func (g *fakeEngineGrants) Do(context.Context, *http.Request) (*http.Response, error) {
	return nil, errors.New("not used")
}

func (g *fakeEngineGrants) Env(context.Context, string) (string, error) {
	return "", errors.New("not used")
}

func (g *fakeEngineGrants) Close() error {
	g.broker.mu.Lock()
	defer g.broker.mu.Unlock()
	if g.open {
		g.open = false
		g.broker.grantsClosed[g.closeIndex] = true
		for id := range g.broker.active {
			g.broker.revoked = append(g.broker.revoked, id)
			delete(g.broker.active, id)
		}
	}
	return nil
}

type credTool struct {
	mu           sync.Mutex
	calls        int
	sawGrants    bool
	requiredErr  error
	requiredIDs  []string
	requiredCall []string
}

func (t *credTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "cred_tool",
		Description: "test credential tool",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (t *credTool) RequiredCredentials(call tools.Call) ([]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requiredCall = append(t.requiredCall, call.ID)
	if t.requiredErr != nil {
		return nil, t.requiredErr
	}
	if t.requiredIDs != nil {
		return append([]string(nil), t.requiredIDs...), nil
	}
	return []string{"github"}, nil
}

func (t *credTool) Call(_ context.Context, call tools.Call) (tools.Result, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	t.sawGrants = call.Credentials != nil
	return tools.Result{Content: `{"ok":true}`}, nil
}

type oneToolProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *oneToolProvider) Name() string { return "openai" }
func (p *oneToolProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}
func (p *oneToolProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}
func (p *oneToolProvider) ChatStream(_ context.Context, _ provider.ChatRequest, _ func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	n := p.calls
	p.calls++
	p.mu.Unlock()
	if n == 0 {
		call := domain.ToolCall{ID: "call_cred", Name: "cred_tool", Arguments: json.RawMessage(`{"credential":"github"}`)}
		return provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, ToolCalls: []domain.ToolCall{call}},
			ToolCalls:    []domain.ToolCall{call},
			FinishReason: domain.FinishToolCalls,
		}, nil
	}
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: "done"},
		FinishReason: domain.FinishStop,
	}, nil
}

func newCredEngine(t *testing.T, tool *credTool, broker cred.Broker) (*engine.Engine, *session.Manager, *store.Store, *session.Session, audit.Logger) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	logger := audit.NewLogger(st, tools.BasicRedactor{})
	sess, err := sessions.Create(ctx, session.CreateOptions{Provider: "openai", Model: "m", Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := registry.Register(tool); err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(engine.Deps{
		Sessions: sessions,
		Provider: &oneToolProvider{},
		Tools:    registry,
		Cred:     broker,
		Audit:    logger,
		Clock:    clk,
		Config:   engine.Config{MaxStepsPerTurn: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng, sessions, st, sess, logger
}

func runCredTurn(t *testing.T, eng *engine.Engine, sessions *session.Manager, sess *session.Session) *session.Turn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = eng.Start(ctx) }()
	if _, err := eng.Submit(ctx, sess.ID, "use credential", engine.SubmitOptions{}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	return waitTurn(t, sessions, sess.ID, "completed")
}

func TestEngineAcquiresInjectsAndRevokesCredential(t *testing.T) {
	tool := &credTool{}
	broker := newFakeBroker()
	eng, sessions, _, sess, _ := newCredEngine(t, tool, broker)
	turn := runCredTurn(t, eng, sessions, sess)

	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.acquireReqs) != 1 || len(broker.grantsCalls) != 1 {
		t.Fatalf("broker calls: acquire=%+v grants=%+v", broker.acquireReqs, broker.grantsCalls)
	}
	req := broker.acquireReqs[0]
	if req.SessionID != sess.ID || req.TurnID != turn.ID || req.ToolCallID != "call_cred" ||
		req.CredentialID != "github" || req.Purpose != "tool:cred_tool" {
		t.Fatalf("lease request = %+v", req)
	}
	if len(broker.grantsCalls[0]) != 1 || broker.grantsCalls[0][0] != "lease_test_1" {
		t.Fatalf("grants lease ids = %+v", broker.grantsCalls)
	}
	if len(broker.grantsClosed) != 1 || !broker.grantsClosed[0] {
		t.Fatalf("grants were not closed: %+v", broker.grantsClosed)
	}
	revoked := false
	for _, id := range broker.revoked {
		if id == "lease_test_1" {
			revoked = true
		}
	}
	if !revoked {
		t.Fatalf("lease was not revoked: %+v", broker.revoked)
	}
	tool.mu.Lock()
	defer tool.mu.Unlock()
	if tool.calls != 1 || !tool.sawGrants {
		t.Fatalf("tool calls=%d sawGrants=%v", tool.calls, tool.sawGrants)
	}
}

func TestEngineCredentialDeniedSkipsToolAndContinuesTurn(t *testing.T) {
	tool := &credTool{}
	broker := newFakeBroker()
	broker.acquireErr = cred.ErrScopeDenied
	eng, sessions, _, sess, _ := newCredEngine(t, tool, broker)
	runCredTurn(t, eng, sessions, sess)

	tool.mu.Lock()
	calls := tool.calls
	tool.mu.Unlock()
	if calls != 0 {
		t.Fatalf("tool ran %d times despite credential denial", calls)
	}
	msgs, err := sessions.Messages(context.Background(), sess.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var sawDenied, sawDone bool
	for _, m := range msgs {
		if m.Role == domain.RoleTool && m.ToolCallID == "call_cred" {
			if strings.Contains(m.Content, "credential_scope_denied") || strings.Contains(m.Content, "denied") {
				sawDenied = true
			}
		}
		if m.Role == domain.RoleAssistant && m.Content == "done" {
			sawDone = true
		}
	}
	if !sawDenied || !sawDone {
		t.Fatalf("messages denied=%v done=%v: %+v", sawDenied, sawDone, msgs)
	}
}

func TestEngineCredentialRequiredErrorDoesNotAcquire(t *testing.T) {
	tool := &credTool{requiredErr: errors.New("bad arguments")}
	broker := newFakeBroker()
	eng, sessions, _, sess, _ := newCredEngine(t, tool, broker)
	runCredTurn(t, eng, sessions, sess)

	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.acquireReqs) != 0 {
		t.Fatalf("Acquire called after RequiredCredentials error: %+v", broker.acquireReqs)
	}
	tool.mu.Lock()
	defer tool.mu.Unlock()
	if tool.calls != 0 {
		t.Fatalf("tool ran %d times", tool.calls)
	}
}

func TestEngineCredentialUnavailableFailsClosed(t *testing.T) {
	tool := &credTool{}
	eng, sessions, _, sess, _ := newCredEngine(t, tool, nil)
	runCredTurn(t, eng, sessions, sess)

	tool.mu.Lock()
	defer tool.mu.Unlock()
	if tool.calls != 0 {
		t.Fatalf("tool ran %d times without broker", tool.calls)
	}
}
