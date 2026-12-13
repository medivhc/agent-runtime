package engine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tools"
)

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
