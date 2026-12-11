package session

import (
	"context"
	"time"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/errs"
	"github.com/medivhc/agent-runtime/internal/id"
)

// Repository is the narrow persistence interface implemented by internal/store.
// Tests may use an in-memory implementation.
type Repository interface {
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, id string) (*Session, error)
	ListSessions(ctx context.Context, after string, limit int) ([]*Session, error)
	SetSessionStatus(ctx context.Context, id string, st Status, updatedAt time.Time) error

	EnqueueTurn(ctx context.Context, t *Turn) error
	ClaimNextTurn(ctx context.Context, sessionID string, now time.Time) (*Turn, error)
	FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string, at time.Time) error
	CancelQueued(ctx context.Context, sessionID, reason string, at time.Time) (int, error)

	AppendMessage(ctx context.Context, msg *domain.Message) (int64, error)
	Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error)
	RecoverInterrupted(ctx context.Context, at time.Time) (int, error)
}

// Manager implements the session/turn state machine over a Repository.
type Manager struct {
	repo Repository
	ids  id.Generator
	clk  clock.Clock
}

// NewManager builds a session manager.
func NewManager(repo Repository, ids id.Generator, clk clock.Clock) *Manager {
	return &Manager{repo: repo, ids: ids, clk: clk}
}

// Create creates a new session.
func (m *Manager) Create(ctx context.Context, opts CreateOptions) (*Session, error) {
	return nil, errs.ErrNotImplemented
}

// Get loads one session.
func (m *Manager) Get(ctx context.Context, sessionID string) (*Session, error) {
	return nil, errs.ErrNotImplemented
}

// List lists sessions after an optional cursor.
func (m *Manager) List(ctx context.Context, after string, limit int) ([]*Session, error) {
	return nil, errs.ErrNotImplemented
}

// SetStatus changes a session status.
func (m *Manager) SetStatus(ctx context.Context, sessionID string, st Status) error {
	return errs.ErrNotImplemented
}

// EnqueueTurn persists a queued user turn.
func (m *Manager) EnqueueTurn(ctx context.Context, sessionID, input string) (*Turn, error) {
	return nil, errs.ErrNotImplemented
}

// ClaimNextTurn atomically claims the next queued turn for a session.
func (m *Manager) ClaimNextTurn(ctx context.Context, sessionID string) (*Turn, error) {
	return nil, errs.ErrNotImplemented
}

// FinishTurn records the terminal state of a turn.
func (m *Manager) FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string) error {
	return errs.ErrNotImplemented
}

// CancelQueued cancels all queued turns for a session and returns the count.
func (m *Manager) CancelQueued(ctx context.Context, sessionID, reason string) (int, error) {
	return 0, errs.ErrNotImplemented
}

// AppendMessage appends one message and returns its session-local sequence.
func (m *Manager) AppendMessage(ctx context.Context, msg domain.Message) (int64, error) {
	return 0, errs.ErrNotImplemented
}

// Messages returns messages after a sequence number.
func (m *Manager) Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error) {
	return nil, errs.ErrNotImplemented
}

// Context builds the model context within maxBytes.
func (m *Manager) Context(ctx context.Context, sessionID string, maxBytes int) ([]domain.Message, error) {
	return nil, errs.ErrNotImplemented
}

// RecoverInterrupted marks turns left running by a previous process as
// interrupted. It never replays tool calls.
func (m *Manager) RecoverInterrupted(ctx context.Context) (int, error) {
	return 0, errs.ErrNotImplemented
}
