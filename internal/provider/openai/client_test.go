package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func fixtureServer(t *testing.T, body []byte, contentType string, capture func(*http.Request, []byte)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if capture != nil {
			capture(r, reqBody)
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestClient(t *testing.T, baseURL string, maxRetries int) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: baseURL, APIKey: "test-key", MaxRetries: maxRetries})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.jitter = func(time.Duration) time.Duration { return 0 }
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("empty BaseURL must be rejected")
	}
	for _, u := range []string{"://bad", "ftp://example.com/v1", "not a url"} {
		if _, err := New(Config{BaseURL: u}); err == nil {
			t.Fatalf("BaseURL %q must be rejected", u)
		}
	}

	c, err := New(Config{BaseURL: "https://example.com/v1/", APIKey: "k"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.Name() != "openai" {
		t.Fatalf("Name = %q", c.Name())
	}
	caps := c.Capabilities()
	if !caps.Streaming || !caps.ToolCalls || caps.UsageInStream {
		t.Fatalf("Capabilities = %+v", caps)
	}
	if c.endpoint() != "https://example.com/v1/chat/completions" {
		t.Fatalf("endpoint = %q", c.endpoint())
	}
}

func TestChatBasicAndRequestShape(t *testing.T) {
	var (
		gotMethod, gotPath, gotAuth, gotCT string
		gotBody                            map[string]any
	)
	srv := fixtureServer(t, readFixture(t, "chat_basic.json"), "application/json", func(r *http.Request, body []byte) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
	})
	c := newTestClient(t, srv.URL+"/v1", 3)

	resp, err := c.Chat(context.Background(), provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/chat/completions" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer test-key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if !strings.HasPrefix(gotCT, "application/json") {
		t.Fatalf("Content-Type = %q", gotCT)
	}
	if gotBody["model"] != "gpt-test" {
		t.Fatalf("model = %v", gotBody["model"])
	}
	if gotBody["stream"] == true {
		t.Fatalf("non-streaming Chat sent stream=true")
	}

	if resp.Message.Role != domain.RoleAssistant || resp.Message.Content != "Hello from fixture!" {
		t.Fatalf("message = %+v", resp.Message)
	}
	if resp.FinishReason != domain.FinishStop {
		t.Fatalf("finish = %q", resp.FinishReason)
	}
	if resp.ProviderRequestID != "chatcmpl-basic" {
		t.Fatalf("request id = %q", resp.ProviderRequestID)
	}
	want := domain.Usage{PromptTokens: 12, CompletionTokens: 7, CachedTokens: 3, ReasoningTokens: 2, TotalTokens: 19}
	if resp.Usage != want {
		t.Fatalf("usage = %+v, want %+v", resp.Usage, want)
	}
}

