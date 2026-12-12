package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// failingGenerator forces the ID-generation error path.
type failingGenerator struct{ err error }

func (g failingGenerator) New(string) (string, error) { return "", g.err }

// limitSpyRepo records the limit the manager passes to the repository.
type limitSpyRepo struct {
	*memRepo
	lastLimit int
}

func (r *limitSpyRepo) ListSessions(ctx context.Context, after string, limit int) ([]*Session, error) {
	r.lastLimit = limit
	return r.memRepo.ListSessions(ctx, after, limit)
}

// failingGetRepo injects a repository read failure.
type failingGetRepo struct {
	*memRepo
	err error
}

func (r failingGetRepo) GetSession(context.Context, string) (*Session, error) { return nil, r.err }

func contractManager(t *testing.T) (*Manager, *memRepo, *fakeClock) {
	t.Helper()
	repo := newMemRepo()
	clk := &fakeClock{now: time.Date(2026, 12, 12, 2, 30, 0, 0, time.UTC)}
	return NewManager(repo, &seqGenerator{}, clk), repo, clk
}

func mustCreateContractSession(t *testing.T, m *Manager) *Session {
	t.Helper()
	s, err := m.Create(context.Background(), CreateOptions{
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: "/tmp/contract",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return s
}

// TestContractCreateNilRepository pins the nil-collaborator startup failure.
func TestContractCreateNilRepository(t *testing.T) {
	m := NewManager(nil, &seqGenerator{}, &fakeClock{now: time.Now().UTC()})
	_, err := m.Create(context.Background(), CreateOptions{Provider: "p", Model: "m", Workspace: "w"})
	if err == nil {
		t.Fatal("Create with nil repository must fail")
	}
}

// TestContractCreateIDGeneratorFailure ensures ID failures propagate untouched.
func TestContractCreateIDGeneratorFailure(t *testing.T) {
	boom := errors.New("id source exhausted")
	m := NewManager(newMemRepo(), failingGenerator{err: boom}, &fakeClock{now: time.Now().UTC()})
	_, err := m.Create(context.Background(), CreateOptions{Provider: "p", Model: "m", Workspace: "w"})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the generator error", err)
	}
}

// TestContractCreateValidationTable pins required-field validation.
func TestContractCreateValidationTable(t *testing.T) {
	m, _, _ := contractManager(t)
	cases := []struct {
		name string
		opts CreateOptions
	}{
		{name: "missing provider", opts: CreateOptions{Model: "m", Workspace: "w"}},
		{name: "blank provider", opts: CreateOptions{Provider: "  ", Model: "m", Workspace: "w"}},
		{name: "missing model", opts: CreateOptions{Provider: "p", Workspace: "w"}},
		{name: "missing workspace", opts: CreateOptions{Provider: "p", Model: "m"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.Create(context.Background(), tc.opts); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("Create(%+v) error = %v, want ErrInvalidArgument", tc.opts, err)
			}
		})
	}
}

// TestContractGetValidationAndNotFound pins empty-id and missing-session errors.
func TestContractGetValidationAndNotFound(t *testing.T) {
	m, _, _ := contractManager(t)
	if _, err := m.Get(context.Background(), ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty id error = %v, want ErrInvalidArgument", err)
	}
	if _, err := m.Get(context.Background(), "ses_missing"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing session error = %v, want ErrSessionNotFound", err)
	}
}

// TestContractSetStatusTransitionTable pins the session state machine.
func TestContractSetStatusTransitionTable(t *testing.T) {
	cases := []struct {
		name string
		from Status
		to   Status
		want error
	}{
		{name: "idle to running", from: StatusIdle, to: StatusRunning},
		{name: "idle to idle idempotent", from: StatusIdle, to: StatusIdle},
		{name: "running to paused", from: StatusRunning, to: StatusPaused},
		{name: "paused to completed", from: StatusPaused, to: StatusCompleted},
		{name: "failed to idle", from: StatusFailed, to: StatusIdle},
		{name: "failed to running", from: StatusFailed, to: StatusRunning},
		{name: "failed to completed invalid", from: StatusFailed, to: StatusCompleted, want: ErrInvalidTransition},
		{name: "completed terminal", from: StatusCompleted, to: StatusIdle, want: ErrSessionTerminal},
		{name: "cancelled terminal", from: StatusCancelled, to: StatusRunning, want: ErrSessionTerminal},
		{name: "unknown target", from: StatusIdle, to: Status("bogus"), want: ErrInvalidStatus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, repo, clk := contractManager(t)
			s := mustCreateContractSession(t, m)
			if err := repo.SetSessionStatus(context.Background(), s.ID, tc.from, clk.now); err != nil {
				t.Fatalf("seed status: %v", err)
			}
			err := m.SetStatus(context.Background(), s.ID, tc.to)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("SetStatus(%s -> %s) = %v", tc.from, tc.to, err)
				}
				got, _ := repo.GetSession(context.Background(), s.ID)
				if got.Status != tc.to {
					t.Fatalf("persisted status = %q, want %q", got.Status, tc.to)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("SetStatus(%s -> %s) error = %v, want %v", tc.from, tc.to, err, tc.want)
			}
		})
	}
}

