package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/store"
)

type seqGenerator struct {
	mu sync.Mutex
	n  int
}

func (g *seqGenerator) New(prefix string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return fmt.Sprintf("%s%06d", prefix, g.n), nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestManager(t *testing.T) (*Manager, *SQLRepository, *fakeClock) {
	t.Helper()
	ctx := context.Background()
	path := t.TempDir() + "/agent.db"
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	clk := &fakeClock{now: time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)}
	repo := NewSQLRepository(st, &seqGenerator{}, clk)
	return NewManager(repo, &seqGenerator{}, clk), repo, clk
}

func createTestSession(t *testing.T, m *Manager) *Session {
	t.Helper()
	s, err := m.Create(context.Background(), CreateOptions{
		Title:        "test session",
		Provider:     "openai",
		Model:        "gpt-test",
		SystemPrompt: "you are a test",
		Workspace:    "/tmp/workspace",
		Metadata:     map[string]any{"k": "v"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return s
}

func TestCreateGetListAndStatusTransitions(t *testing.T) {
	ctx := context.Background()
	m, _, clk := newTestManager(t)

	s := createTestSession(t, m)
	if s.ID == "" || s.Status != StatusIdle {
		t.Fatalf("created session = %+v", s)
	}

	got, err := m.Get(ctx, s.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != s.Title || got.Metadata["k"] != "v" {
		t.Fatalf("Get = %+v", got)
	}

	clk.Advance(time.Minute)
	s2, err := m.Create(ctx, CreateOptions{Provider: "openai", Model: "gpt-test", Workspace: "/tmp/ws2"})
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}

	list, err := m.List(ctx, "", 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List length = %d, want 2", len(list))
	}
	if list[0].ID != s2.ID {
		t.Fatalf("List first = %q, want newest %q", list[0].ID, s2.ID)
	}

	page, err := m.List(ctx, s2.ID, 1)
	if err != nil {
		t.Fatalf("List page: %v", err)
	}
	if len(page) != 1 || page[0].ID != s.ID {
		t.Fatalf("List page = %+v, want session %q", page, s.ID)
	}

	if err := m.SetStatus(ctx, s.ID, StatusRunning); err != nil {
		t.Fatalf("SetStatus running: %v", err)
	}
	if err := m.SetStatus(ctx, s.ID, StatusCompleted); err != nil {
		t.Fatalf("SetStatus completed: %v", err)
	}
	if err := m.SetStatus(ctx, s.ID, StatusIdle); !errors.Is(err, ErrSessionTerminal) {
		t.Fatalf("completed -> idle error = %v, want ErrSessionTerminal", err)
	}
	if err := m.SetStatus(ctx, s.ID, Status("bogus")); !errors.Is(err, ErrInvalidStatus) {
		t.Fatalf("invalid status error = %v, want ErrInvalidStatus", err)
	}
}

func TestCreateValidation(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	cases := []CreateOptions{
		{Model: "m", Workspace: "w"},
		{Provider: "p", Workspace: "w"},
		{Provider: "p", Model: "m"},
	}
	for _, c := range cases {
		if _, err := m.Create(ctx, c); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("Create(%+v) error = %v, want ErrInvalidArgument", c, err)
		}
	}
}

func TestTurnLifecycleQueueAndMessages(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	t1, err := m.EnqueueTurn(ctx, s.ID, "first")
	if err != nil {
		t.Fatalf("EnqueueTurn first: %v", err)
	}
	t2, err := m.EnqueueTurn(ctx, s.ID, "second")
	if err != nil {
		t.Fatalf("EnqueueTurn second: %v", err)
	}
	if t1.Seq != 1 || t2.Seq != 2 {
		t.Fatalf("turn seqs = %d, %d; want 1, 2", t1.Seq, t2.Seq)
	}

	// Queued input must not be visible to an earlier turn's context.
	msgs, err := m.Messages(ctx, s.ID, 0, 0)
	if err != nil {
		t.Fatalf("Messages before claim: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("messages before claim = %d, want 0", len(msgs))
	}

	claimed, err := m.ClaimNextTurn(ctx, s.ID)
	if err != nil {
		t.Fatalf("ClaimNextTurn: %v", err)
	}
	if claimed == nil || claimed.ID != t1.ID || claimed.Status != TurnRunning {
		t.Fatalf("claimed = %+v", claimed)
	}
	cur, err := m.Get(ctx, s.ID)
	if err != nil {
		t.Fatalf("Get after claim: %v", err)
	}
	if cur.Status != StatusRunning {
		t.Fatalf("session status = %q, want running", cur.Status)
	}
	msgs, err = m.Messages(ctx, s.ID, 0, 0)
	if err != nil {
		t.Fatalf("Messages after claim: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "first" || msgs[0].Role != domain.RoleUser {
		t.Fatalf("messages after claim = %+v", msgs)
	}

	if again, err := m.ClaimNextTurn(ctx, s.ID); err != nil || again != nil {
		t.Fatalf("second claim = %+v, %v; want nil, nil", again, err)
	}

	if err := m.FinishTurn(ctx, t1.ID, TurnCompleted, domain.FinishStop, "", ""); err != nil {
		t.Fatalf("FinishTurn: %v", err)
	}
	cur, _ = m.Get(ctx, s.ID)
	if cur.Status != StatusIdle {
		t.Fatalf("session status after finish = %q, want idle", cur.Status)
	}
	if err := m.FinishTurn(ctx, t1.ID, TurnCompleted, domain.FinishStop, "", ""); !errors.Is(err, ErrTurnNotRunning) {
		t.Fatalf("second finish error = %v, want ErrTurnNotRunning", err)
	}

	claimed, err = m.ClaimNextTurn(ctx, s.ID)
	if err != nil || claimed == nil || claimed.ID != t2.ID {
		t.Fatalf("claim second = %+v, %v", claimed, err)
	}
	msgs, _ = m.Messages(ctx, s.ID, 0, 0)
	if len(msgs) != 2 || msgs[1].Content != "second" {
		t.Fatalf("messages after second claim = %+v", msgs)
	}
	if err := m.FinishTurn(ctx, t2.ID, TurnCancelled, domain.FinishError, "cancelled", "user cancel"); err != nil {
		t.Fatalf("FinishTurn cancelled: %v", err)
	}
}

func TestEnqueueRejectsTerminalAndEmptyInput(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	if _, err := m.EnqueueTurn(ctx, s.ID, "   "); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty input error = %v, want ErrInvalidArgument", err)
	}
	if err := m.SetStatus(ctx, s.ID, StatusCompleted); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if _, err := m.EnqueueTurn(ctx, s.ID, "later"); !errors.Is(err, ErrSessionTerminal) {
		t.Fatalf("terminal enqueue error = %v, want ErrSessionTerminal", err)
	}
}

func TestQueueLimit(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	for i := 0; i < DefaultQueueLimit; i++ {
		if _, err := m.EnqueueTurn(ctx, s.ID, fmt.Sprintf("turn %d", i)); err != nil {
			t.Fatalf("EnqueueTurn %d: %v", i, err)
		}
	}
	if _, err := m.EnqueueTurn(ctx, s.ID, "overflow"); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("overflow error = %v, want ErrQueueFull", err)
	}
}

func TestCancelQueued(t *testing.T) {
	ctx := context.Background()
	m, repo, _ := newTestManager(t)
	s := createTestSession(t, m)
	if _, err := m.EnqueueTurn(ctx, s.ID, "one"); err != nil {
		t.Fatalf("enqueue one: %v", err)
	}
	if _, err := m.EnqueueTurn(ctx, s.ID, "two"); err != nil {
		t.Fatalf("enqueue two: %v", err)
	}
	n, err := m.CancelQueued(ctx, s.ID, "")
	if err != nil {
		t.Fatalf("CancelQueued: %v", err)
	}
	if n != 2 {
		t.Fatalf("cancelled = %d, want 2", n)
	}
	if claimed, err := m.ClaimNextTurn(ctx, s.ID); err != nil || claimed != nil {
		t.Fatalf("claim after cancel = %+v, %v", claimed, err)
	}
	msgs, _ := repo.Messages(ctx, s.ID, 0, 0)
	if len(msgs) != 0 {
		t.Fatalf("messages after cancel = %d, want 0", len(msgs))
	}
}

func TestAppendMessagesAndContext(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	appendMsg := func(role domain.Role, content string, calls ...domain.ToolCall) domain.Message {
		t.Helper()
		seq, err := m.AppendMessage(ctx, domain.Message{
			SessionID: s.ID,
			Role:      role,
			Content:   content,
			ToolCalls: calls,
		})
		if err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
		return domain.Message{Role: role, Content: content, ToolCalls: calls, Seq: seq}
	}

	appendMsg(domain.RoleUser, "hello")
	appendMsg(domain.RoleAssistant, "", domain.ToolCall{ID: "call_1", Name: "read_file", Arguments: []byte(`{"path":"a"}`)})
	if _, err := m.AppendMessage(ctx, domain.Message{
		SessionID:  s.ID,
		Role:       domain.RoleTool,
		Content:    `{"ok":true}`,
		ToolCallID: "call_1",
		Name:       "read_file",
	}); err != nil {
		t.Fatalf("AppendMessage tool: %v", err)
	}
	appendMsg(domain.RoleUser, "thanks")

	all, err := m.Messages(ctx, s.ID, 0, 0)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("message count = %d, want 4", len(all))
	}
	for i, msg := range all {
		if msg.Seq != int64(i+1) {
			t.Fatalf("message %d seq = %d", i, msg.Seq)
		}
	}
	if all[1].ToolCalls[0].ID != "call_1" || string(all[1].ToolCalls[0].Arguments) != `{"path":"a"}` {
		t.Fatalf("tool call round trip = %+v", all[1].ToolCalls)
	}

	// Messages after a cursor only returns later rows.
	after, err := m.Messages(ctx, s.ID, 2, 0)
	if err != nil {
		t.Fatalf("Messages after: %v", err)
	}
	if len(after) != 2 || after[0].Seq != 3 {
		t.Fatalf("Messages after = %+v", after)
	}

	ctxMsgs, err := m.Context(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("Context: %v", err)
	}
	if len(ctxMsgs) != 5 || ctxMsgs[0].Role != domain.RoleSystem {
		t.Fatalf("context = %+v", ctxMsgs)
	}
	if ctxMsgs[0].Content != "you are a test" {
		t.Fatalf("system content = %q", ctxMsgs[0].Content)
	}
}

func TestContextRepairsOrphanToolCallInMemory(t *testing.T) {
	ctx := context.Background()
	m, repo, _ := newTestManager(t)
	s := createTestSession(t, m)

	if _, err := m.AppendMessage(ctx, domain.Message{
		SessionID: s.ID,
		Role:      domain.RoleUser,
		Content:   "use a tool",
	}); err != nil {
		t.Fatalf("append user: %v", err)
	}
	if _, err := m.AppendMessage(ctx, domain.Message{
		SessionID: s.ID,
		Role:      domain.RoleAssistant,
		ToolCalls: []domain.ToolCall{{ID: "call_orphan", Name: "read_file", Arguments: []byte(`{}`)}},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	stored, err := repo.Messages(ctx, s.ID, 0, 0)
	if err != nil {
		t.Fatalf("repo.Messages: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored messages = %d, want 2 (Context must not mutate history)", len(stored))
	}

	ctxMsgs, err := m.Context(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("Context: %v", err)
	}
	var tool *domain.Message
	for i := range ctxMsgs {
		if ctxMsgs[i].Role == domain.RoleTool {
			tool = &ctxMsgs[i]
		}
	}
	if tool == nil {
		t.Fatalf("context has no synthetic tool message: %+v", ctxMsgs)
	}
	if tool.ToolCallID != "call_orphan" || tool.Content != `{"error":"result_not_persisted"}` {
		t.Fatalf("synthetic tool = %+v", tool)
	}
}

func TestContextTruncationKeepsToolGroups(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	for i := 0; i < 20; i++ {
		role := domain.RoleUser
		if i%3 == 1 {
			role = domain.RoleAssistant
		}
		if _, err := m.AppendMessage(ctx, domain.Message{
			SessionID: s.ID,
			Role:      role,
			Content:   fmt.Sprintf("message %02d with some payload", i),
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	full, err := m.Context(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("Context full: %v", err)
	}
	small, err := m.Context(ctx, s.ID, 180)
	if err != nil {
		t.Fatalf("Context small: %v", err)
	}
	if len(small) >= len(full) {
		t.Fatalf("truncated context %d not smaller than full %d", len(small), len(full))
	}
	if len(small) == 0 || small[0].Role != domain.RoleSystem {
		t.Fatalf("truncated context must keep system prompt: %+v", small)
	}
	// Never start history with a tool result whose assistant call was trimmed.
	if len(small) > 1 && small[1].Role == domain.RoleTool {
		t.Fatalf("truncated history starts with orphan tool message: %+v", small)
	}
	// The newest message should survive.
	last := full[len(full)-1]
	if small[len(small)-1].Content != last.Content {
		t.Fatalf("newest message dropped: %q", small[len(small)-1].Content)
	}
}

func TestManagerRecoverInterrupted(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s := createTestSession(t, m)

	if _, err := m.EnqueueTurn(ctx, s.ID, "crash me"); err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	claimed, err := m.ClaimNextTurn(ctx, s.ID)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextTurn = %+v, %v", claimed, err)
	}
	if _, err := m.AppendMessage(ctx, domain.Message{
		SessionID: s.ID,
		TurnID:    claimed.ID,
		Role:      domain.RoleAssistant,
		ToolCalls: []domain.ToolCall{{ID: "call_crash", Name: "write_file", Arguments: []byte(`{}`)}},
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	n, err := m.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if n != 1 {
		t.Fatalf("recovered turns = %d, want 1", n)
	}
	cur, _ := m.Get(ctx, s.ID)
	if cur.Status != StatusIdle {
		t.Fatalf("session status = %q, want idle", cur.Status)
	}
	if claimed, err := m.ClaimNextTurn(ctx, s.ID); err != nil || claimed != nil {
		t.Fatalf("claim after recovery = %+v, %v; want nil, nil", claimed, err)
	}

	msgs, err := m.Messages(ctx, s.ID, 0, 0)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	var found bool
	for _, msg := range msgs {
		if msg.Role == domain.RoleTool && msg.ToolCallID == "call_crash" {
			found = true
			if msg.Content != `{"error":"interrupted"}` {
				t.Fatalf("synthetic recovery content = %q", msg.Content)
			}
		}
	}
	if !found {
		t.Fatalf("recovery did not persist synthetic tool result: %+v", msgs)
	}
}

func TestContextWithoutSystemPromptKeepsOrder(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t)
	s, err := m.Create(ctx, CreateOptions{Provider: "openai", Model: "gpt-test", Workspace: "/tmp/ws"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := m.AppendMessage(ctx, domain.Message{
			SessionID: s.ID,
			Role:      domain.RoleUser,
			Content:   fmt.Sprintf("message-%d-%s", i, "xxxxxxxxxxxxxxxxxxxxxxxx"),
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	got, err := m.Context(ctx, s.ID, 120)
	if err != nil {
		t.Fatalf("Context: %v", err)
	}
	if len(got) == 0 || len(got) >= 5 {
		t.Fatalf("context length = %d, want a truncated non-empty window", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Seq >= got[i].Seq {
			t.Fatalf("context not in ascending order: %+v", got)
		}
	}
	if got[len(got)-1].Content != "message-4-xxxxxxxxxxxxxxxxxxxxxxxx" {
		t.Fatalf("newest message missing: %+v", got)
	}
}

func TestRepairToolCallGroupsDropsOrphanResults(t *testing.T) {
	msgs := []domain.Message{
		{ID: "m1", Role: domain.RoleTool, ToolCallID: "missing", Content: "orphan"},
		{ID: "m2", Role: domain.RoleUser, Content: "hi"},
		{ID: "m3", Role: domain.RoleAssistant, ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "read_file"}}},
	}
	got := RepairToolCallGroups(msgs)
	if len(got) != 3 {
		t.Fatalf("repaired length = %d, want 3: %+v", len(got), got)
	}
	if got[0].ID != "m2" {
		t.Fatalf("orphan tool result was not dropped: %+v", got)
	}
	if got[2].Role != domain.RoleTool || got[2].ToolCallID != "call_1" {
		t.Fatalf("missing synthetic result: %+v", got)
	}
}

func TestTruncateGroupKeepsCompleteToolGroup(t *testing.T) {
	g := []domain.Message{
		{ID: "a", Role: domain.RoleAssistant, Content: "calling", ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "read_file", Arguments: []byte(`{"path":"a"}`)}}},
		{ID: "t", Role: domain.RoleTool, Content: `{"ok":true}`, ToolCallID: "call_1", Name: "read_file"},
	}
	if _, ok := truncateGroup(g, 4); ok {
		t.Fatal("truncateGroup should reject a group that does not fit at all")
	}
	out, ok := truncateGroup(g, 400)
	if !ok || len(out) != 2 {
		t.Fatalf("truncateGroup = %+v, %v; want complete 2-message group", out, ok)
	}
	if out[1].ToolCallID != "call_1" {
		t.Fatalf("tool result lost: %+v", out)
	}
}

func TestManagerRecoverInterruptedWithFakeRepository(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	clk := &fakeClock{now: time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)}
	m := NewManager(repo, &seqGenerator{}, clk)

	s, err := m.Create(ctx, CreateOptions{Provider: "openai", Model: "m", Workspace: "/tmp/w"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := m.EnqueueTurn(ctx, s.ID, "hello"); err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	if _, err := m.ClaimNextTurn(ctx, s.ID); err != nil {
		t.Fatalf("ClaimNextTurn: %v", err)
	}
	n, err := m.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	if n != 1 {
		t.Fatalf("recovered = %d, want 1", n)
	}
	cur, err := m.Get(ctx, s.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if cur.Status != StatusIdle {
		t.Fatalf("status = %q, want idle", cur.Status)
	}
}
