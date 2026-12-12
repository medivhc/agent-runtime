package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/store"
)

// SQLRepository adapts the SQLite store to the session Repository interface.
// It lives in the session package so the dependency direction stays
// session -> store (DESIGN §2.3).
type SQLRepository struct {
	st  *store.Store
	ids id.Generator
	clk clock.Clock
}

// NewSQLRepository builds the SQLite-backed repository. The store must already
// be migrated.
func NewSQLRepository(st *store.Store, ids id.Generator, clk clock.Clock) *SQLRepository {
	if ids == nil {
		ids = id.New()
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &SQLRepository{st: st, ids: ids, clk: clk}
}

var _ Repository = (*SQLRepository)(nil)

// CreateSession persists a new session.
func (r *SQLRepository) CreateSession(ctx context.Context, s *Session) error {
	if s == nil {
		return fmt.Errorf("%w: nil session", ErrInvalidArgument)
	}
	meta, err := marshalMetadata(s.Metadata)
	if err != nil {
		return err
	}
	return r.st.InsertSession(ctx, store.SessionRow{
		ID:              s.ID,
		Title:           s.Title,
		Status:          string(s.Status),
		Provider:        s.Provider,
		Model:           s.Model,
		SystemPrompt:    s.SystemPrompt,
		Workspace:       s.Workspace,
		ClientID:        s.ClientID,
		ParentSessionID: s.ParentSession,
		MetadataJSON:    meta,
		CreatedAt:       store.FormatTime(s.CreatedAt),
		UpdatedAt:       store.FormatTime(s.UpdatedAt),
		CompletedAt:     formatTimePtr(s.CompletedAt),
	})
}

// GetSession loads one session.
func (r *SQLRepository) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	row, err := r.st.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return sessionFromRow(row)
}

// ListSessions lists sessions after an optional cursor.
func (r *SQLRepository) ListSessions(ctx context.Context, after string, limit int) ([]*Session, error) {
	rows, err := r.st.ListSessions(ctx, after, limit)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	out := make([]*Session, 0, len(rows))
	for _, row := range rows {
		s, err := sessionFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// SetSessionStatus changes a session status.
func (r *SQLRepository) SetSessionStatus(ctx context.Context, sessionID string, st Status, updatedAt time.Time) error {
	err := r.st.SetSessionStatus(ctx, sessionID, string(st), store.FormatTime(updatedAt))
	if errors.Is(err, store.ErrNotFound) {
		return ErrSessionNotFound
	}
	return err
}

// EnqueueTurn persists a queued turn and assigns its seq.
func (r *SQLRepository) EnqueueTurn(ctx context.Context, t *Turn) error {
	if t == nil {
		return fmt.Errorf("%w: nil turn", ErrInvalidArgument)
	}
	row := store.TurnRow{
		ID:        t.ID,
		SessionID: t.SessionID,
		Status:    string(t.Status),
		Input:     t.Input,
		QueuedAt:  store.FormatTime(t.QueuedAt),
	}
	err := r.st.InsertTurn(ctx, &row)
	switch {
	case errors.Is(err, store.ErrQueueFull):
		return ErrQueueFull
	case errors.Is(err, store.ErrSessionTerminal):
		return ErrSessionTerminal
	case errors.Is(err, store.ErrNotFound):
		return ErrSessionNotFound
	case err != nil:
		return err
	}
	t.Seq = row.Seq
	return nil
}

// ClaimNextTurn atomically claims the next queued turn and appends its user
// message in the same transaction.
func (r *SQLRepository) ClaimNextTurn(ctx context.Context, sessionID string, now time.Time) (*Turn, error) {
	row, err := r.st.ClaimTurnAndAppendInput(ctx, sessionID, store.FormatTime(now), func() (string, error) {
		return r.ids.New("msg_")
	})
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	return turnFromRow(*row)
}

// ListQueuedSessions returns sessions that still have queued turns.
func (r *SQLRepository) ListQueuedSessions(ctx context.Context) ([]string, error) {
	return r.st.ListQueuedSessionIDs(ctx)
}

// FinishTurn records a terminal turn state.
func (r *SQLRepository) FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string, at time.Time) error {
	err := r.st.FinishTurn(ctx, turnID, string(st), string(fr), code, msg, store.FormatTime(at))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrTurnNotFound
	case errors.Is(err, store.ErrTurnNotRunning):
		return ErrTurnNotRunning
	case err != nil:
		return err
	default:
		return nil
	}
}

// CancelQueued cancels queued turns for a session.
func (r *SQLRepository) CancelQueued(ctx context.Context, sessionID, reason string, at time.Time) (int, error) {
	return r.st.CancelQueued(ctx, sessionID, reason, store.FormatTime(at))
}

// AppendMessage appends one message and returns its seq.
func (r *SQLRepository) AppendMessage(ctx context.Context, msg *domain.Message) (int64, error) {
	if msg == nil {
		return 0, fmt.Errorf("%w: nil message", ErrInvalidArgument)
	}
	callsJSON, err := marshalToolCalls(msg.ToolCalls)
	if err != nil {
		return 0, err
	}
	row := store.MessageRow{
		ID:            msg.ID,
		SessionID:     msg.SessionID,
		TurnID:        msg.TurnID,
		Role:          string(msg.Role),
		Content:       msg.Content,
		ToolCallsJSON: callsJSON,
		ToolCallID:    msg.ToolCallID,
		Name:          msg.Name,
		CreatedAt:     store.FormatTime(msg.CreatedAt),
	}
	seq, err := r.st.AppendMessage(ctx, &row)
	if err != nil {
		return 0, err
	}
	msg.Seq = seq
	return seq, nil
}