// TestContractSetStatusNotFound pins the repository error passthrough.
func TestContractSetStatusNotFound(t *testing.T) {
	m, _, _ := contractManager(t)
	if err := m.SetStatus(context.Background(), "ses_missing", StatusRunning); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("error = %v, want ErrSessionNotFound", err)
	}
}

// TestContractEnqueueTurnErrors pins empty input and missing session.
func TestContractEnqueueTurnErrors(t *testing.T) {
	m, _, _ := contractManager(t)
	s := mustCreateContractSession(t, m)
	if _, err := m.EnqueueTurn(context.Background(), s.ID, " "); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty input error = %v", err)
	}
	if _, err := m.EnqueueTurn(context.Background(), "ses_missing", "hi"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing session error = %v", err)
	}
}

// TestContractFinishTurnRejectsNonTerminal pins the terminal-only contract.
func TestContractFinishTurnRejectsNonTerminal(t *testing.T) {
	m, _, _ := contractManager(t)
	s := mustCreateContractSession(t, m)
	turn, err := m.EnqueueTurn(context.Background(), s.ID, "hi")
	if err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	for _, st := range []TurnStatus{TurnQueued, TurnRunning, TurnStatus("bogus")} {
		if err := m.FinishTurn(context.Background(), turn.ID, st, domain.FinishStop, "", ""); !errors.Is(err, ErrInvalidTurnStatus) {
			t.Fatalf("FinishTurn(%q) error = %v, want ErrInvalidTurnStatus", st, err)
		}
	}
}

// TestContractAppendMessageValidation pins argument checks and generated fields.
func TestContractAppendMessageValidation(t *testing.T) {
	m, repo, clk := contractManager(t)
	s := mustCreateContractSession(t, m)

	if _, err := m.AppendMessage(context.Background(), domain.Message{Role: domain.RoleUser}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty session error = %v", err)
	}
	if _, err := m.AppendMessage(context.Background(), domain.Message{SessionID: s.ID, Role: domain.Role("bogus")}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("invalid role error = %v", err)
	}

	seq, err := m.AppendMessage(context.Background(), domain.Message{SessionID: s.ID, Role: domain.RoleUser, Content: "hello"})
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if seq != 1 {
		t.Fatalf("seq = %d, want 1", seq)
	}
	msgs, err := repo.Messages(context.Background(), s.ID, 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	if msgs[0].ID == "" {
		t.Fatal("generated message id is empty")
	}
	if !msgs[0].CreatedAt.Equal(clk.now) {
		t.Fatalf("created at = %v, want %v", msgs[0].CreatedAt, clk.now)
	}
}

// TestContractCancelQueuedDefaultReason pins the default cancellation reason.
func TestContractCancelQueuedDefaultReason(t *testing.T) {
	m, repo, _ := contractManager(t)
	s := mustCreateContractSession(t, m)
	turn, err := m.EnqueueTurn(context.Background(), s.ID, "hi")
	if err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	n, err := m.CancelQueued(context.Background(), s.ID, "")
	if err != nil || n != 1 {
		t.Fatalf("CancelQueued = %d, %v", n, err)
	}
	if got := repo.turns[turn.ID].ErrorMsg; got != "cancelled" {
		t.Fatalf("reason = %q, want cancelled", got)
	}
}

// TestContractListClampsLimits pins the default and maximum page sizes.
func TestContractListClampsLimits(t *testing.T) {
	repo := &limitSpyRepo{memRepo: newMemRepo()}
	m := NewManager(repo, &seqGenerator{}, &fakeClock{now: time.Now().UTC()})
	if _, err := m.List(context.Background(), "", 0); err != nil {
		t.Fatalf("List: %v", err)
	}
	if repo.lastLimit != DefaultListLimit {
		t.Fatalf("default limit = %d, want %d", repo.lastLimit, DefaultListLimit)
	}
	if _, err := m.List(context.Background(), "", MaxListLimit+50); err != nil {
		t.Fatalf("List: %v", err)
	}
	if repo.lastLimit != MaxListLimit {
		t.Fatalf("clamped limit = %d, want %d", repo.lastLimit, MaxListLimit)
	}
}

// TestContractContextNotFound pins missing-session behavior for context builds.
func TestContractContextNotFound(t *testing.T) {
	m, _, _ := contractManager(t)
	if _, err := m.Context(context.Background(), "ses_missing", 0); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("context error = %v, want ErrSessionNotFound", err)
	}
}

