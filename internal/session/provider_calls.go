package session

import (
	"context"
	"errors"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/store"
)

// ProviderCallWriter is the optional repository capability for persisting
// model invocations. SQLRepository implements it; lightweight test
// repositories may omit it, in which case calls are not recorded.
type ProviderCallWriter interface {
	InsertProviderCall(ctx context.Context, row store.ProviderCallRow) error
	FinishProviderCall(ctx context.Context, row store.ProviderCallRow) error
}

// ProviderCallResult is the terminal outcome of one model invocation.
type ProviderCallResult struct {
	Status            string // succeeded | failed
	ResponseJSON      string
	Usage             domain.Usage
	ProviderRequestID string
	ErrorCode         string
	ErrorMessage      string
	LatencyMS         int64
}

// BeginProviderCall records the start of a model call and returns its ID. A
// repository without usage support returns an empty ID and no error, so the
// engine can treat recording as best effort.
func (m *Manager) BeginProviderCall(ctx context.Context, sessionID, turnID, providerName, model, requestJSON string) (string, error) {
	if m.repo == nil {
		return "", errors.New("session: nil repository")
	}
	writer, ok := m.repo.(ProviderCallWriter)
	if !ok {
		return "", nil
	}
	callID, err := m.ids.New("call_")
	if err != nil {
		return "", err
	}
	row := store.ProviderCallRow{
		ID:          callID,
		SessionID:   sessionID,
		TurnID:      turnID,
		Provider:    providerName,
		Model:       model,
		RequestJSON: requestJSON,
		Status:      "running",
		CreatedAt:   store.FormatTime(m.now()),
	}
	if err := writer.InsertProviderCall(ctx, row); err != nil {
		return "", err
	}
	return callID, nil
}

// FinishProviderCall records the terminal state, usage and error of a model
// call. An empty callID is a no-op.
func (m *Manager) FinishProviderCall(ctx context.Context, callID string, res ProviderCallResult) error {
	if callID == "" {
		return nil
	}
	if m.repo == nil {
		return errors.New("session: nil repository")
	}
	writer, ok := m.repo.(ProviderCallWriter)
	if !ok {
		return nil
	}
	status := res.Status
	if status == "" {
		status = "succeeded"
	}
	row := store.ProviderCallRow{
		ID:                callID,
		Status:            status,
		ResponseJSON:      res.ResponseJSON,
		PromptTokens:      res.Usage.PromptTokens,
		CompletionTokens:  res.Usage.CompletionTokens,
		CachedTokens:      res.Usage.CachedTokens,
		ReasoningTokens:   res.Usage.ReasoningTokens,
		CostUSD:           res.Usage.CostUSD,
		EstimatedUsage:    res.Usage.Estimated,
		LatencyMS:         res.LatencyMS,
		ProviderRequestID: res.ProviderRequestID,
		ErrorCode:         res.ErrorCode,
		ErrorMessage:      res.ErrorMessage,
		FinishedAt:        store.FormatTime(m.now()),
	}
	return writer.FinishProviderCall(ctx, row)
}