func TestChatRequestMapsToolsAndMessages(t *testing.T) {
	var got map[string]any
	srv := fixtureServer(t, readFixture(t, "chat_basic.json"), "application/json", func(_ *http.Request, body []byte) {
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("decode request: %v", err)
		}
	})
	c := newTestClient(t, srv.URL, 1)
	temp := 0.2
	parallel := false
	_, err := c.Chat(context.Background(), provider.ChatRequest{
		Model: "gpt-test",
		Messages: []domain.Message{
			{Role: domain.RoleSystem, Content: "be terse"},
			{Role: domain.RoleUser, Content: "read a"},
			{Role: domain.RoleAssistant, ToolCalls: []domain.ToolCall{{ID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`)}}},
			{Role: domain.RoleTool, ToolCallID: "call_1", Name: "read_file", Content: `{"ok":true}`},
		},
		Tools: []domain.ToolSpec{{
			Name:        "read_file",
			Description: "read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
			Strict:      true,
		}},
		ToolChoice:        "required",
		Temperature:       &temp,
		MaxOutputTokens:   100,
		StopSequences:     []string{"END", "STOP"},
		ParallelToolCalls: &parallel,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	msgs, ok := got["messages"].([]any)
	if !ok || len(msgs) != 4 {
		t.Fatalf("messages = %#v", got["messages"])
	}
	assistant := msgs[2].(map[string]any)
	calls := assistant["tool_calls"].([]any)
	fn := calls[0].(map[string]any)["function"].(map[string]any)
	if fn["arguments"] != `{"path":"a"}` {
		t.Fatalf("assistant arguments = %#v, want JSON string", fn["arguments"])
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_1" || toolMsg["content"] != `{"ok":true}` {
		t.Fatalf("tool message = %#v", toolMsg)
	}

	tools := got["tools"].([]any)
	tool := tools[0].(map[string]any)
	if tool["type"] != "function" {
		t.Fatalf("tool type = %v", tool["type"])
	}
	toolFn := tool["function"].(map[string]any)
	if toolFn["name"] != "read_file" || toolFn["description"] != "read a file" {
		t.Fatalf("tool function = %#v", toolFn)
	}
	if _, ok := toolFn["parameters"].(map[string]any); !ok {
		t.Fatalf("parameters = %#v", toolFn["parameters"])
	}
	if got["tool_choice"] != "required" || got["temperature"] != 0.2 || got["max_tokens"] != float64(100) {
		t.Fatalf("request knobs = %#v", got)
	}
	if got["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls = %#v", got["parallel_tool_calls"])
	}
	stops, ok := got["stop"].([]any)
	if !ok || len(stops) != 2 || stops[0] != "END" || stops[1] != "STOP" {
		t.Fatalf("stop = %#v", got["stop"])
	}
}

func TestChatToolCallsAndUnknownFields(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "chat_tools.json"), "application/json", nil)
	c := newTestClient(t, srv.URL, 1)

	resp, err := c.Chat(context.Background(), provider.ChatRequest{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.FinishReason != domain.FinishToolCalls {
		t.Fatalf("finish = %q", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 2 || len(resp.Message.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v / message %+v", resp.ToolCalls, resp.Message.ToolCalls)
	}
	if resp.ToolCalls[0].ID != "call_a" || resp.ToolCalls[0].Name != "read_file" {
		t.Fatalf("call 0 = %+v", resp.ToolCalls[0])
	}
	if string(resp.ToolCalls[0].Arguments) != `{"path":"a.txt"}` {
		t.Fatalf("call 0 arguments = %s", resp.ToolCalls[0].Arguments)
	}
	if resp.ToolCalls[1].ID != "call_b" || string(resp.ToolCalls[1].Arguments) != `{"path":"."}` {
		t.Fatalf("call 1 = %+v", resp.ToolCalls[1])
	}
	if resp.Usage.PromptTokens != 20 || resp.Usage.CompletionTokens != 9 || resp.Usage.TotalTokens != 29 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestChatEstimatesUsageWhenMissing(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "chat_no_usage.json"), "application/json", nil)
	c := newTestClient(t, srv.URL, 1)

	resp, err := c.Chat(context.Background(), provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: strings.Repeat("x", 400)}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if !resp.Usage.Estimated {
		t.Fatalf("usage must be marked estimated: %+v", resp.Usage)
	}
	if resp.Usage.PromptTokens <= 0 || resp.Usage.CompletionTokens <= 0 {
		t.Fatalf("estimated usage = %+v", resp.Usage)
	}
	if resp.Usage.TotalTokens != resp.Usage.PromptTokens+resp.Usage.CompletionTokens {
		t.Fatalf("estimated total = %+v", resp.Usage)
	}
	if resp.FinishReason != domain.FinishLength {
		t.Fatalf("finish = %q", resp.FinishReason)
	}
}

func TestChatStreamText(t *testing.T) {
	var gotBody map[string]any
	srv := fixtureServer(t, readFixture(t, "text_stream.sse"), "text/event-stream", func(_ *http.Request, body []byte) {
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
	})
	c := newTestClient(t, srv.URL, 1)

	var (
		texts      []string
		usageCount int
		doneCount  int
	)
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{
		Model:    "gpt-test",
		Messages: []domain.Message{{Role: domain.RoleUser, Content: "hi"}},
	}, func(ev provider.StreamEvent) error {
		switch ev.Type {
		case provider.StreamTextDelta:
			if ev.TextDelta == "" {
				t.Error("empty text delta emitted")
			}
			texts = append(texts, ev.TextDelta)
		case provider.StreamUsage:
			usageCount++
			if ev.Usage == nil {
				t.Error("usage event without usage")
			}
		case provider.StreamDone:
			doneCount++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if gotBody["stream"] != true {
		t.Fatalf("stream request = %#v", gotBody["stream"])
	}
	so, ok := gotBody["stream_options"].(map[string]any)
	if !ok || so["include_usage"] != true {
		t.Fatalf("stream_options = %#v", gotBody["stream_options"])
	}
	if strings.Join(texts, "") != "Hello world" {
		t.Fatalf("text deltas = %#v", texts)
	}
	if usageCount != 1 || doneCount != 1 {
		t.Fatalf("usage events=%d done events=%d", usageCount, doneCount)
	}
	if resp.Message.Content != "Hello world" || resp.Message.Role != domain.RoleAssistant {
		t.Fatalf("message = %+v", resp.Message)
	}
	if resp.FinishReason != domain.FinishStop {
		t.Fatalf("finish = %q", resp.FinishReason)
	}
	if resp.Usage != (domain.Usage{PromptTokens: 10, CompletionTokens: 3, CachedTokens: 1, TotalTokens: 13}) {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if resp.ProviderRequestID != "chatcmpl-stream" {
		t.Fatalf("request id = %q", resp.ProviderRequestID)
	}
}

func TestChatStreamToolCalls(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "tool_stream.sse"), "text/event-stream", nil)
	c := newTestClient(t, srv.URL, 1)

	seenIndex := map[int]bool{}
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamToolCallDelta {
			if ev.ToolCallDelta == nil {
				t.Fatal("tool delta without payload")
			}
			seenIndex[ev.ToolCallDelta.Index] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.ToolCalls[0].ID != "call_a" || resp.ToolCalls[0].Name != "read_file" || string(resp.ToolCalls[0].Arguments) != `{"path":"a.txt"}` {
		t.Fatalf("call 0 = %+v", resp.ToolCalls[0])
	}
	if resp.ToolCalls[1].ID != "call_b" || resp.ToolCalls[1].Name != "list_dir" || string(resp.ToolCalls[1].Arguments) != `{"path":"."}` {
		t.Fatalf("call 1 = %+v", resp.ToolCalls[1])
	}
	if !seenIndex[0] || !seenIndex[1] {
		t.Fatalf("tool delta indexes = %v", seenIndex)
	}
	if resp.FinishReason != domain.FinishToolCalls {
		t.Fatalf("finish = %q", resp.FinishReason)
	}
	if !resp.Usage.Estimated || resp.Usage.PromptTokens <= 0 || resp.Usage.CompletionTokens <= 0 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if len(resp.Message.ToolCalls) != 2 {
		t.Fatalf("message tool calls = %+v", resp.Message.ToolCalls)
	}
}

func TestChatRetriesRateLimitWithRetryAfter(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n <= 3 {
			if n == 1 {
				w.Header().Set("Retry-After", "1")
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(readFixture(t, "error_429.json"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(readFixture(t, "chat_basic.json"))
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 4)
	var sleeps []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	resp, err := c.Chat(context.Background(), provider.ChatRequest{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("attempts = %d, want 4", attempts)
	}
	if len(sleeps) != 3 {
		t.Fatalf("sleeps = %v", sleeps)
	}
	if sleeps[0] != time.Second {
		t.Fatalf("Retry-After sleep = %v, want 1s", sleeps[0])
	}
	if sleeps[1] <= 0 || sleeps[2] <= sleeps[1] {
		t.Fatalf("exponential backoff not increasing: %v", sleeps)
	}
	if resp.Message.Content != "Hello from fixture!" {
		t.Fatalf("response = %+v", resp)
	}
}

func TestChatDoesNotRetryAuthOrContextErrors(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		fixture string
		kind    provider.ErrorKind
	}{
		{name: "auth", status: http.StatusUnauthorized, fixture: "error_401.json", kind: provider.ErrAuth},
		{name: "context", status: http.StatusBadRequest, fixture: "error_context.json", kind: provider.ErrContext},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&attempts, 1)
				w.Header().Set("x-request-id", "req-"+tc.name)
				w.WriteHeader(tc.status)
				_, _ = w.Write(readFixture(t, tc.fixture))
			}))
			t.Cleanup(srv.Close)

			c := newTestClient(t, srv.URL, 4)
			var sleeps int
			c.sleep = func(context.Context, time.Duration) error { sleeps++; return nil }
			_, err := c.Chat(context.Background(), provider.ChatRequest{Model: "gpt-test"})
			if err == nil {
				t.Fatal("expected error")
			}
			var perr *provider.Error
			if !errors.As(err, &perr) {
				t.Fatalf("error type = %T: %v", err, err)
			}
			if perr.Kind != tc.kind || perr.StatusCode != tc.status {
				t.Fatalf("error = %+v", perr)
			}
			if perr.RequestID != "req-"+tc.name {
				t.Fatalf("request id = %q", perr.RequestID)
			}
			if !strings.Contains(perr.Message, "Incorrect API key") && !strings.Contains(perr.Message, "maximum context length") {
				t.Fatalf("message = %q", perr.Message)
			}
			if attempts != 1 || sleeps != 0 {
				t.Fatalf("attempts=%d sleeps=%d, want 1/0", attempts, sleeps)
			}
		})
	}
}

func TestChatRetriesServerErrorsThenFails(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(readFixture(t, "error_500.json"))
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 2)
	_, err := c.Chat(context.Background(), provider.ChatRequest{Model: "gpt-test"})
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrServer {
		t.Fatalf("error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestChatStreamDoesNotRetryAfterFirstEvent(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"id\":\"partial\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Return without finish_reason or [DONE]: simulates a broken stream.
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 4)
	var texts []string
	_, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamTextDelta {
			texts = append(texts, ev.TextDelta)
		}
		return nil
	})
	if err == nil {
		t.Fatal("expected interrupted stream error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry after first event)", attempts)
	}
	if len(texts) != 1 || texts[0] != "partial" {
		t.Fatalf("texts = %v", texts)
	}
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrUnavailable {
		t.Fatalf("error = %v", err)
	}
}

func TestChatStreamRetriesBeforeFirstEvent(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(readFixture(t, "error_500.json"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(readFixture(t, "text_stream.sse"))
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 2)
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(provider.StreamEvent) error { return nil })
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if resp.Message.Content != "Hello world" {
		t.Fatalf("response = %+v", resp)
	}
}

func TestChatStreamYieldErrorAborts(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "text_stream.sse"), "text/event-stream", nil)
	c := newTestClient(t, srv.URL, 3)
	sentinel := errors.New("consumer stopped")
	_, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamTextDelta {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sentinel", err)
	}
}

func TestChatContentPartsAndAlternateUsage(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "chat_parts.json"), "application/json", nil)
	c := newTestClient(t, srv.URL, 1)

	resp, err := c.Chat(context.Background(), provider.ChatRequest{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "Hello parts" {
		t.Fatalf("content parts = %q", resp.Message.Content)
	}
	want := domain.Usage{PromptTokens: 5, CompletionTokens: 2, CachedTokens: 4, TotalTokens: 7}
	if resp.Usage != want {
		t.Fatalf("usage = %+v, want %+v", resp.Usage, want)
	}
}

func TestChatStreamMultilineSSEData(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "multiline_stream.sse"), "text/event-stream", nil)
	c := newTestClient(t, srv.URL, 1)

	var texts []string
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamTextDelta {
			texts = append(texts, ev.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if strings.Join(texts, "") != "multi" {
		t.Fatalf("texts = %v", texts)
	}
	if resp.Message.Content != "multi" || resp.FinishReason != domain.FinishStop {
		t.Fatalf("response = %+v", resp)
	}
	if !resp.Usage.Estimated {
		t.Fatalf("expected estimated usage: %+v", resp.Usage)
	}
}

func TestChatStreamUsageYieldErrorNotRetried(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"u\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 4)
	sentinel := errors.New("consumer stopped on usage")
	_, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "gpt-test"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamUsage {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sentinel", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (consumer error must not retry)", attempts)
	}
}

func TestParseRetryAfterHTTPDate(t *testing.T) {
	fixed := time.Date(2026, 12, 12, 1, 40, 0, 0, time.UTC)
	c := &Client{now: func() time.Time { return fixed }}
	got := c.parseRetryAfter("Sat, 12 Dec 2026 01:40:05 GMT")
	if got != 5*time.Second {
		t.Fatalf("parseRetryAfter date = %v, want 5s", got)
	}
	if got := c.parseRetryAfter("7"); got != 7*time.Second {
		t.Fatalf("parseRetryAfter seconds = %v, want 7s", got)
	}
	if got := c.parseRetryAfter("bogus"); got != 0 {
		t.Fatalf("parseRetryAfter bogus = %v, want 0", got)
	}
}

func TestChatContextCancelledNotRetried(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, 4)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Chat(ctx, provider.ChatRequest{Model: "gpt-test"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if attempts != 0 {
		t.Fatalf("attempts = %d, want 0", attempts)
	}
}

func TestFinishReasonNormalization(t *testing.T) {
	cases := map[string]domain.FinishReason{
		"stop":           domain.FinishStop,
		"length":         domain.FinishLength,
		"tool_calls":     domain.FinishToolCalls,
		"function_call":  domain.FinishToolCalls,
		"content_filter": domain.FinishContentFilter,
		"":               domain.FinishStop,
		"weird":          domain.FinishStop,
	}
	for in, want := range cases {
		if got := normalizeFinishReason(in); got != want {
			t.Fatalf("normalizeFinishReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEndpointHandlesFullPath(t *testing.T) {
	c, err := New(Config{BaseURL: "https://example.com/v1/chat/completions"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.endpoint() != "https://example.com/v1/chat/completions" {
		t.Fatalf("endpoint = %q", c.endpoint())
	}
}

func TestErrorDoesNotLeakAPIKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key sk-secret-value","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(srv.Close)

	c, err := New(Config{BaseURL: srv.URL, APIKey: "sk-secret-value", MaxRetries: 0})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	_, err = c.Chat(context.Background(), provider.ChatRequest{Model: "m"})
	if err == nil {
		t.Fatal("expected error")
	}
	var perr *provider.Error
	if !errors.As(err, &perr) {
		t.Fatalf("error = %T", err)
	}
	if strings.Contains(perr.Message, "sk-secret-value") {
		t.Fatalf("error message leaks API key: %q", perr.Message)
	}
}
