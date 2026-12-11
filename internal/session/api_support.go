package session

import (
	"context"
	"errors"

	"github.com/medivhc/agent-runtime/internal/store"
)

// TurnReader is the optional repository capability used by the HTTP API for
// turn listing and queue position. SQLRepository implements it; lightweight
// test repositories may omit it.
type TurnReader interface {
	ListTurns(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]*Turn, error)
	QueuePosition(ctx context.Context, sessionID, turnID string) (int, error)
}

// UsageReader is the optional repository capability for session usage totals.
type UsageReader interface {
	SessionUsage(ctx context.Context, sessionID string) (store.UsageRow, error)
}

// Usage is the API-facing aggregate for one session.
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	ReasoningTokens  int64
	TotalTokens      int64
	CostUSD          float64
}

// ListTurns returns turns after afterSeq, ordered by seq.
func (m *Manager) ListTurns(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]*Turn, error) {
	if m.repo == nil {
		return nil, errors.New("session: nil repository")
	}
	if _, err := m.repo.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	reader, ok := m.repo.(TurnReader)
	if !ok {
		return nil, errors.New("session: repository does not support turn listing")
	}
	return reader.ListTurns(ctx, sessionID, afterSeq, limit)
}

// QueuePosition returns the zero-based queue position of a turn.
func (m *Manager) QueuePosition(ctx context.Context, sessionID, turnID string) (int, error) {
	reader, ok := m.repo.(TurnReader)
	if !ok {
		return 0, errors.New("session: repository does not support queue position")
	}
	return reader.QueuePosition(ctx, sessionID, turnID)
}

// Usage aggregates provider usage for a session.
func (m *Manager) Usage(ctx context.Context, sessionID string) (Usage, error) {
	reader, ok := m.repo.(UsageReader)
	if !ok {
		return Usage{}, nil
	}
	row, err := reader.SessionUsage(ctx, sessionID)
	if err != nil {
		return Usage{}, err
	}
	return Usage{
		PromptTokens:     row.PromptTokens,
		CompletionTokens: row.CompletionTokens,
		CachedTokens:     row.CachedTokens,
		ReasoningTokens:  row.ReasoningTokens,
		TotalTokens:      row.PromptTokens + row.CompletionTokens,
		CostUSD:          row.CostUSD,
	}, nil
}
