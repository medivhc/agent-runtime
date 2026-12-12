package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

type providerTraceEvent struct {
	Level string         `json:"level"`
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func readProviderTrace(t *testing.T, dir string) []providerTraceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []providerTraceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev providerTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode: %v (%q)", err, line)
			}
			out = append(out, ev)
		}
		_ = f.Close()
	}
	return out
}

func providerTraceByName(events []providerTraceEvent, name string) (providerTraceEvent, bool) {
	for _, ev := range events {
		if ev.Event == name {
			return ev, true
		}
	}
	return providerTraceEvent{}, false
}

func initProviderTrace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })
	return dir
}

func TestProviderChatEmitsTrace(t *testing.T) {
	dir := initProviderTrace(t)
	srv := fixtureServer(t, readFixture(t, "chat_basic.json"), "application/json", nil)
	c := newTestClient(t, srv.URL+"/v1", 1)

	ctx, span := tracing.Start(context.Background(), "test.provider")
	wantTrace := tracing.SpanTraceID(span)
	if _, err := c.Chat(ctx, provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: "hi"}},
	}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	tracing.End(ctx, span)
	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	events := readProviderTrace(t, dir)
	request, ok := providerTraceByName(events, "provider.request")
	if !ok {
		t.Fatalf("missing provider.request in %+v", events)
	}
	response, ok := providerTraceByName(events, "provider.response")
	if !ok {
		t.Fatalf("missing provider.response in %+v", events)
	}
	if request.Trace != wantTrace || response.Trace != wantTrace {
		t.Fatalf("traces = %q/%q, want %q", request.Trace, response.Trace, wantTrace)
	}
	if request.KV["model"] != "gpt-test" || request.KV["stream"] != false {
		t.Fatalf("provider.request kv = %+v", request.KV)
	}
	if response.KV["finish"] != string(domain.FinishStop) || response.KV["request"] != "chatcmpl-basic" {
		t.Fatalf("provider.response kv = %+v", response.KV)
	}
	if in, _ := response.KV["in_tokens"].(float64); in != 12 {
		t.Fatalf("in_tokens = %#v", response.KV["in_tokens"])
	}
}

func TestProviderChatStreamEmitsTrace(t *testing.T) {
	dir := initProviderTrace(t)
	srv := fixtureServer(t, readFixture(t, "text_stream.sse"), "text/event-stream", nil)
	c := newTestClient(t, srv.URL, 1)

	ctx, span := tracing.Start(context.Background(), "test.provider.stream")
	wantTrace := tracing.SpanTraceID(span)
	var text string
	if _, err := c.ChatStream(ctx, provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: "hi"}},
	}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamTextDelta {
			text += ev.TextDelta
		}
		return nil
	}); err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	tracing.End(ctx, span)
	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if text != "Hello world" {
		t.Fatalf("text = %q", text)
	}

	events := readProviderTrace(t, dir)
	request, ok := providerTraceByName(events, "provider.request")
	if !ok {
		t.Fatalf("missing provider.request in %+v", events)
	}
	response, ok := providerTraceByName(events, "provider.response")
	if !ok {
		t.Fatalf("missing provider.response in %+v", events)
	}
	if request.Trace != wantTrace || response.Trace != wantTrace {
		t.Fatalf("traces = %q/%q, want %q", request.Trace, response.Trace, wantTrace)
	}
	if request.KV["stream"] != true {
		t.Fatalf("provider.request kv = %+v", request.KV)
	}
	if chunks, _ := response.KV["chunks"].(float64); chunks < 1 {
		t.Fatalf("chunks = %#v", response.KV["chunks"])
	}
	if _, ok := response.KV["ttfb"]; !ok {
		t.Fatalf("provider.response missing ttfb: %+v", response.KV)
	}
}

func TestProviderChatErrorEmitsTrace(t *testing.T) {
	dir := initProviderTrace(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL+"/v1", 0)

	ctx, span := tracing.Start(context.Background(), "test.provider.error")
	wantTrace := tracing.SpanTraceID(span)
	if _, err := c.Chat(ctx, provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: "hi"}},
	}); err == nil {
		t.Fatal("Chat succeeded on a 500 response")
	}
	tracing.End(ctx, span)
	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	events := readProviderTrace(t, dir)
	request, ok := providerTraceByName(events, "provider.request")
	if !ok {
		t.Fatalf("missing provider.request in %+v", events)
	}
	errorEvent, ok := providerTraceByName(events, "provider.error")
	if !ok {
		t.Fatalf("missing provider.error in %+v", events)
	}
	if request.Trace != wantTrace || errorEvent.Trace != wantTrace {
		t.Fatalf("traces = %q/%q, want %q", request.Trace, errorEvent.Trace, wantTrace)
	}
	if errorEvent.Level != "error" {
		t.Fatalf("provider.error level = %q, want error", errorEvent.Level)
	}
	if errorEvent.KV["provider"] != "openai" || errorEvent.KV["kind"] == "" {
		t.Fatalf("provider.error kv = %+v", errorEvent.KV)
	}
	if _, ok := errorEvent.KV["error"]; !ok {
		t.Fatalf("provider.error missing error field: %+v", errorEvent.KV)
	}
}
