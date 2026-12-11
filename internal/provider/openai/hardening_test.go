package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
)

func TestNewAppliesTimeoutAndBackoffPolicy(t *testing.T) {
	c, err := New(Config{
		BaseURL:     "https://example.test/v1",
		Timeout:     3 * time.Second,
		BackoffBase: 10 * time.Millisecond,
		BackoffMax:  40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.httpClient.Timeout != 3*time.Second {
		t.Fatalf("http timeout = %v, want 3s", c.httpClient.Timeout)
	}
	if c.backoffMin != 10*time.Millisecond || c.backoffMax != 40*time.Millisecond {
		t.Fatalf("backoff = %v/%v, want 10ms/40ms", c.backoffMin, c.backoffMax)
	}
	c.jitter = func(time.Duration) time.Duration { return 0 }
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond}
	for i, w := range want {
		if got := c.retryDelay(i, 0); got != w {
			t.Fatalf("retryDelay(%d) = %v, want %v", i, got, w)
		}
	}
	if got := c.retryDelay(0, 2*time.Second); got != 2*time.Second {
		t.Fatalf("Retry-After delay = %v, want 2s", got)
	}

	defaults, err := New(Config{BaseURL: "https://example.test/v1"})
	if err != nil {
		t.Fatalf("New defaults: %v", err)
	}
	if defaults.httpClient.Timeout != defaultHTTPTimeout {
		t.Fatalf("default http timeout = %v, want %v", defaults.httpClient.Timeout, defaultHTTPTimeout)
	}
	if defaults.maxRetries != defaultMaxRetries {
		t.Fatalf("default retries = %d, want %d", defaults.maxRetries, defaultMaxRetries)
	}
	if defaults.backoffMin != backoffBase || defaults.backoffMax != maxBackoff {
		t.Fatalf("default backoff = %v/%v", defaults.backoffMin, defaults.backoffMax)
	}
}

func TestNewDisableRetriesAllowsZero(t *testing.T) {
	c, err := New(Config{BaseURL: "https://example.test/v1", MaxRetries: 0, DisableRetries: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.maxRetries != 0 {
		t.Fatalf("maxRetries = %d, want 0", c.maxRetries)
	}
}

func TestNewRejectsInvalidPolicy(t *testing.T) {
	cases := []Config{
		{BaseURL: "https://example.test/v1", Timeout: -time.Second},
		{BaseURL: "https://example.test/v1", BackoffBase: -time.Second},
		{BaseURL: "https://example.test/v1", BackoffBase: 2 * time.Second, BackoffMax: time.Second},
		{BaseURL: "https://example.test/v1", MaxRetries: -1},
	}
	for _, cfg := range cases {
		if _, err := New(cfg); err == nil {
			t.Fatalf("New(%+v) succeeded, want error", cfg)
		}
	}
}

func TestSleepContextZeroDelay(t *testing.T) {
	if err := sleepContext(context.Background(), 0); err != nil {
		t.Fatalf("zero delay with live ctx = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("zero delay with cancelled ctx = %v, want context.Canceled", err)
	}
}

func TestChatStreamApplicationJSONFailsClearly(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"error":{"message":"proxy misconfigured"}}`)
	}))
	t.Cleanup(srv.Close)

	c, err := New(Config{BaseURL: srv.URL, DisableRetries: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, func(provider.StreamEvent) error { return nil })
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrServer {
		t.Fatalf("error = %v, want ErrServer", err)
	}
	if !strings.Contains(perr.Message, "application/json") {
		t.Fatalf("message = %q, want application/json hint", perr.Message)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestChatStreamEmbeddedErrorPayload(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"rate limit exceeded\",\"type\":\"rate_limit_error\"}}\n\n")
	}))
	t.Cleanup(srv.Close)

	c, err := New(Config{BaseURL: srv.URL, DisableRetries: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, func(provider.StreamEvent) error { return nil })
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrRateLimit {
		t.Fatalf("error = %v, want ErrRateLimit", err)
	}
	if !strings.Contains(perr.Message, "rate limit") {
		t.Fatalf("message = %q", perr.Message)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (retries disabled)", attempts)
	}
}

func TestChatStreamAcceptsFinalEventWithoutBlankLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"x","choices":[{"index":0,"delta":{"content":"tail"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	c, err := New(Config{BaseURL: srv.URL, DisableRetries: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var text strings.Builder
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, func(ev provider.StreamEvent) error {
		if ev.Type == provider.StreamTextDelta {
			text.WriteString(ev.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if text.String() != "tail" || resp.Message.Content != "tail" {
		t.Fatalf("content = %q / %q, want tail", text.String(), resp.Message.Content)
	}
	if resp.FinishReason != domain.FinishStop {
		t.Fatalf("finish = %q, want stop", resp.FinishReason)
	}
}
