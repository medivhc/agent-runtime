// Package engine orchestrates the model/tool turn loop.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/domain"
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

// Close stops workers and releases resources.
func (e *Engine) Close(ctx context.Context) error {
	e.stopAll()
	return nil
}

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

func (e *Engine) runTurn(parent context.Context, t *session.Turn) {
	ctx, cancel := context.WithCancel(parent)
	ctx, span := tracing.Start(ctx, "engine.turn")
	defer tracing.End(ctx, span)
	rt := &runningTurn{id: t.ID, cancel: cancel, done: make(chan struct{})}
	e.register(t.SessionID, t.ID, rt)
	defer func() {
		cancel()
		e.unregister(t.SessionID, t.ID)
		close(rt.done)
	}()
	tracing.Event(ctx, tracing.LevelInfo, "engine.turn.start",
		tracing.Str("session", t.SessionID),
		tracing.Str("turn", t.ID),
	)

	finalized := false
	finalize := func(st session.TurnStatus, fr domain.FinishReason, code, msg string) {
		finalized = true
		e.finish(parent, t, st, fr, code, msg)
	}
	defer func() {
		if r := recover(); r != nil && !finalized {
			finalize(session.TurnFailed, domain.FinishError, "panic", fmt.Sprint(r))
		}
	}()

	s, err := e.deps.Sessions.Get(ctx, t.SessionID)
	if err != nil {
		finalize(session.TurnFailed, domain.FinishError, "internal_error", err.Error())
		return
	}

	e.audit(ctx, audit.Event{
		SessionID: s.ID,
		TurnID:    t.ID,
		Actor:     "engine",
		Action:    "turn.start",
		Outcome:   "ok",
		Target:    t.ID,
	})
	e.emit(s.ID, "turn.started", map[string]any{
		"turn_id": t.ID,
		"status":  string(session.TurnRunning),
		"at":      e.now().Format(time.RFC3339Nano),
	})

	finish, code, msg := e.runLoop(ctx, s, t)

	status := session.TurnCompleted
	switch {
	case parent.Err() != nil || errors.Is(ctx.Err(), context.Canceled):
		status, finish, code, msg = session.TurnCancelled, domain.FinishError, "cancelled", "cancelled"
	case code != "":
		status = session.TurnFailed
	}
	finalize(status, finish, code, msg)
}

func (e *Engine) runLoop(ctx context.Context, s *session.Session, t *session.Turn) (domain.FinishReason, string, string) {
	msgs, err := e.deps.Sessions.Context(ctx, s.ID, e.maxContextBytes())
	if err != nil {
		if ctx.Err() != nil {
			return domain.FinishError, "cancelled", "cancelled"
		}
		return domain.FinishError, "internal_error", err.Error()
	}

	steps := e.maxSteps()
	for step := 0; step < steps; step++ {
		if ctx.Err() != nil {
			return domain.FinishError, "cancelled", "cancelled"
		}

		req := provider.ChatRequest{Model: s.Model, Messages: msgs}
		if e.deps.Tools != nil {
			if specs := e.deps.Tools.Specs(nil); len(specs) > 0 {
				req.Tools = specs
				req.ToolChoice = "auto"
			}
		}

		var partial strings.Builder
		callID := e.beginProviderCall(ctx, s, t, req)
		started := time.Now()
		resp, err := e.deps.Provider.ChatStream(ctx, req, func(ev provider.StreamEvent) error {
			// Cancellation is a hard output boundary: once the turn context is
			// cancelled, a provider that ignores it (or races the cancel) must
			// not be able to publish more text. Return the cancellation to the
			// provider and drop the event.
			if err := ctx.Err(); err != nil {
				return err
			}
			if ev.Type == provider.StreamTextDelta && ev.TextDelta != "" {
				partial.WriteString(ev.TextDelta)
				e.emit(s.ID, "message.delta", map[string]any{
					"turn_id": t.ID,
					"text":    ev.TextDelta,
					"at":      e.now().Format(time.RFC3339Nano),
				})
			}
			return nil
		})
		e.finishProviderCall(ctx, callID, resp, err, started)
		if err != nil {
			if partial.Len() > 0 {
				e.persistPartialAssistant(ctx, s, t, partial.String())
			}
			if ctx.Err() != nil {
				return domain.FinishError, "cancelled", "cancelled"
			}
			return domain.FinishError, providerErrorCode(err), err.Error()
		}

		calls := resp.ToolCalls
		if len(calls) == 0 {
			calls = resp.Message.ToolCalls
		}
		assistant := resp.Message
		if assistant.Content == "" {
			assistant.Content = partial.String()
		}
		assistant.SessionID = s.ID
		assistant.TurnID = t.ID
		assistant.Role = domain.RoleAssistant
		if len(calls) > 0 {
			assistant.ToolCalls = calls
		}
		if _, err := e.deps.Sessions.AppendMessage(ctx, assistant); err != nil {
			if ctx.Err() != nil {
				return domain.FinishError, "cancelled", "cancelled"
			}
			return domain.FinishError, "internal_error", err.Error()
		}

		if len(calls) == 0 {
			fr := resp.FinishReason
			if fr == "" {
				fr = domain.FinishStop
			}
			return fr, "", ""
		}

		msgs = append(msgs, assistant)
		for i, call := range calls {
			if ctx.Err() != nil {
				e.synthesizeCancelled(ctx, s, t, calls[i:])
				return domain.FinishError, "cancelled", "cancelled"
			}
			msg, outcome := e.runTool(ctx, s, t, call)
			if outcome == tools.OutcomeCancelled {
				_ = e.appendToolMessage(context.WithoutCancel(ctx), s, t, msg)
				e.synthesizeCancelled(ctx, s, t, calls[i+1:])
				return domain.FinishError, "cancelled", "cancelled"
			}
			if err := e.appendToolMessage(ctx, s, t, msg); err != nil {
				if ctx.Err() != nil {
					return domain.FinishError, "cancelled", "cancelled"
				}
				return domain.FinishError, "internal_error", err.Error()
			}
			msgs = append(msgs, msg)
		}
	}

	return domain.FinishLength, "max_steps", fmt.Sprintf("maximum steps (%d) exceeded", steps)
}

