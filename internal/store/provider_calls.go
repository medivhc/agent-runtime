package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// ProviderCallRow is one persisted model invocation. Rows are inserted when the
// request starts (status=running) and completed when the provider returns.
type ProviderCallRow struct {
	ID                string
	SessionID         string
	TurnID            string
	Provider          string
	Model             string
	RequestJSON       string
	Status            string
	ResponseJSON      string
	PromptTokens      int
	CompletionTokens  int
	CachedTokens      int
	ReasoningTokens   int
	CostUSD           float64
	EstimatedUsage    bool
	LatencyMS         int64
	ProviderRequestID string
	ErrorCode         string
	ErrorMessage      string
	CreatedAt         string
	FinishedAt        string
}

// InsertProviderCall persists a started provider call. The caller owns the ID
// and the timestamp formatting.
func (s *Store) InsertProviderCall(ctx context.Context, r ProviderCallRow) error {
	status := r.Status
	if status == "" {
		status = "running"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO provider_calls (
			id, session_id, turn_id, provider, model, request_json, status,
			provider_request_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)`,
		r.ID, r.SessionID, r.TurnID, r.Provider, r.Model, r.RequestJSON, status,
		r.ProviderRequestID, r.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("store: insert provider call %q: %w", r.ID, err)
	}
	tracing.Event(ctx, tracing.LevelDebug, "store.provider_call.start",
		tracing.Str("call", r.ID),
		tracing.Str("session", r.SessionID),
		tracing.Str("turn", r.TurnID),
		tracing.Str("provider", r.Provider),
		tracing.Str("model", r.Model),
		tracing.Str("status", status),
	)
	return nil
}

// FinishProviderCall records the terminal provider response, usage and error.
func (s *Store) FinishProviderCall(ctx context.Context, r ProviderCallRow) error {
	status := r.Status
	if status == "" {
		status = "succeeded"
	}
	estimated := 0
	if r.EstimatedUsage {
		estimated = 1
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE provider_calls SET
			status = ?,
			response_json = NULLIF(?, ''),
			prompt_tokens = ?,
			completion_tokens = ?,
			cached_tokens = ?,
			reasoning_tokens = ?,
			cost_usd = ?,
			estimated_usage = ?,
			latency_ms = ?,
			provider_request_id = NULLIF(?, ''),
			error_code = NULLIF(?, ''),
			error_message = NULLIF(?, ''),
			finished_at = NULLIF(?, '')
		WHERE id = ?`,
		status, r.ResponseJSON,
		r.PromptTokens, r.CompletionTokens, r.CachedTokens, r.ReasoningTokens,
		r.CostUSD, estimated, r.LatencyMS,
		r.ProviderRequestID, r.ErrorCode, r.ErrorMessage, r.FinishedAt,
		r.ID,
	)
	if err != nil {
		return fmt.Errorf("store: finish provider call %q: %w", r.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: finish provider call %q: %w", r.ID, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	level := tracing.LevelInfo
	if status != "succeeded" {
		level = tracing.LevelWarn
	}
	tracing.Event(ctx, level, "store.provider_call.finish",
		tracing.Str("call", r.ID),
		tracing.Str("status", status),
		tracing.Int("prompt_tokens", int64(r.PromptTokens)),
		tracing.Int("completion_tokens", int64(r.CompletionTokens)),
		tracing.Int("cached_tokens", int64(r.CachedTokens)),
		tracing.Int("reasoning_tokens", int64(r.ReasoningTokens)),
		tracing.Str("cost_usd", strconv.FormatFloat(r.CostUSD, 'f', 6, 64)),
		tracing.Int("latency_ms", r.LatencyMS),
		tracing.Bool("estimated", r.EstimatedUsage),
		tracing.Str("error_code", r.ErrorCode),
	)
	return nil
}

// GetProviderCall loads one provider call. It exists for diagnostics and tests;
// the HTTP API only consumes the aggregate usage.
func (s *Store) GetProviderCall(ctx context.Context, id string) (ProviderCallRow, error) {
	var (
		r            ProviderCallRow
		responseJSON sql.NullString
		requestID    sql.NullString
		errorCode    sql.NullString
		errorMessage sql.NullString
		finishedAt   sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, turn_id, provider, model, request_json, status,
		       COALESCE(response_json, ''), prompt_tokens, completion_tokens,
		       cached_tokens, reasoning_tokens, cost_usd, estimated_usage,
		       latency_ms, COALESCE(provider_request_id, ''),
		       COALESCE(error_code, ''), COALESCE(error_message, ''),
		       created_at, COALESCE(finished_at, '')
		FROM provider_calls WHERE id = ?`, id).Scan(
		&r.ID, &r.SessionID, &r.TurnID, &r.Provider, &r.Model, &r.RequestJSON, &r.Status,
		&responseJSON, &r.PromptTokens, &r.CompletionTokens, &r.CachedTokens,
		&r.ReasoningTokens, &r.CostUSD, &r.EstimatedUsage, &r.LatencyMS,
		&requestID, &errorCode, &errorMessage, &r.CreatedAt, &finishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderCallRow{}, ErrNotFound
	}
	if err != nil {
		return ProviderCallRow{}, fmt.Errorf("store: get provider call %q: %w", id, err)
	}
	r.ResponseJSON = responseJSON.String
	r.ProviderRequestID = requestID.String
	r.ErrorCode = errorCode.String
	r.ErrorMessage = errorMessage.String
	r.FinishedAt = finishedAt.String
	return r, nil
}
