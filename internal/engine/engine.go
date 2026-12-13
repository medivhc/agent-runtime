// Package engine orchestrates the model/tool turn loop.
package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/sandbox"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tools"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

const (
	defaultMaxStepsPerTurn    = 16
	defaultMaxContextBytes    = 1 << 20
	defaultMaxToolResultBytes = 64 << 10
	defaultToolTimeout        = 60 * time.Second
	defaultDispatchInterval   = 100 * time.Millisecond
	defaultMaxConcurrent      = 8
	finishTimeout             = 5 * time.Second
	// maxCarriedTraces bounds the process-local map that carries the submitting
	// request's trace context from Submit to the session worker. Entries are
	// deleted when the turn is claimed; the cap only protects read-only or
	// runaway producers that enqueue without a worker.
	maxCarriedTraces = 4096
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
	// MaxConcurrentSessions caps how many session workers may run at once.
	// Excess sessions stay queued in SQLite and are retried by the dispatcher.
	MaxConcurrentSessions int
	// MaxConcurrentSessionsPerClient caps one client's share of workers. A
	// non-positive value disables the per-client cap.
	MaxConcurrentSessionsPerClient int
}

// EventSink receives live turn events for the HTTP SSE hub. Implementations
// must be safe for concurrent use and must never block a turn.
type EventSink interface {
	Publish(sessionID, event string, data map[string]any)
}

type runningTurn struct {
	id     string
	cancel context.CancelFunc
	done   chan struct{}
}

// Engine is the per-session turn orchestrator.
type Engine struct {
	deps Deps

	mu             sync.Mutex
	sink           EventSink
	workers        map[string]struct{}
	activeByClient map[string]int
	perClient      int
	active         map[string]map[string]*runningTurn
	generations    map[string]uint64
	cancelling     map[string]int
	staleCancels   map[string]int
	wake           chan struct{}
	slots          chan struct{}

	// traceCtx carries the request span of a submitted turn into the async
	// session worker. tracekit spans are propagated through context, and the
	// HTTP request ends before the worker runs, so the context must be kept by
	// value until ClaimNextTurn hands the turn to runTurn.
	traceMu  sync.Mutex
	traceCtx map[string]context.Context
}

// New builds an engine.
func New(d Deps) (*Engine, error) {
	limit := d.Config.MaxConcurrentSessions
	if limit <= 0 {
		limit = defaultMaxConcurrent
	}
	return &Engine{
		deps:           d,
		workers:        make(map[string]struct{}),
		activeByClient: make(map[string]int),
		perClient:      d.Config.MaxConcurrentSessionsPerClient,
		active:         make(map[string]map[string]*runningTurn),
		generations:    make(map[string]uint64),
		cancelling:     make(map[string]int),
		staleCancels:   make(map[string]int),
		wake:           make(chan struct{}, 1),
		slots:          make(chan struct{}, limit),
		traceCtx:       make(map[string]context.Context),
	}, nil
}

// SetEventSink installs the live event sink. It is safe to call before or
// after Start.
func (e *Engine) SetEventSink(sink EventSink) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sink = sink
}

// Start performs crash recovery and runs queued turns until ctx is cancelled.
//
// Without a provider the engine stays in read-only mode: recovery runs, but no
// turn worker is started. This keeps "serve" usable while the model adapter is
// not configured and preserves the earlier skeleton behaviour.
func (e *Engine) Start(ctx context.Context) error {
	if e.deps.Sessions == nil {
		return errors.New("engine: nil session manager")
	}
	ctx, span := tracing.Start(ctx, "engine.start")
	defer tracing.End(ctx, span)

	report, err := e.deps.Sessions.RecoverInterruptedReport(ctx)
	if err != nil {
		tracing.Event(ctx, tracing.LevelError, "engine.recover.failed", tracing.Err(err))
		return err
	}
	for _, rt := range report.InterruptedTurns {
		e.audit(ctx, audit.Event{
			SessionID: rt.SessionID,
			TurnID:    rt.TurnID,
			Actor:     "engine",
			Action:    "turn.interrupted",
			Outcome:   "error",
			Target:    rt.TurnID,
			Detail:    mustDetail(map[string]any{"error_code": "interrupted"}),
		})
	}
	for _, call := range report.RepairedCalls {
		e.audit(ctx, audit.Event{
			SessionID:  call.SessionID,
			TurnID:     call.TurnID,
			ToolCallID: call.ToolCallID,
			Actor:      "engine",
			Action:     "tool.finish",
			Outcome:    "error",
			Target:     call.Name,
			Detail:     mustDetail(map[string]any{"error_code": "interrupted"}),
		})
	}
	interrupted := len(report.InterruptedTurns)
	if interrupted == 0 {
		interrupted = report.Interrupted
	}
	e.audit(ctx, audit.Event{
		Actor:   "engine",
		Action:  "session.recover",
		Outcome: "ok",
		Target:  "startup",
		Detail: mustDetail(map[string]any{
			"interrupted_turns":   interrupted,
			"repaired_tool_calls": report.RepairedToolCalls,
			"queued_sessions":     len(report.QueuedSessions),
		}),
	})
	tracing.Event(ctx, tracing.LevelInfo, "engine.recover",
		tracing.Int("turns", int64(interrupted)),
		tracing.Int("repaired_tools", int64(report.RepairedToolCalls)),
		tracing.Int("queued_sessions", int64(len(report.QueuedSessions))),
	)

	if e.deps.Provider == nil {
		tracing.Event(ctx, tracing.LevelInfo, "engine.readonly")
		<-ctx.Done()
		return ctx.Err()
	}
	tracing.Event(ctx, tracing.LevelInfo, "engine.start",
		tracing.Int("max_concurrent", int64(cap(e.slots))),
		tracing.Int("queued_sessions", int64(len(report.QueuedSessions))),
	)
	go e.dispatch(ctx)
	e.notify()
	<-ctx.Done()
	e.stopAll()
	return ctx.Err()
}

// Close stops workers and releases resources.
func (e *Engine) Close(ctx context.Context) error {
	e.stopAll()
	return nil
}
