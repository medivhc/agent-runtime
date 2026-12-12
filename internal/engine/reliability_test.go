package engine_test

// Reliability regressions added in P6: recovery idempotency, resuming on a
// recovered session, and backpressure across many sessions. The crash and
// concurrency machines here are deterministic: no sleeps are used to decide
// pass/fail, only to bound waiting.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/session"
)

func TestRecoveryIsIdempotent(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()

	sess := env.createSession(t)
	turn, err := env.sessions.EnqueueTurn(ctx, sess.ID, "write a note")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := env.sessions.ClaimNextTurn(ctx, sess.ID); err != nil {
		t.Fatalf("claim: %v", err)
	}
	call := domain.ToolCall{
		ID:        "call_idempotent",
		Name:      "write_file",
		Arguments: json.RawMessage(`{"path":"note.txt","content":"x"}`),
	}
	if _, err := env.sessions.AppendMessage(ctx, domain.Message{
		SessionID: sess.ID,
		TurnID:    turn.ID,
		Role:      domain.RoleAssistant,
		Content:   "partial",
		ToolCalls: []domain.ToolCall{call},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	first, err := env.sessions.RecoverInterruptedReport(ctx)
	if err != nil {
		t.Fatalf("first recovery: %v", err)
	}
	if len(first.InterruptedTurns) != 1 || first.InterruptedTurns[0].TurnID != turn.ID {
		t.Fatalf("first recovery interrupted = %+v, want turn %s", first.InterruptedTurns, turn.ID)
	}
	if first.RepairedToolCalls != 1 {
		t.Fatalf("first recovery repaired tools = %d, want 1", first.RepairedToolCalls)
	}

	second, err := env.sessions.RecoverInterruptedReport(ctx)
	if err != nil {
		t.Fatalf("second recovery: %v", err)
	}
	if len(second.InterruptedTurns) != 0 {
		t.Fatalf("second recovery interrupted %d turns, want 0: %+v", len(second.InterruptedTurns), second.InterruptedTurns)
	}
	if second.RepairedToolCalls != 0 {
		t.Fatalf("second recovery repaired %d tools, want 0", second.RepairedToolCalls)
	}

	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	synthetic := 0
	for _, msg := range msgs {
		if msg.Role == domain.RoleTool && msg.ToolCallID == call.ID {
			synthetic++
			if msg.Content != `{"error":"interrupted"}` {
				t.Fatalf("synthetic tool content = %q", msg.Content)
			}
		}
	}
	if synthetic != 1 {
		t.Fatalf("synthetic tool results = %d, want exactly 1: %+v", synthetic, msgs)
	}
}

func TestRecoveredSessionAcceptsNewTurn(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()

	sess := env.createSession(t)
	crashed, err := env.sessions.EnqueueTurn(ctx, sess.ID, "original request")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := env.sessions.ClaimNextTurn(ctx, sess.ID); err != nil {
		t.Fatalf("claim: %v", err)
	}
	call := domain.ToolCall{
		ID:        "call_resume",
		Name:      "write_file",
		Arguments: json.RawMessage(`{"path":"note.txt","content":"x"}`),
	}
	if _, err := env.sessions.AppendMessage(ctx, domain.Message{
		SessionID: sess.ID,
		TurnID:    crashed.ID,
		Role:      domain.RoleAssistant,
		Content:   "partial before crash",
		ToolCalls: []domain.ToolCall{call},
	}); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	prov := &staticProvider{content: "continued after recovery"}
	eng := env.newEngine(t, prov, engine.Config{MaxConcurrentSessions: 2})
	env.start(t, eng)

	waitForTurn(t, env.sessions, sess.ID, crashed.ID, "interrupted")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")
	env.waitGlobalAuditAction(t, "session.recover")

	res, err := eng.Submit(ctx, sess.ID, "continue from here", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit after recovery: %v", err)
	}
	waitForTurn(t, env.sessions, sess.ID, res.TurnID, "completed")
	waitForSessionStatus(t, env.sessions, sess.ID, "idle")

	if got := prov.count(); got != 1 {
		t.Fatalf("provider calls = %d, want 1 (interrupted turn must not replay)", got)
	}
	msgs, err := env.sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	wantRoles := []domain.Role{
		domain.RoleUser, domain.RoleAssistant, domain.RoleTool,
		domain.RoleUser, domain.RoleAssistant,
	}
	if len(msgs) != len(wantRoles) {
		t.Fatalf("messages = %d, want %d: %+v", len(msgs), len(wantRoles), msgs)
	}
	for i, want := range wantRoles {
		if msgs[i].Role != want {
			t.Fatalf("messages[%d].role = %q, want %q: %+v", i, msgs[i].Role, want, msgs)
		}
	}
	if msgs[0].Content != "original request" {
		t.Fatalf("original user message = %q", msgs[0].Content)
	}
	if msgs[1].Content != "partial before crash" {
		t.Fatalf("partial assistant message = %q", msgs[1].Content)
	}
	if msgs[2].Content != `{"error":"interrupted"}` {
		t.Fatalf("synthetic tool message = %q", msgs[2].Content)
	}
	if msgs[3].Content != "continue from here" {
		t.Fatalf("new user message = %q", msgs[3].Content)
	}
	if msgs[4].Content != "continued after recovery" {
		t.Fatalf("final assistant message = %q", msgs[4].Content)
	}
	if msgs[4].TurnID != res.TurnID {
		t.Fatalf("final assistant turn = %q, want %q", msgs[4].TurnID, res.TurnID)
	}
}

func (e *engineTestEnv) createSessionForClient(t *testing.T, clientID string) *session.Session {
	t.Helper()
	s, err := e.sessions.Create(context.Background(), session.CreateOptions{
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: e.dir,
		ClientID:  clientID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return s
}

func TestPerClientConcurrencyQuota(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()

	type work struct{ sessionID, turnID string }
	var turns []work
	// Two sessions for client a and one for client b.
	for _, client := range []string{"a", "a", "b"} {
		sess := env.createSessionForClient(t, client)
		turn, err := env.sessions.EnqueueTurn(ctx, sess.ID, "work")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		turns = append(turns, work{sessionID: sess.ID, turnID: turn.ID})
	}

	prov := newGateProvider()
	eng := env.newEngine(t, prov, engine.Config{
		MaxConcurrentSessions:          4,
		MaxConcurrentSessionsPerClient: 1,
	})
	env.start(t, eng)

	// One worker per client may start; the second session for client a must
	// stay queued even though the global cap has free slots.
	waitStarted(t, prov.started, 2)
	expectNoStart(t, prov.started, 300*time.Millisecond)
	if _, max := prov.stats(); max != 2 {
		t.Fatalf("max concurrent model calls = %d, want 2 (one per client)", max)
	}

	close(prov.release)
	for _, w := range turns {
		waitForTurn(t, env.sessions, w.sessionID, w.turnID, "completed")
	}
	if calls, max := prov.stats(); calls != 3 || max != 2 {
		t.Fatalf("provider calls/max = %d/%d, want 3/2", calls, max)
	}
}

func TestConcurrencyCapHoldsAcrossManySessions(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()

	const (
		sessions = 6
		limit    = 2
	)
	type pair struct{ sessionID, turnID string }
	turns := make([]pair, 0, sessions)
	for i := 0; i < sessions; i++ {
		sess := env.createSession(t)
		turn, err := env.sessions.EnqueueTurn(ctx, sess.ID, "work")
		if err != nil {
			t.Fatalf("enqueue session %d: %v", i, err)
		}
		turns = append(turns, pair{sessionID: sess.ID, turnID: turn.ID})
	}

	prov := newGateProvider()
	eng := env.newEngine(t, prov, engine.Config{MaxConcurrentSessions: limit})
	env.start(t, eng)

	waitStarted(t, prov.started, limit)
	expectNoStart(t, prov.started, 250*time.Millisecond)
	if _, max := prov.stats(); max != limit {
		t.Fatalf("max concurrent model calls = %d, want %d", max, limit)
	}

	close(prov.release)
	for _, pair := range turns {
		waitForTurn(t, env.sessions, pair.sessionID, pair.turnID, "completed")
	}
	if calls, max := prov.stats(); calls != sessions || max != limit {
		t.Fatalf("provider calls/max = %d/%d, want %d/%d", calls, max, sessions, limit)
	}
}