func (e *Engine) runTool(ctx context.Context, s *session.Session, t *session.Turn, call domain.ToolCall) (domain.Message, string) {
	e.audit(ctx, audit.Event{
		SessionID:  s.ID,
		TurnID:     t.ID,
		ToolCallID: call.ID,
		Actor:      "engine",
		Action:     "tool.start",
		Outcome:    "ok",
		Target:     call.Name,
	})
	e.emit(s.ID, "tool.started", map[string]any{
		"turn_id":      t.ID,
		"tool_call_id": call.ID,
		"name":         call.Name,
		"at":           e.now().Format(time.RFC3339Nano),
	})

	start := time.Now()
	res := tools.Result{
		Content: `{"error":"tool registry unavailable"}`,
		IsError: true,
		Meta:    map[string]string{tools.MetaOutcome: tools.OutcomeError},
	}
	if e.deps.Tools != nil {
		res = e.deps.Tools.Invoke(ctx, tools.Call{
			ID:        call.ID,
			SessionID: s.ID,
			TurnID:    t.ID,
			Name:      call.Name,
			Arguments: call.Arguments,
			Workspace: s.Workspace,
		}, tools.InvokeOptions{
			MaxResultBytes: e.maxToolResultBytes(),
			Timeout:        e.toolTimeout(),
			Redactor:       tools.BasicRedactor{},
		})
	}

	outcome := tools.ResultOutcome(res)
	status := "succeeded"
	switch outcome {
	case tools.OutcomeDenied:
		status = "denied"
	case tools.OutcomeCancelled:
		status = "cancelled"
	case tools.OutcomeError:
		status = "failed"
	}

	data := map[string]any{
		"turn_id":      t.ID,
		"tool_call_id": call.ID,
		"name":         call.Name,
		"status":       status,
		"duration_ms":  time.Since(start).Milliseconds(),
		"at":           e.now().Format(time.RFC3339Nano),
	}
	if code := res.Meta[tools.MetaErrorCode]; code != "" {
		data["error_code"] = code
	}
	e.audit(ctx, audit.Event{
		SessionID:  s.ID,
		TurnID:     t.ID,
		ToolCallID: call.ID,
		Actor:      "engine",
		Action:     "tool.finish",
		Outcome:    outcome,
		Target:     call.Name,
	})
	e.emit(s.ID, "tool.finished", data)

	content := res.Content
	if content == "" {
		if res.IsError {
			content = `{"error":"tool failed"}`
		} else {
			content = `{}`
		}
	}
	return domain.Message{
		SessionID:  s.ID,
		TurnID:     t.ID,
		Role:       domain.RoleTool,
		Content:    content,
		Name:       call.Name,
		ToolCallID: call.ID,
	}, outcome
}

func (e *Engine) appendToolMessage(ctx context.Context, s *session.Session, t *session.Turn, msg domain.Message) error {
	msg.SessionID = s.ID
	msg.TurnID = t.ID
	msg.Role = domain.RoleTool
	if _, err := e.deps.Sessions.AppendMessage(ctx, msg); err != nil {
		return err
	}
	return nil
}

// beginProviderCall persists the start of a model invocation. Recording is
// best effort: failures must never abort a turn.
func (e *Engine) beginProviderCall(ctx context.Context, s *session.Session, t *session.Turn, req provider.ChatRequest) string {
	if e.deps.Sessions == nil {
		return ""
	}
	payload, err := json.Marshal(req)
	if err != nil {
		payload = []byte(`{}`)
	}
	payload = tools.BasicRedactor{}.Redact(payload)
	callID, err := e.deps.Sessions.BeginProviderCall(ctx, s.ID, t.ID, s.Provider, req.Model, string(payload))
	if err != nil {
		return ""
	}
	return callID
}

