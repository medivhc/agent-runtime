package store

// Contract coverage for the provider-call persistence boundary. Usage and cost
// rows are the source of truth for the API usage endpoint and for operator
// metrics, so the lifecycle, defaulting and aggregation rules are pinned here.

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestContractProviderCallLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 13, 4, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_calls", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	turn := TurnRow{ID: "turn_calls", SessionID: "ses_calls", Input: "hi", QueuedAt: at}
	if err := st.InsertTurn(ctx, &turn); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}

	start := ProviderCallRow{
		ID:          "call_start",
		SessionID:   "ses_calls",
		TurnID:      "turn_calls",
		Provider:    "openai",
		Model:       "gpt-test",
		RequestJSON: `{"messages":[]}`,
		CreatedAt:   at,
	}
	if err := st.InsertProviderCall(ctx, start); err != nil {
		t.Fatalf("InsertProviderCall: %v", err)
	}

	got, err := st.GetProviderCall(ctx, start.ID)
	if err != nil {
		t.Fatalf("GetProviderCall: %v", err)
	}
	if got.Status != "running" {
		t.Fatalf("default status = %q, want running", got.Status)
	}
	if got.ResponseJSON != "" || got.ProviderRequestID != "" || got.FinishedAt != "" {
		t.Fatalf("running row has terminal fields: %+v", got)
	}

	finish := ProviderCallRow{
		ID:                start.ID,
		Status:            "",
		ResponseJSON:      `{"id":"resp_1"}`,
		PromptTokens:      11,
		CompletionTokens:  22,
		CachedTokens:      3,
		ReasoningTokens:   4,
		CostUSD:           0.001234,
		EstimatedUsage:    true,
		LatencyMS:         321,
		ProviderRequestID: "req_1",
		FinishedAt:        at,
	}
	if err := st.FinishProviderCall(ctx, finish); err != nil {
		t.Fatalf("FinishProviderCall: %v", err)
	}
	got, err = st.GetProviderCall(ctx, start.ID)
	if err != nil {
		t.Fatalf("GetProviderCall after finish: %v", err)
	}
	if got.Status != "succeeded" {
		t.Fatalf("default finish status = %q, want succeeded", got.Status)
	}
	if got.PromptTokens != 11 || got.CompletionTokens != 22 || got.CachedTokens != 3 || got.ReasoningTokens != 4 {
		t.Fatalf("usage = %+v", got)
	}
	if got.CostUSD != 0.001234 || !got.EstimatedUsage || got.LatencyMS != 321 {
		t.Fatalf("cost/estimated/latency = %v/%v/%d", got.CostUSD, got.EstimatedUsage, got.LatencyMS)
	}
	if got.ProviderRequestID != "req_1" || got.FinishedAt != at || got.ResponseJSON == "" {
		t.Fatalf("terminal fields = %+v", got)
	}

	failed := ProviderCallRow{
		ID:           "call_failed",
		Status:       "failed",
		ErrorCode:    "timeout",
		ErrorMessage: "provider timed out",
		FinishedAt:   at,
	}
	if err := st.InsertProviderCall(ctx, ProviderCallRow{
		ID: "call_failed", SessionID: "ses_calls", TurnID: "turn_calls",
		Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at,
	}); err != nil {
		t.Fatalf("InsertProviderCall failed: %v", err)
	}
	if err := st.FinishProviderCall(ctx, failed); err != nil {
		t.Fatalf("FinishProviderCall failed: %v", err)
	}
	got, err = st.GetProviderCall(ctx, failed.ID)
	if err != nil {
		t.Fatalf("GetProviderCall failed: %v", err)
	}
	// A failed call keeps its terminal status and redacted error fields.
	if got.Status != "failed" {
		t.Fatalf("finish status = %q, want failed", got.Status)
	}
	if got.ErrorCode != "timeout" || got.ErrorMessage != "provider timed out" {
		t.Fatalf("error fields = %+v", got)
	}

	if err := st.FinishProviderCall(ctx, ProviderCallRow{ID: "call_missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FinishProviderCall(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := st.GetProviderCall(ctx, "call_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProviderCall(unknown) = %v, want ErrNotFound", err)
	}
}

func TestContractProviderCallUsageAggregation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	for _, id := range []string{"ses_usage", "ses_other"} {
		if err := st.InsertSession(ctx, testSessionRow(id, now)); err != nil {
			t.Fatalf("InsertSession(%s): %v", id, err)
		}
		if err := st.InsertTurn(ctx, &TurnRow{
			ID: "turn_" + id, SessionID: id, Input: "hi", QueuedAt: at,
		}); err != nil {
			t.Fatalf("InsertTurn(%s): %v", id, err)
		}
	}

	calls := []ProviderCallRow{
		{ID: "call_a", SessionID: "ses_usage", TurnID: "turn_ses_usage", Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at},
		{ID: "call_b", SessionID: "ses_usage", TurnID: "turn_ses_usage", Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at},
		{ID: "call_c", SessionID: "ses_usage", TurnID: "turn_ses_usage", Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at},
		{ID: "call_other", SessionID: "ses_other", TurnID: "turn_ses_other", Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at},
	}
	for _, row := range calls {
		if err := st.InsertProviderCall(ctx, row); err != nil {
			t.Fatalf("InsertProviderCall(%s): %v", row.ID, err)
		}
	}

	finishes := []ProviderCallRow{
		{ID: "call_a", Status: "succeeded", PromptTokens: 10, CompletionTokens: 20, CachedTokens: 2, ReasoningTokens: 3, CostUSD: 0.001, FinishedAt: at},
		{ID: "call_b", Status: "succeeded", PromptTokens: 5, CompletionTokens: 6, CachedTokens: 1, ReasoningTokens: 0, CostUSD: 0.0005, FinishedAt: at},
		{ID: "call_other", Status: "failed", PromptTokens: 100, CompletionTokens: 200, CostUSD: 1, ErrorCode: "timeout", FinishedAt: at},
	}
	for _, row := range finishes {
		if err := st.FinishProviderCall(ctx, row); err != nil {
			t.Fatalf("FinishProviderCall(%s): %v", row.ID, err)
		}
	}

	usage, err := st.SessionUsage(ctx, "ses_usage")
	if err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}
	if usage.PromptTokens != 15 || usage.CompletionTokens != 26 || usage.CachedTokens != 3 || usage.ReasoningTokens != 3 {
		t.Fatalf("usage = %+v, want 15/26/3/3", usage)
	}
	if usage.CostUSD != 0.0015 {
		t.Fatalf("cost = %v, want 0.0015", usage.CostUSD)
	}

	empty, err := st.SessionUsage(ctx, "ses_empty")
	if err != nil {
		t.Fatalf("SessionUsage(empty): %v", err)
	}
	if empty != (UsageRow{}) {
		t.Fatalf("usage for unknown session = %+v, want zero", empty)
	}
}
