package engine

import (
	"context"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

func (e *Engine) dispatch(ctx context.Context) {
	ticker := time.NewTicker(defaultDispatchInterval)
	defer ticker.Stop()
	for {
		e.scan(ctx)
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
		}
	}
}

func (e *Engine) scan(ctx context.Context) {
	ids, err := e.deps.Sessions.QueuedSessions(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		e.startWorker(ctx, id)
	}
}

func (e *Engine) startWorker(ctx context.Context, sessionID string) {
	sess, err := e.deps.Sessions.Get(ctx, sessionID)
	if err != nil {
		return
	}
	clientID := sess.ClientID
	if clientID == "" {
		clientID = session.DefaultClientID
	}

	e.mu.Lock()
	if e.cancelling[sessionID] > 0 {
		e.mu.Unlock()
		return
	}
	if _, busy := e.workers[sessionID]; busy {
		e.mu.Unlock()
		return
	}
	if e.perClient > 0 && e.activeByClient[clientID] >= e.perClient {
		active := e.activeByClient[clientID]
		e.mu.Unlock()
		tracing.Event(ctx, tracing.LevelDebug, "engine.client_backpressure",
			tracing.Str("session", sessionID),
			tracing.Str("client", clientID),
			tracing.Int("active", int64(active)),
			tracing.Int("max", int64(e.perClient)),
		)
		return
	}
	select {
	case e.slots <- struct{}{}:
	default:
		e.mu.Unlock()
		tracing.Event(ctx, tracing.LevelDebug, "engine.backpressure",
			tracing.Str("session", sessionID),
			tracing.Int("active", int64(len(e.slots))),
			tracing.Int("max", int64(cap(e.slots))),
		)
		return
	}
	e.workers[sessionID] = struct{}{}
	e.activeByClient[clientID]++
	gen := e.generations[sessionID]
	e.mu.Unlock()

	tracing.Event(ctx, tracing.LevelInfo, "engine.worker.start",
		tracing.Str("session", sessionID),
		tracing.Str("client", clientID),
		tracing.Int("active", int64(len(e.slots))),
	)
	go func() {
		turns := e.runSession(ctx, sessionID, gen)
		<-e.slots
		e.mu.Lock()
		delete(e.workers, sessionID)
		if e.activeByClient[clientID] <= 1 {
			delete(e.activeByClient, clientID)
		} else {
			e.activeByClient[clientID]--
		}
		e.mu.Unlock()
		tracing.Event(ctx, tracing.LevelInfo, "engine.worker.stop",
			tracing.Str("session", sessionID),
			tracing.Str("client", clientID),
			tracing.Int("turns", int64(turns)),
		)
		// A slot just opened up: let the dispatcher pick the next session
		// without waiting for the ticker.
		e.notify()
	}()
}

func (e *Engine) runSession(ctx context.Context, sessionID string, gen uint64) (turns int) {
	for ctx.Err() == nil {
		if e.stale(sessionID, gen) {
			return turns
		}
		turn, err := e.deps.Sessions.ClaimNextTurn(ctx, sessionID)
		if err != nil || turn == nil {
			return turns
		}
		// The turn may have been submitted by an HTTP request that has already
		// returned. Reuse its span so engine/tool/provider events join the
		// submitting request instead of starting a detached engine trace.
		turnCtx := ctx
		if carried := e.takeTrace(turn.ID); carried != nil {
			turnCtx = carried
		}
		if e.stale(sessionID, gen) {
			// Cancel raced with ClaimNextTurn: the turn is running but was
			// not in the cancel snapshot. Persist it as cancelled before the
			// old worker exits, and account for it in Cancel's result.
			e.noteStaleCancel(sessionID)
			e.finish(ctx, turn, session.TurnCancelled, domain.FinishError, "cancelled", "cancelled")
			return turns + 1
		}
		e.runTurn(turnCtx, turn)
		turns++
	}
	return turns
}

func (e *Engine) register(sessionID, turnID string, rt *runningTurn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.active[sessionID]
	if m == nil {
		m = make(map[string]*runningTurn)
		e.active[sessionID] = m
	}
	m[turnID] = rt
}

func (e *Engine) unregister(sessionID, turnID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if m := e.active[sessionID]; m != nil {
		delete(m, turnID)
		if len(m) == 0 {
			delete(e.active, sessionID)
		}
	}
}

func (e *Engine) notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}
