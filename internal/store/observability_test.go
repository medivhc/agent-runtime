package store

// Observability contract for the persistence layer: provider usage and startup
// recovery are key operational paths, so the emitted trace events and their
// numeric pointer fields are pinned here.

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

type storeTraceEvent struct {
	Level string         `json:"level"`
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func readStoreTrace(t *testing.T, dir string) []storeTraceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []storeTraceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev storeTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode %s: %v (%q)", name, err, line)
			}
			out = append(out, ev)
		}
		if err := sc.Err(); err != nil {
			_ = f.Close()
			t.Fatalf("scan %s: %v", name, err)
		}
		_ = f.Close()
	}
	return out
}

func storeTraceByName(t *testing.T, events []storeTraceEvent, name string) storeTraceEvent {
	t.Helper()
	for _, ev := range events {
		if ev.Event == name {
			return ev
		}
	}
	t.Fatalf("missing trace event %q in %+v", name, events)
	return storeTraceEvent{}
}

func TestProviderUsageAndRecoveryEmitTrace(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace, Capacity: 256}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_trace", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	if err := st.InsertTurn(ctx, &TurnRow{
		ID: "turn_trace", SessionID: "ses_trace", Input: "hi", QueuedAt: at,
	}); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}
	if err := st.InsertProviderCall(ctx, ProviderCallRow{
		ID: "call_trace", SessionID: "ses_trace", TurnID: "turn_trace",
		Provider: "openai", Model: "gpt-test", RequestJSON: `{}`, CreatedAt: at,
	}); err != nil {
		t.Fatalf("InsertProviderCall: %v", err)
	}
	if err := st.FinishProviderCall(ctx, ProviderCallRow{
		ID: "call_trace", Status: "succeeded",
		PromptTokens: 7, CompletionTokens: 9, CachedTokens: 2, ReasoningTokens: 1,
		CostUSD: 0.00042, LatencyMS: 123, FinishedAt: at,
	}); err != nil {
		t.Fatalf("FinishProviderCall: %v", err)
	}
	if _, err := st.SessionUsage(ctx, "ses_trace"); err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}

	// A running turn must be observable when startup recovery interrupts it.
	if _, err := st.ClaimTurnAndAppendInput(ctx, "ses_trace", at, func() (string, error) {
		return "msg_trace", nil
	}); err != nil {
		t.Fatalf("ClaimTurnAndAppendInput: %v", err)
	}
	report, err := st.RecoverInterruptedReport(ctx, at, nil)
	if err != nil {
		t.Fatalf("RecoverInterruptedReport: %v", err)
	}
	if len(report.InterruptedTurns) != 1 {
		t.Fatalf("interrupted turns = %+v", report.InterruptedTurns)
	}

	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readStoreTrace(t, dir)

	start := storeTraceByName(t, events, "store.provider_call.start")
	if start.KV["call"] != "call_trace" || start.KV["session"] != "ses_trace" ||
		start.KV["provider"] != "openai" || start.KV["status"] != "running" {
		t.Fatalf("provider_call.start kv = %+v", start.KV)
	}

	finish := storeTraceByName(t, events, "store.provider_call.finish")
	if finish.Level != "info" {
		t.Fatalf("provider_call.finish level = %q, want info", finish.Level)
	}
	for key, want := range map[string]float64{
		"prompt_tokens": 7, "completion_tokens": 9, "cached_tokens": 2,
		"reasoning_tokens": 1, "latency_ms": 123,
	} {
		if got, _ := finish.KV[key].(float64); got != want {
			t.Fatalf("provider_call.finish %s = %#v, want %v", key, finish.KV[key], want)
		}
	}
	if finish.KV["status"] != "succeeded" || finish.KV["cost_usd"] != "0.000420" || finish.KV["estimated"] != false {
		t.Fatalf("provider_call.finish kv = %+v", finish.KV)
	}

	usage := storeTraceByName(t, events, "store.usage")
	if usage.KV["session"] != "ses_trace" || usage.KV["cost_usd"] != "0.000420" {
		t.Fatalf("store.usage kv = %+v", usage.KV)
	}
	if got, _ := usage.KV["prompt_tokens"].(float64); got != 7 {
		t.Fatalf("store.usage prompt_tokens = %#v", usage.KV["prompt_tokens"])
	}

	recover := storeTraceByName(t, events, "store.recover")
	if got, _ := recover.KV["turns"].(float64); got != 1 {
		t.Fatalf("store.recover turns = %#v", recover.KV["turns"])
	}
	if got, _ := recover.KV["queued_sessions"].(float64); got != 0 {
		t.Fatalf("store.recover queued_sessions = %#v", recover.KV["queued_sessions"])
	}
	if _, ok := recover.KV["dur"]; !ok {
		t.Fatalf("store.recover missing dur: %+v", recover.KV)
	}
}
