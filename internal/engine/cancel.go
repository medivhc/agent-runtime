package engine

import (
	"context"
	"errors"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

// Cancel cancels the running turn (if any) and all queued turns of a session.
// It waits briefly for the running worker to persist its terminal state, then
// returns the number of turns that were cancelled.
func (e *Engine) Cancel(ctx context.Context, sessionID, reason string) (total int, err error) {
	if e.deps.Sessions == nil {
		return 0, errors.New("engine: nil session manager")
	}
	ctx, span := tracing.Start(ctx, "engine.cancel")
	start := time.Now()
	// Invalidate the currently running worker *and* block the dispatcher
	// from starting a new one for this session. Together these close the
	// race where a queued turn is claimed just as Cancel snapshots state:
	// either the old worker sees the bumped generation after claiming, or
	// no new worker is allowed to start at all until cancellation ends.
	deadline := time.Now().Add(finishTimeout)
	e.beginCancel(sessionID)
	defer e.endCancel(sessionID)

	seenRunning := make(map[string]struct{})
	queued := 0
	var firstErr error
	defer func() {
		level := tracing.LevelInfo
		fields := []tracing.Field{
			tracing.Str("session", sessionID),
			tracing.Str("reason", reason),
			tracing.Int("turns", int64(total)),
			tracing.Int("running", int64(len(seenRunning))),
			tracing.Int("queued", int64(queued)),
			tracing.Dur("dur", time.Since(start)),
		}
		if firstErr != nil {
			level = tracing.LevelError
			fields = append(fields, tracing.Err(firstErr))
		}
		tracing.Event(ctx, level, "engine.cancel", fields...)
		tracing.End(ctx, span)
	}()
	for {
		running := e.cancelRunning(sessionID)
		for _, rt := range running {
			seenRunning[rt.id] = struct{}{}
		}
		n, err := e.deps.Sessions.CancelQueued(ctx, sessionID, reason)
		queued += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
		// Keep looping while a worker still exists for this session. A worker
		// can be between ClaimNextTurn and register (its runningTurn is not
		// visible yet); treating "no running and no queued" as done would let
		// that turn escape cancellation and block the worker. beginCancel
		// prevents new workers, so the loop terminates once the old one exits.
		busy := e.workerBusy(sessionID)
		if len(running) == 0 && n == 0 && !busy {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if len(running) > 0 {
			waitTimeout(ctx, running, time.Until(deadline))
		} else {
			// Give a worker that just claimed a turn a chance to register it.
			timer := time.NewTimer(2 * time.Millisecond)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
	}

	// Wait for the old worker to exit. It is guaranteed not to claim more
	// turns (generation is stale, and new workers are blocked), so once it
	// is gone every claimed turn has either finished or been recorded as a
	// stale cancel.
	e.waitWorkerGone(ctx, sessionID, deadline)

	total = queued + len(seenRunning) + e.takeStaleCancels(sessionID)
	e.audit(ctx, audit.Event{
		SessionID: sessionID,
		Actor:     "engine",
		Action:    "session.cancel",
		Outcome:   "cancelled",
		Target:    sessionID,
		Detail: mustDetail(map[string]any{
			"cancelled_turns": total,
			"running":         len(seenRunning),
			"queued":          queued,
		}),
	})
	if firstErr != nil {
		return total, firstErr
	}
	return total, nil
}

func (e *Engine) cancelRunning(sessionID string) []*runningTurn {
	e.mu.Lock()
	m := e.active[sessionID]
	list := make([]*runningTurn, 0, len(m))
	for _, rt := range m {
		list = append(list, rt)
	}
	e.mu.Unlock()
	for _, rt := range list {
		rt.cancel()
	}
	return list
}

func (e *Engine) stopAll() {
	e.mu.Lock()
	var list []*runningTurn
	for _, m := range e.active {
		for _, rt := range m {
			list = append(list, rt)
		}
	}
	e.mu.Unlock()
	for _, rt := range list {
		rt.cancel()
	}
	waitTimeout(context.Background(), list, finishTimeout)
}

func waitTimeout(ctx context.Context, turns []*runningTurn, limit time.Duration) {
	if len(turns) == 0 {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for _, rt := range turns {
		select {
		case <-rt.done:
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		}
	}
}

// beginCancel invalidates the current worker generation and blocks new
// workers for the session until the matching endCancel.
func (e *Engine) beginCancel(sessionID string) uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generations == nil {
		e.generations = make(map[string]uint64)
	}
	if e.cancelling == nil {
		e.cancelling = make(map[string]int)
	}
	e.generations[sessionID]++
	e.cancelling[sessionID]++
	return e.generations[sessionID]
}

func (e *Engine) endCancel(sessionID string) {
	e.mu.Lock()
	n := e.cancelling[sessionID] - 1
	if n <= 0 {
		delete(e.cancelling, sessionID)
	} else {
		e.cancelling[sessionID] = n
	}
	e.mu.Unlock()
	// Let the dispatcher pick the session up again if a new turn was
	// submitted while cancellation was in progress.
	e.notify()
}

func (e *Engine) workerBusy(sessionID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, busy := e.workers[sessionID]
	return busy
}

func (e *Engine) waitWorkerGone(ctx context.Context, sessionID string, deadline time.Time) {
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		if !e.workerBusy(sessionID) || ctx.Err() != nil || time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (e *Engine) stale(sessionID string, gen uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.generations[sessionID] != gen
}

func (e *Engine) noteStaleCancel(sessionID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.staleCancels == nil {
		e.staleCancels = make(map[string]int)
	}
	e.staleCancels[sessionID]++
}

func (e *Engine) takeStaleCancels(sessionID string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := e.staleCancels[sessionID]
	delete(e.staleCancels, sessionID)
	return n
}
