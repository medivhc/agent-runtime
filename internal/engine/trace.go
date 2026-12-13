package engine

import (
	"context"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// carryTrace remembers the submitting request's trace context for a queued
// turn. context.WithoutCancel keeps the span values but detaches the request
// deadline, so a client disconnect does not abort a turn that was accepted.
// When tracing is disabled this is a no-op.
func (e *Engine) carryTrace(turnID string, ctx context.Context) {
	if turnID == "" || ctx == nil || !tracing.Enabled() || tracing.TraceID(ctx) == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	e.traceMu.Lock()
	defer e.traceMu.Unlock()
	if e.traceCtx == nil {
		e.traceCtx = make(map[string]context.Context)
	}
	if len(e.traceCtx) >= maxCarriedTraces {
		for id := range e.traceCtx {
			delete(e.traceCtx, id)
			break
		}
	}
	e.traceCtx[turnID] = ctx
}

// takeTrace returns and forgets the trace context captured for a turn.
func (e *Engine) takeTrace(turnID string) context.Context {
	e.traceMu.Lock()
	defer e.traceMu.Unlock()
	ctx := e.traceCtx[turnID]
	delete(e.traceCtx, turnID)
	return ctx
}
