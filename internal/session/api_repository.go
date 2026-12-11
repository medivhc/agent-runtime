package session

import (
	"context"

	"github.com/medivhc/agent-runtime/internal/store"
)

// ListTurns implements TurnReader.
func (r *SQLRepository) ListTurns(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]*Turn, error) {
	rows, err := r.st.ListTurns(ctx, sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*Turn, 0, len(rows))
	for _, row := range rows {
		t, err := turnFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// QueuePosition implements TurnReader.
func (r *SQLRepository) QueuePosition(ctx context.Context, sessionID, turnID string) (int, error) {
	return r.st.QueuePosition(ctx, sessionID, turnID)
}

// SessionUsage implements UsageReader.
func (r *SQLRepository) SessionUsage(ctx context.Context, sessionID string) (store.UsageRow, error) {
	return r.st.SessionUsage(ctx, sessionID)
}

var (
	_ TurnReader  = (*SQLRepository)(nil)
	_ UsageReader = (*SQLRepository)(nil)
)
