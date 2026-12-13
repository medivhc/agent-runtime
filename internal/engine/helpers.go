package engine

import (
	"context"
	"encoding/json"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
)

func (e *Engine) emit(sessionID, event string, data map[string]any) {
	e.mu.Lock()
	sink := e.sink
	e.mu.Unlock()
	if sink != nil {
		sink.Publish(sessionID, event, data)
	}
}

func (e *Engine) audit(ctx context.Context, ev audit.Event) {
	if e.deps.Audit == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = e.now()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	_ = e.deps.Audit.Emit(writeCtx, ev)
}

func (e *Engine) maxSteps() int {
	if e.deps.Config.MaxStepsPerTurn > 0 {
		return e.deps.Config.MaxStepsPerTurn
	}
	return defaultMaxStepsPerTurn
}

func (e *Engine) maxContextBytes() int {
	if e.deps.Config.MaxContextBytes > 0 {
		return e.deps.Config.MaxContextBytes
	}
	return defaultMaxContextBytes
}

func (e *Engine) maxToolResultBytes() int {
	if e.deps.Config.MaxToolResultBytes > 0 {
		return e.deps.Config.MaxToolResultBytes
	}
	return defaultMaxToolResultBytes
}

func (e *Engine) toolTimeout() time.Duration {
	if e.deps.Config.DefaultToolTimeout > 0 {
		return e.deps.Config.DefaultToolTimeout
	}
	return defaultToolTimeout
}

func (e *Engine) now() time.Time {
	if e.deps.Clock != nil {
		return e.deps.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

func mustDetail(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
