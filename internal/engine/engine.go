// Package engine orchestrates the model/tool turn loop.
package engine

import (
	"context"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/errs"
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

// Start launches workers and recovery; it blocks until ctx is cancelled.
func (e *Engine) Start(ctx context.Context) error {
	return errs.ErrNotImplemented
}

// SubmitOptions carries optional request metadata.
type SubmitOptions struct {
	IdempotencyKey string
}

// SubmitResult reports the queued turn.
type SubmitResult struct {
	TurnID string
	Queued bool
}

// Submit enqueues a user turn.
func (e *Engine) Submit(ctx context.Context, sessionID, input string, opts SubmitOptions) (SubmitResult, error) {
	return SubmitResult{}, errs.ErrNotImplemented
}

// Cancel cancels the running and queued turns of a session.
func (e *Engine) Cancel(ctx context.Context, sessionID, reason string) error {
	return errs.ErrNotImplemented
}

// Close stops workers and releases resources.
func (e *Engine) Close(ctx context.Context) error {
	return errs.ErrNotImplemented
}