// TestContractRepositoryErrorsPropagate ensures manager validation does not
// swallow repository failures.
func TestContractRepositoryErrorsPropagate(t *testing.T) {
	boom := errors.New("repository offline")
	repo := &failingGetRepo{memRepo: newMemRepo(), err: boom}
	m := NewManager(repo, &seqGenerator{}, &fakeClock{now: time.Now().UTC()})

	if _, err := m.Get(context.Background(), "ses_x"); !errors.Is(err, boom) {
		t.Fatalf("Get error = %v", err)
	}
	if err := m.SetStatus(context.Background(), "ses_x", StatusRunning); !errors.Is(err, boom) {
		t.Fatalf("SetStatus error = %v", err)
	}
	if _, err := m.EnqueueTurn(context.Background(), "ses_x", "hi"); !errors.Is(err, boom) {
		t.Fatalf("EnqueueTurn error = %v", err)
	}
	if _, err := m.Context(context.Background(), "ses_x", 0); !errors.Is(err, boom) {
		t.Fatalf("Context error = %v", err)
	}
}

// TestContractSyntheticID ensures repaired tool results get deterministic IDs.
func TestContractSyntheticID(t *testing.T) {
	cases := []struct{ message, call, want string }{
		{"msg_1", "call_1", "synth_msg_1_call_1"},
		{"", "call_1", "synth_msg_call_1"},
		{"msg_1", "", "synth_msg_1_call"},
	}
	for _, tc := range cases {
		if got := syntheticMessageID(tc.message, tc.call); got != tc.want {
			t.Fatalf("syntheticMessageID(%q,%q) = %q, want %q", tc.message, tc.call, got, tc.want)
		}
	}
}

// TestContractTurnStatusVocabulary pins the persisted turn status strings.
func TestContractTurnStatusVocabulary(t *testing.T) {
	want := map[TurnStatus]string{
		TurnQueued:      "queued",
		TurnRunning:     "running",
		TurnCompleted:   "completed",
		TurnFailed:      "failed",
		TurnCancelled:   "cancelled",
		TurnInterrupted: "interrupted",
	}
	for st, s := range want {
		if string(st) != s {
			t.Fatalf("turn status %q = %q, want %q", st, string(st), s)
		}
	}
	if terminalTurnStatus(TurnQueued) || terminalTurnStatus(TurnRunning) {
		t.Fatal("queued/running must not be terminal")
	}
	for _, st := range []TurnStatus{TurnCompleted, TurnFailed, TurnCancelled, TurnInterrupted} {
		if !terminalTurnStatus(st) {
			t.Fatalf("%q must be terminal", st)
		}
	}
}

// TestContractEnqueueTurnRejectsTerminalSession pins that no turn can be
// queued once a session reached a terminal status.
func TestContractEnqueueTurnRejectsTerminalSession(t *testing.T) {
	m, repo, clk := contractManager(t)
	s := mustCreateContractSession(t, m)
	for _, status := range []Status{StatusCompleted, StatusCancelled, StatusFailed} {
		if err := repo.SetSessionStatus(context.Background(), s.ID, status, clk.now); err != nil {
			t.Fatalf("seed status %s: %v", status, err)
		}
		if _, err := m.EnqueueTurn(context.Background(), s.ID, "hi"); !errors.Is(err, ErrSessionTerminal) {
			t.Fatalf("EnqueueTurn(%s) error = %v, want ErrSessionTerminal", status, err)
		}
	}
}

// TestContractRecoverInterruptedReport pins the startup recovery contract:
// a running turn becomes interrupted, its session returns to idle, and a
// second pass is a no-op (recovery is safe to retry after a timeout/crash).
func TestContractRecoverInterruptedReport(t *testing.T) {
	m, repo, _ := contractManager(t)
	ctx := context.Background()
	s := mustCreateContractSession(t, m)
	turn, err := m.EnqueueTurn(ctx, s.ID, "work")
	if err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	if claimed, err := m.ClaimNextTurn(ctx, s.ID); err != nil || claimed == nil {
		t.Fatalf("ClaimNextTurn = %+v, %v", claimed, err)
	}

	report, err := m.RecoverInterruptedReport(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedReport: %v", err)
	}
	if report.Interrupted != 1 {
		t.Fatalf("interrupted count = %d, want 1", report.Interrupted)
	}
	if got := repo.turns[turn.ID]; got.Status != TurnInterrupted || got.ErrorCode != "interrupted" {
		t.Fatalf("recovered turn = %+v, want interrupted", got)
	}
	if got, err := m.Get(ctx, s.ID); err != nil || got.Status != StatusIdle {
		t.Fatalf("recovered session = %+v, %v, want idle", got, err)
	}

	second, err := m.RecoverInterruptedReport(ctx)
	if err != nil {
		t.Fatalf("second RecoverInterruptedReport: %v", err)
	}
	if second.Interrupted != 0 {
		t.Fatalf("second recovery interrupted %d turns, want 0", second.Interrupted)
	}
}
