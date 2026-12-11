// Package engine orchestrates the model/tool turn loop.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/sandbox"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// Deps are the engine's collaborators.
type Deps struct {
	Sessions *session.Manager
	Provider provider.Provider
	Tools    *tools.Registry
	Sandbox  sandbox.Runner
	Cred     cred.Broker
	Audit    audit.Logger
	Clock    clock.Clock
	Config   Config
}

// Config bounds one engine instance.
type Config struct {
	MaxStepsPerTurn    int
	MaxTurnsPerSession int
	MaxContextBytes    int
	MaxToolResultBytes int
	DefaultToolTimeout time.Duration
}

// Engine is the per-session turn orchestrator.
type Engine struct {
	deps Deps
}

// New builds an engine.
func New(d Deps) (*Engine, error) {
	return &Engine{deps: d}, nil
}

// Start performs crash recovery and blocks until ctx is cancelled.
//
// The full model/tool turn loop is intentionally left to the next work item;
// the HTTP API already enqueues turns and can surface queued status. Keeping
// Start side-effect free (recovery only) means "serve" is safe to run while
// the loop lands.
func (e *Engine) Start(ctx context.Context) error {
	if e.deps.Sessions == nil {
		return errors.New("engine: nil session manager")
	}
	if _, err := e.deps.Sessions.RecoverInterrupted(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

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

// Submit enqueues a user turn.
func (e *Engine) Submit(ctx context.Context, sessionID, input string, opts SubmitOptions) (SubmitResult, error) {
	if e.deps.Sessions == nil {
		return SubmitResult{}, errors.New("engine: nil session manager")
	}
	turn, err := e.deps.Sessions.EnqueueTurn(ctx, sessionID, input)
	if err != nil {
		return SubmitResult{}, err
	}
	pos, err := e.deps.Sessions.QueuePosition(ctx, sessionID, turn.ID)
	if err != nil {
		pos = 0
	}
	if e.deps.Audit != nil {
		_ = e.deps.Audit.Emit(ctx, audit.Event{
			Time:      e.now(),
			SessionID: sessionID,
			TurnID:    turn.ID,
			Actor:     "engine",
			Action:    "turn.queued",
			Outcome:   "ok",
			Target:    turn.ID,
		})
	}
	return SubmitResult{TurnID: turn.ID, Queued: true, QueuePosition: pos}, nil
}

// Cancel cancels the queued turns of a session. Running-turn cancellation is
// wired when the turn loop lands; the API can still return a stable result.
func (e *Engine) Cancel(ctx context.Context, sessionID, reason string) error {
	if e.deps.Sessions == nil {
		return errors.New("engine: nil session manager")
	}
	n, err := e.deps.Sessions.CancelQueued(ctx, sessionID, reason)
	if err != nil {
		return err
	}
	if e.deps.Audit != nil {
		_ = e.deps.Audit.Emit(ctx, audit.Event{
			Time:      e.now(),
			SessionID: sessionID,
			Actor:     "engine",
			Action:    "turn.finish",
			Outcome:   "cancelled",
			Target:    sessionID,
			Detail:    json.RawMessage(fmt.Sprintf(`{"cancelled_turns":%d}`, n)),
		})
	}
	return nil
}

// Close stops workers and releases resources.
func (e *Engine) Close(ctx context.Context) error {
	return nil
}

func (e *Engine) now() time.Time {
	if e.deps.Clock != nil {
		return e.deps.Clock.Now().UTC()
	}
	return time.Now().UTC()
}
