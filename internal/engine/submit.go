package engine

import (
	"context"
	"errors"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
)

// SubmitOptions carries optional request metadata.
type SubmitOptions struct {
	IdempotencyKey string
}

// SubmitResult reports the queued turn.
type SubmitResult struct {
	TurnID        string
	Queued        bool
	QueuePosition int
}

// Submit enqueues a user turn and wakes the session worker.
func (e *Engine) Submit(ctx context.Context, sessionID, input string, opts SubmitOptions) (SubmitResult, error) {
	if e.deps.Sessions == nil {
		return SubmitResult{}, errors.New("engine: nil session manager")
	}
	turn, err := e.deps.Sessions.EnqueueTurn(ctx, sessionID, input)
	if err != nil {
		return SubmitResult{}, err
	}
	// Capture the request span before any slower work so the session worker
	// can pick it up as soon as the queued turn is visible.
	e.carryTrace(turn.ID, ctx)
	pos, err := e.deps.Sessions.QueuePosition(ctx, sessionID, turn.ID)
	if err != nil {
		pos = 0
	}
	e.audit(ctx, audit.Event{
		SessionID: sessionID,
		TurnID:    turn.ID,
		Actor:     "engine",
		Action:    "turn.queued",
		Outcome:   "ok",
		Target:    turn.ID,
	})
	// Publish the queued event before waking the dispatcher. The worker emits
	// turn.started(status=running) as soon as it claims the turn; emitting the
	// queued event first keeps the SSE sequence ordered under load.
	e.emit(sessionID, "turn.started", map[string]any{
		"turn_id": turn.ID,
		"status":  "queued",
		"at":      e.now().Format(time.RFC3339Nano),
	})
	e.notify()
	return SubmitResult{TurnID: turn.ID, Queued: true, QueuePosition: pos}, nil
}