// Messages returns messages after afterSeq. A non-positive limit means all.
func (r *SQLRepository) Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error) {
	rows, err := r.st.ListMessages(ctx, sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Message, 0, len(rows))
	for _, row := range rows {
		msg, err := messageFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// RecoverInterrupted performs startup recovery and synthetic tool-result repair.
func (r *SQLRepository) RecoverInterrupted(ctx context.Context, at time.Time) (int, error) {
	return r.st.RecoverInterruptedRepair(ctx, store.FormatTime(at), func() (string, error) {
		return r.ids.New("msg_")
	})
}

// RecoverInterruptedReport is RecoverInterrupted plus per-turn details for
// audit and trace events.
func (r *SQLRepository) RecoverInterruptedReport(ctx context.Context, at time.Time) (RecoveryReport, error) {
	stored, err := r.st.RecoverInterruptedReport(ctx, store.FormatTime(at), func() (string, error) {
		return r.ids.New("msg_")
	})
	if err != nil {
		return RecoveryReport{}, err
	}
	report := RecoveryReport{
		Interrupted:       len(stored.InterruptedTurns),
		RepairedToolCalls: stored.RepairedToolCalls,
		QueuedSessions:    stored.QueuedSessions,
	}
	for _, turn := range stored.InterruptedTurns {
		report.InterruptedTurns = append(report.InterruptedTurns, RecoveredTurn{
			SessionID: turn.SessionID,
			TurnID:    turn.TurnID,
		})
	}
	for _, call := range stored.RepairedCalls {
		report.RepairedCalls = append(report.RepairedCalls, RecoveredToolCall{
			SessionID:  call.SessionID,
			TurnID:     call.TurnID,
			ToolCallID: call.ToolCallID,
			Name:       call.Name,
		})
	}
	return report, nil
}

func marshalMetadata(m map[string]any) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("session: marshal metadata: %w", err)
	}
	return string(b), nil
}

func marshalToolCalls(calls []domain.ToolCall) (string, error) {
	if len(calls) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(calls)
	if err != nil {
		return "", fmt.Errorf("session: marshal tool calls: %w", err)
	}
	return string(b), nil
}

func sessionFromRow(row store.SessionRow) (*Session, error) {
	createdAt, err := store.ParseTime(row.CreatedAt)
	if err != nil {
		return nil, err
	}
	updatedAt, err := store.ParseTime(row.UpdatedAt)
	if err != nil {
		return nil, err
	}
	var completedAt *time.Time
	if row.CompletedAt != nil {
		t, err := store.ParseTime(*row.CompletedAt)
		if err != nil {
			return nil, err
		}
		completedAt = &t
	}
	metadata := map[string]any{}
	if row.MetadataJSON != "" {
		if err := json.Unmarshal([]byte(row.MetadataJSON), &metadata); err != nil {
			return nil, fmt.Errorf("session: unmarshal metadata for %q: %w", row.ID, err)
		}
	}
	return &Session{
		ID:            row.ID,
		Title:         row.Title,
		Status:        Status(row.Status),
		Provider:      row.Provider,
		Model:         row.Model,
		SystemPrompt:  row.SystemPrompt,
		Workspace:     row.Workspace,
		ClientID:      row.ClientID,
		ParentSession: row.ParentSessionID,
		Metadata:      metadata,
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
		CompletedAt:   completedAt,
	}, nil
}

func turnFromRow(row store.TurnRow) (*Turn, error) {
	queuedAt, err := store.ParseTime(row.QueuedAt)
	if err != nil {
		return nil, err
	}
	t := &Turn{
		ID:        row.ID,
		SessionID: row.SessionID,
		Seq:       row.Seq,
		Status:    TurnStatus(row.Status),
		Input:     row.Input,
		QueuedAt:  queuedAt,
	}
	if row.FinishReason != nil {
		t.Finish = domain.FinishReason(*row.FinishReason)
	}
	if row.ErrorCode != nil {
		t.ErrorCode = *row.ErrorCode
	}
	if row.ErrorMessage != nil {
		t.ErrorMsg = *row.ErrorMessage
	}
	if row.StartedAt != nil {
		v, err := store.ParseTime(*row.StartedAt)
		if err != nil {
			return nil, err
		}
		t.StartedAt = &v
	}
	if row.FinishedAt != nil {
		v, err := store.ParseTime(*row.FinishedAt)
		if err != nil {
			return nil, err
		}
		t.FinishedAt = &v
	}
	return t, nil
}

func messageFromRow(row store.MessageRow) (domain.Message, error) {
	createdAt, err := store.ParseTime(row.CreatedAt)
	if err != nil {
		return domain.Message{}, err
	}
	var calls []domain.ToolCall
	if row.ToolCallsJSON != "" && row.ToolCallsJSON != "[]" {
		if err := json.Unmarshal([]byte(row.ToolCallsJSON), &calls); err != nil {
			return domain.Message{}, fmt.Errorf("session: unmarshal tool calls for message %q: %w", row.ID, err)
		}
	}
	return domain.Message{
		ID:         row.ID,
		SessionID:  row.SessionID,
		TurnID:     row.TurnID,
		Seq:        row.Seq,
		Role:       domain.Role(row.Role),
		Content:    row.Content,
		Name:       row.Name,
		ToolCallID: row.ToolCallID,
		ToolCalls:  calls,
		CreatedAt:  createdAt,
	}, nil
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := store.FormatTime(*t)
	return &v
}