// finishProviderCall records the terminal provider response and usage. It uses
// a detached context so cancellation still leaves an auditable record.
func (e *Engine) finishProviderCall(ctx context.Context, callID string, resp provider.ChatResponse, callErr error, started time.Time) {
	if callID == "" || e.deps.Sessions == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	res := session.ProviderCallResult{
		Status:            "succeeded",
		Usage:             resp.Usage,
		ProviderRequestID: resp.ProviderRequestID,
		LatencyMS:         time.Since(started).Milliseconds(),
	}
	if callErr != nil {
		res.Status = "failed"
		res.ErrorCode = providerErrorCode(callErr)
		res.ErrorMessage = callErr.Error()
		payload, _ := json.Marshal(map[string]any{
			"error": map[string]string{"code": res.ErrorCode, "message": res.ErrorMessage},
		})
		res.ResponseJSON = string(tools.BasicRedactor{}.Redact(payload))
	} else {
		payload, err := json.Marshal(resp)
		if err != nil {
			payload = []byte(`{}`)
		}
		res.ResponseJSON = string(tools.BasicRedactor{}.Redact(payload))
		res.Usage = resp.Usage
	}
	_ = e.deps.Sessions.FinishProviderCall(writeCtx, callID, res)
}

// persistPartialAssistant keeps text that was already streamed to the client
// when a turn is cancelled or fails mid-stream. Without it the SSE consumer
// would see text that never appears in the persisted history.
func (e *Engine) persistPartialAssistant(parent context.Context, s *session.Session, t *session.Turn, content string) {
	if content == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), finishTimeout)
	defer cancel()
	_, _ = e.deps.Sessions.AppendMessage(ctx, domain.Message{
		SessionID: s.ID,
		TurnID:    t.ID,
		Role:      domain.RoleAssistant,
		Content:   content,
	})
}

func (e *Engine) synthesizeCancelled(ctx context.Context, s *session.Session, t *session.Turn, calls []domain.ToolCall) {
	if len(calls) == 0 {
		return
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	for _, call := range calls {
		msg := domain.Message{
			Content:    `{"error":"cancelled"}`,
			Name:       call.Name,
			ToolCallID: call.ID,
		}
		_ = e.appendToolMessage(pctx, s, t, msg)
		e.audit(pctx, audit.Event{
			SessionID:  s.ID,
			TurnID:     t.ID,
			ToolCallID: call.ID,
			Actor:      "engine",
			Action:     "tool.finish",
			Outcome:    tools.OutcomeCancelled,
			Target:     call.Name,
		})
		e.emit(s.ID, "tool.finished", map[string]any{
			"turn_id":      t.ID,
			"tool_call_id": call.ID,
			"name":         call.Name,
			"status":       tools.OutcomeCancelled,
			"at":           e.now().Format(time.RFC3339Nano),
		})
	}
}

func (e *Engine) finish(parent context.Context, t *session.Turn, st session.TurnStatus, fr domain.FinishReason, code, msg string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), finishTimeout)
	defer cancel()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = e.deps.Sessions.FinishTurn(ctx, t.ID, st, fr, code, msg)
		if err == nil || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 50 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}

	data := map[string]any{
		"turn_id":       t.ID,
		"status":        string(st),
		"finish_reason": string(fr),
		"error_code":    code,
		"at":            e.now().Format(time.RFC3339Nano),
	}
	if err != nil {
		data["persisted"] = false
		tracing.Event(ctx, tracing.LevelError, "engine.turn.finish_failed",
			tracing.Str("session", t.SessionID),
			tracing.Str("turn", t.ID),
			tracing.Err(err),
		)
	}
	e.emit(t.SessionID, "turn.finished", data)
	e.audit(ctx, audit.Event{
		SessionID: t.SessionID,
		TurnID:    t.ID,
		Actor:     "engine",
		Action:    "turn.finish",
		Outcome:   auditOutcome(st),
		Target:    t.ID,
	})
	if err != nil {
		e.audit(ctx, audit.Event{
			SessionID: t.SessionID,
			TurnID:    t.ID,
			Actor:     "engine",
			Action:    "turn.finish.persist_failed",
			Outcome:   "error",
			Target:    t.ID,
			Detail:    mustDetail(map[string]any{"error": err.Error()}),
		})
	}
}

// auditOutcome maps a terminal turn status to the audit outcome enum.
func auditOutcome(st session.TurnStatus) string {
	switch st {
	case session.TurnCompleted:
		return "ok"
	case session.TurnCancelled:
		return "cancelled"
	default:
		return "error"
	}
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

func (e *Engine) notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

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

func providerErrorCode(err error) string {
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Kind != "" {
		return string(pe.Kind)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return string(provider.ErrTimeout)
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "provider_error"
	}
}

func mustDetail(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
