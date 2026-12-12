package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/session"
)

type createSessionRequest struct {
	Title        string         `json:"title"`
	Provider     string         `json:"provider"`
	Model        string         `json:"model"`
	SystemPrompt string         `json:"system_prompt"`
	Workspace    string         `json:"workspace"`
	Metadata     map[string]any `json:"metadata"`
}

type submitTurnRequest struct {
	Input string `json:"input"`
}

type usageView struct {
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

type sessionView struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Status        string         `json:"status"`
	Provider      string         `json:"provider"`
	Model         string         `json:"model"`
	SystemPrompt  string         `json:"system_prompt,omitempty"`
	Workspace     string         `json:"workspace"`
	ClientID      string         `json:"client_id,omitempty"`
	ParentSession string         `json:"parent_session,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	CompletedAt   *time.Time     `json:"completed_at,omitempty"`
	Usage         *usageView     `json:"usage,omitempty"`
}

type turnView struct {
	ID           string     `json:"id"`
	SessionID    string     `json:"session_id"`
	Seq          int64      `json:"seq"`
	Status       string     `json:"status"`
	Input        string     `json:"input"`
	FinishReason string     `json:"finish_reason,omitempty"`
	ErrorCode    string     `json:"error_code,omitempty"`
	ErrorMessage string     `json:"error_message,omitempty"`
	QueuedAt     time.Time  `json:"queued_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

type messageView struct {
	ID         string            `json:"id"`
	SessionID  string            `json:"session_id"`
	TurnID     string            `json:"turn_id,omitempty"`
	Seq        int64             `json:"seq"`
	Role       string            `json:"role"`
	Content    string            `json:"content"`
	Name       string            `json:"name,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolCalls  []domain.ToolCall `json:"tool_calls,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
}

type auditEventView struct {
	Seq        int64           `json:"seq"`
	TS         time.Time       `json:"ts"`
	SessionID  string          `json:"session_id,omitempty"`
	TurnID     string          `json:"turn_id,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	Outcome    string          `json:"outcome"`
	Target     string          `json:"target,omitempty"`
	Detail     json.RawMessage `json:"detail"`
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.deps.Version,
		"commit":         s.deps.Commit,
		"build_date":     s.deps.BuildDate,
		"schema_version": s.deps.SchemaVersion,
	})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, http.StatusNotFound, "not_found", "route not found", false)
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	if err := decodeStrict(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	sess, err := s.deps.Sessions.Create(r.Context(), session.CreateOptions{
		Title:        req.Title,
		Provider:     req.Provider,
		Model:        req.Model,
		SystemPrompt: req.SystemPrompt,
		Workspace:    req.Workspace,
		ClientID:     ClientID(r),
		Metadata:     req.Metadata,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, audit.Event{
		SessionID: sess.ID,
		Actor:     "api",
		Action:    "session.create",
		Outcome:   "ok",
		Target:    sess.ID,
		Detail: jsonDetail(map[string]any{
			"provider":  sess.Provider,
			"model":     sess.Model,
			"client_id": sess.ClientID,
		}),
	})
	s.writeJSON(w, http.StatusCreated, sessionViewOf(sess, nil))
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := r.URL.Query().Get("status")
	if status != "" && !validSessionStatus(status) {
		s.fail(w, errBadRequest)
		return
	}
	sessions, err := s.deps.Sessions.List(r.Context(), r.URL.Query().Get("after"), limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := make([]sessionView, 0, len(sessions))
	for _, sess := range sessions {
		if status != "" && string(sess.Status) != status {
			continue
		}
		items = append(items, sessionViewOf(sess, nil))
	}
	resp := map[string]any{"sessions": items}
	if limit > 0 && len(items) == limit {
		resp["next_after"] = items[len(items)-1].ID
	}
	s.writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Sessions.Get(r.Context(), pathID(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	usage, err := s.deps.Sessions.Usage(r.Context(), sess.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, sessionViewOf(sess, &usage))
}

func (s *Server) handleSubmitTurn(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	if _, err := s.deps.Sessions.Get(r.Context(), sessionID); err != nil {
		s.fail(w, err)
		return
	}
	var req submitTurnRequest
	if err := decodeStrict(r, &req); err != nil {
		s.fail(w, err)
		return
	}

	var (
		turnID string
		pos    int
	)
	if s.deps.Engine != nil {
		res, err := s.deps.Engine.Submit(r.Context(), sessionID, req.Input, engine.SubmitOptions{
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
		})
		if err != nil {
			s.fail(w, err)
			return
		}
		turnID, pos = res.TurnID, res.QueuePosition
		// engine.Submit publishes turn.started(status=queued) before waking
		// the worker, so the SSE sequence stays ordered. Do not publish a
		// second queued event here.
	} else {
		turn, err := s.deps.Sessions.EnqueueTurn(r.Context(), sessionID, req.Input)
		if err != nil {
			s.fail(w, err)
			return
		}
		turnID = turn.ID
		pos, _ = s.deps.Sessions.QueuePosition(r.Context(), sessionID, turn.ID)
		s.events.publish(sessionID, sseEvent{
			Event: "turn.started",
			Data: map[string]any{
				"turn_id": turnID,
				"status":  "queued",
				"at":      s.now().Format(time.RFC3339Nano),
			},
		})
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{
		"turn_id":        turnID,
		"status":         "queued",
		"queue_position": pos,
	})
}

func (s *Server) handleListTurns(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	after, err := queryInt64(r, "after_seq", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit, err := queryInt(r, "limit", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	turns, err := s.deps.Sessions.ListTurns(r.Context(), sessionID, after, limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := make([]turnView, 0, len(turns))
	for _, t := range turns {
		items = append(items, turnViewOf(t))
	}
	resp := map[string]any{"turns": items}
	if limit > 0 && len(items) == limit {
		resp["next_after_seq"] = items[len(items)-1].Seq
	}
	s.writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	if _, err := s.deps.Sessions.Get(r.Context(), sessionID); err != nil {
		s.fail(w, err)
		return
	}
	after, err := queryInt64(r, "after_seq", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit, err := queryInt(r, "limit", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	msgs, err := s.deps.Sessions.Messages(r.Context(), sessionID, after, limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := make([]messageView, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, messageViewOf(m))
	}
	resp := map[string]any{"messages": items}
	if limit > 0 && len(items) == limit {
		resp["next_after_seq"] = items[len(items)-1].Seq
	}
	s.writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	sess, err := s.deps.Sessions.Get(r.Context(), sessionID)
	if err != nil {
		s.fail(w, err)
		return
	}
	n := 0
	if s.deps.Engine != nil {
		n, err = s.deps.Engine.Cancel(r.Context(), sessionID, "cancelled by API")
	} else {
		n, err = s.deps.Sessions.CancelQueued(r.Context(), sessionID, "cancelled by API")
		if err == nil && sess.Status == session.StatusRunning {
			_ = s.deps.Sessions.SetStatus(r.Context(), sessionID, session.StatusIdle)
		}
		if err == nil {
			s.audit(r, audit.Event{
				SessionID: sessionID,
				Actor:     "api",
				Action:    "session.cancel",
				Outcome:   "cancelled",
				Target:    sessionID,
				Detail:    jsonDetail(map[string]any{"cancelled_turns": n}),
			})
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if n > 0 {
		s.events.publish(sessionID, sseEvent{
			Event: "turn.finished",
			Data: map[string]any{
				"status":          "cancelled",
				"cancelled_turns": n,
				"at":              s.now().Format(time.RFC3339Nano),
			},
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"cancelled_turns": n})
}

func (s *Server) handleComplete(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	if err := s.deps.Sessions.SetStatus(r.Context(), sessionID, session.StatusCompleted); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, audit.Event{
		SessionID: sessionID,
		Actor:     "api",
		Action:    "session.complete",
		Outcome:   "ok",
		Target:    sessionID,
		Detail:    jsonDetail(map[string]any{"status": string(session.StatusCompleted)}),
	})
	sess, err := s.deps.Sessions.Get(r.Context(), sessionID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, sessionViewOf(sess, nil))
}

func (s *Server) handleSessionAudit(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	if _, err := s.deps.Sessions.Get(r.Context(), sessionID); err != nil {
		s.fail(w, err)
		return
	}
	after, err := queryInt64(r, "after_seq", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit, err := queryInt(r, "limit", 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	events, err := s.deps.Audit.List(r.Context(), audit.Filter{SessionID: sessionID, AfterSeq: after, Limit: limit})
	if err != nil {
		s.fail(w, err)
		return
	}
	items := make([]auditEventView, 0, len(events))
	for _, ev := range events {
		items = append(items, auditEventView{
			Seq:        ev.Seq,
			TS:         ev.Time,
			SessionID:  ev.SessionID,
			TurnID:     ev.TurnID,
			ToolCallID: ev.ToolCallID,
			Actor:      ev.Actor,
			Action:     ev.Action,
			Outcome:    ev.Outcome,
			Target:     ev.Target,
			Detail:     ev.Detail,
		})
	}
	resp := map[string]any{"events": items}
	if limit > 0 && len(items) == limit {
		resp["next_after_seq"] = items[len(items)-1].Seq
	}
	s.writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAuditVerify(w http.ResponseWriter, r *http.Request) {
	res, err := s.deps.Audit.Verify(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"ok":         res.OK,
		"checked":    res.Checked,
		"broken_seq": res.BrokenSeq,
		"reason":     res.Reason,
	})
}

func sessionViewOf(s *session.Session, usage *session.Usage) sessionView {
	v := sessionView{
		ID:            s.ID,
		Title:         s.Title,
		Status:        string(s.Status),
		Provider:      s.Provider,
		Model:         s.Model,
		SystemPrompt:  s.SystemPrompt,
		Workspace:     s.Workspace,
		ClientID:      s.ClientID,
		ParentSession: s.ParentSession,
		Metadata:      s.Metadata,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
		CompletedAt:   s.CompletedAt,
	}
	if usage != nil {
		v.Usage = &usageView{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			CachedTokens:     usage.CachedTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			TotalTokens:      usage.TotalTokens,
			CostUSD:          usage.CostUSD,
		}
	}
	return v
}

func turnViewOf(t *session.Turn) turnView {
	return turnView{
		ID:           t.ID,
		SessionID:    t.SessionID,
		Seq:          t.Seq,
		Status:       string(t.Status),
		Input:        t.Input,
		FinishReason: string(t.Finish),
		ErrorCode:    t.ErrorCode,
		ErrorMessage: t.ErrorMsg,
		QueuedAt:     t.QueuedAt,
		StartedAt:    t.StartedAt,
		FinishedAt:   t.FinishedAt,
	}
}

func messageViewOf(m domain.Message) messageView {
	return messageView{
		ID:         m.ID,
		SessionID:  m.SessionID,
		TurnID:     m.TurnID,
		Seq:        m.Seq,
		Role:       string(m.Role),
		Content:    m.Content,
		Name:       m.Name,
		ToolCallID: m.ToolCallID,
		ToolCalls:  m.ToolCalls,
		CreatedAt:  m.CreatedAt,
	}
}

func validSessionStatus(v string) bool {
	switch session.Status(v) {
	case session.StatusIdle, session.StatusRunning, session.StatusPaused,
		session.StatusCompleted, session.StatusFailed, session.StatusCancelled:
		return true
	default:
		return false
	}
}
