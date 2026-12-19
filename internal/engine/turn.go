package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tools"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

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
		tc := tools.Call{
			ID:        call.ID,
			SessionID: s.ID,
			TurnID:    t.ID,
			Name:      call.Name,
			Arguments: call.Arguments,
			Workspace: s.Workspace,
		}
		tc, cleanup, credErr := e.prepareToolCall(ctx, s, t, tc)
		if credErr != nil {
			res = *credErr
		} else {
			res = e.deps.Tools.Invoke(ctx, tc, tools.InvokeOptions{
				MaxResultBytes: e.maxToolResultBytes(),
				Timeout:        e.toolTimeout(),
				Redactor:       tools.BasicRedactor{},
			})
		}
		if cleanup != nil {
			cleanup()
		}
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
