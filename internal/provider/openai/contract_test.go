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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type timeoutTransportError struct{}

func (timeoutTransportError) Error() string { return "simulated i/o timeout" }
func (timeoutTransportError) Timeout() bool { return true }

func contractClient(t *testing.T, base string, transport http.RoundTripper, retries int) *Client {
	t.Helper()
	hc := &http.Client{Transport: transport}
	c, err := New(Config{BaseURL: base, APIKey: "test-key", HTTPClient: hc, MaxRetries: retries})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.jitter = func(time.Duration) time.Duration { return 0 }
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

// TestContractNewConfigTable pins input -> (client, error) for constructor
// validation. MaxRetries 0 selects the production default; negative fails.
func TestContractNewConfigTable(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		retries int
		wantErr bool
	}{
		{name: "empty", base: "", wantErr: true},
		{name: "whitespace", base: "   ", wantErr: true},
		{name: "bad parse", base: "://bad", wantErr: true},
		{name: "unsupported scheme", base: "ftp://example.com/v1", wantErr: true},
		{name: "missing host", base: "http:///v1", wantErr: true},
		{name: "negative retries", base: "https://example.com/v1", retries: -1, wantErr: true},
		{name: "default retries", base: "https://example.com/v1", retries: 0},
		{name: "explicit retries", base: "https://example.com/v1/", retries: 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(Config{BaseURL: tc.base, MaxRetries: tc.retries})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("New(%q) succeeded, want error", tc.base)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%q): %v", tc.base, err)
			}
			if tc.retries <= 0 && c.maxRetries != defaultMaxRetries {
				t.Fatalf("default retries = %d, want %d", c.maxRetries, defaultMaxRetries)
			}
			if tc.retries > 0 && c.maxRetries != tc.retries {
				t.Fatalf("retries = %d, want %d", c.maxRetries, tc.retries)
			}
		})
	}
}

// TestContractStatusClassificationTable pins HTTP status + message -> ErrorKind.
func TestContractStatusClassificationTable(t *testing.T) {
	c := &Client{}
	cases := []struct {
		name    string
		status  int
		message string
		want    provider.ErrorKind
	}{
		{name: "401 auth", status: 401, want: provider.ErrAuth},
		{name: "403 auth", status: 403, want: provider.ErrAuth},
		{name: "408 timeout", status: 408, want: provider.ErrTimeout},
		{name: "429 rate limit", status: 429, want: provider.ErrRateLimit},
		{name: "400 bad request", status: 400, message: "unknown field", want: provider.ErrBadRequest},
		{name: "422 bad request", status: 422, message: "invalid schema", want: provider.ErrBadRequest},
		{name: "400 context length", status: 400, message: "maximum context length is 8192", want: provider.ErrContext},
		{name: "400 too many tokens", status: 400, message: "too many tokens", want: provider.ErrContext},
		{name: "500 server", status: 500, want: provider.ErrServer},
		{name: "503 server", status: 503, message: "overloaded", want: provider.ErrServer},
		{name: "429 wins over context text", status: 429, message: "maximum context length", want: provider.ErrRateLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"error":{"message":` + jsonString(tc.message) + `}}`)
			err := c.statusError(tc.status, "req-1", "", body)
			var perr *provider.Error
			if !errors.As(err, &perr) {
				t.Fatalf("error type = %T", err)
			}
			if perr.Kind != tc.want {
				t.Fatalf("kind = %q, want %q", perr.Kind, tc.want)
			}
			if perr.StatusCode != tc.status || perr.RequestID != "req-1" {
				t.Fatalf("error = %+v", perr)
			}
		})
	}
}

// TestContractStatusErrorBodyFallbacks pins message extraction when the body is
// not a recognizable JSON envelope.
func TestContractStatusErrorBodyFallbacks(t *testing.T) {
	c := &Client{}
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "plain text", raw: "upstream exploded", want: "upstream exploded"},
		{name: "trimmed", raw: "  line one\nline two  ", want: "line one\nline two"},
		{name: "empty uses status text", raw: "", want: http.StatusText(http.StatusBadGateway)},
		{name: "flat message", raw: `{"message":"flat failure"}`, want: "flat failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := c.statusError(http.StatusBadGateway, "", "", []byte(tc.raw))
			var perr *provider.Error
			if !errors.As(err, &perr) {
				t.Fatalf("error type = %T", err)
			}
			if perr.Message != tc.want {
				t.Fatalf("message = %q, want %q", perr.Message, tc.want)
			}
		})
	}
}

// TestContractRetryPolicyTable pins which error kinds may be retried.
func TestContractRetryPolicyTable(t *testing.T) {
	cases := []struct {
		kind provider.ErrorKind
		want bool
	}{
		{provider.ErrRateLimit, true},
		{provider.ErrServer, true},
		{provider.ErrTimeout, true},
		{provider.ErrUnavailable, true},
		{provider.ErrAuth, false},
		{provider.ErrBadRequest, false},
		{provider.ErrContext, false},
	}
	for _, tc := range cases {
		err := &provider.Error{Kind: tc.kind}
		if got := retryable(err); got != tc.want {
			t.Fatalf("retryable(%q) = %v, want %v", tc.kind, got, tc.want)
		}
	}
	if retryable(errors.New("plain")) {
		t.Fatal("plain errors must not be retryable")
	}
	if got := retryAfter(&provider.Error{Kind: provider.ErrRateLimit, RetryAfter: 3 * time.Second}); got != 3*time.Second {
		t.Fatalf("retryAfter = %v", got)
	}
	if got := retryAfter(errors.New("plain")); got != 0 {
		t.Fatalf("retryAfter plain = %v, want 0", got)
	}
}

// TestContractChatInvalidResponseBody covers a 2xx response that is not valid
// JSON: it must normalize to ErrServer instead of leaking a decoder error.
func TestContractChatInvalidResponseBody(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices": [`)
	}))
	t.Cleanup(srv.Close)

	c := contractClient(t, srv.URL, http.DefaultTransport, 1)
	_, err := c.Chat(context.Background(), provider.ChatRequest{Model: "m"})
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrServer {
		t.Fatalf("error = %v, want ErrServer", err)
	}
	if !strings.Contains(perr.Message, "invalid response body") {
		t.Fatalf("message = %q", perr.Message)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2 (retryable server error)", attempts)
	}
}

// TestContractChatTransportErrors pins transport error normalization.
func TestContractChatTransportErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want provider.ErrorKind
	}{
		{name: "timeout", err: timeoutTransportError{}, want: provider.ErrTimeout},
		{name: "unavailable", err: errors.New("connection refused"), want: provider.ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := contractClient(t, "http://transport.test/v1", roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, tc.err
			}), 1)
			_, err := c.Chat(context.Background(), provider.ChatRequest{Model: "m"})
			var perr *provider.Error
			if !errors.As(err, &perr) || perr.Kind != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("error must wrap transport cause: %v", err)
			}
		})
	}
}

// TestContractChatStreamNilYield ensures a nil consumer is replaced by a no-op
// sink and the stream still completes.
func TestContractChatStreamNilYield(t *testing.T) {
	srv := fixtureServer(t, readFixture(t, "text_stream.sse"), "text/event-stream", nil)
	c := newTestClient(t, srv.URL, 1)
	resp, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("ChatStream(nil yield): %v", err)
	}
	if resp.Message.Content != "Hello world" {
		t.Fatalf("response = %+v", resp)
	}
}

// TestContractChatStreamInvalidPayload covers malformed SSE data.
func TestContractChatStreamInvalidPayload(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {not-json}\n\n")
	}))
	t.Cleanup(srv.Close)

	c := contractClient(t, srv.URL, http.DefaultTransport, 1)
	_, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, func(provider.StreamEvent) error { return nil })
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrUnavailable {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
	if !strings.Contains(perr.Message, "invalid SSE payload") {
		t.Fatalf("message = %q", perr.Message)
	}
}

// TestContractChatStreamEndsBeforeCompletion covers an empty 200 stream.
func TestContractChatStreamEndsBeforeCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(srv.Close)

	c := contractClient(t, srv.URL, http.DefaultTransport, 1)
	_, err := c.ChatStream(context.Background(), provider.ChatRequest{Model: "m"}, func(provider.StreamEvent) error { return nil })
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Kind != provider.ErrUnavailable {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
	if !strings.Contains(perr.Message, "ended before completion") {
		t.Fatalf("message = %q", perr.Message)
	}
}

// TestContractAppendFragment pins the streaming identity-fragment rule.
func TestContractAppendFragment(t *testing.T) {
	cases := []struct{ dst, frag, want string }{
		{"", "call_", "call_"},
		{"call_", "", "call_"},
		{"call_1", "call_1", "call_1"},
		{"call_", "1", "call_1"},
		{"call_1", "1", "call_1"},
		{"ab", "cd", "abcd"},
	}
	for _, tc := range cases {
		if got := appendFragment(tc.dst, tc.frag); got != tc.want {
			t.Fatalf("appendFragment(%q,%q) = %q, want %q", tc.dst, tc.frag, got, tc.want)
		}
	}
}

// TestContractParseRetryAfterBoundaries pins non-positive and malformed values.
func TestContractParseRetryAfterBoundaries(t *testing.T) {
	c := &Client{now: time.Now}
	for _, v := range []string{"", "0", "-5", "bogus", "  "} {
		if got := c.parseRetryAfter(v); got != 0 {
			t.Fatalf("parseRetryAfter(%q) = %v, want 0", v, got)
		}
	}
}

// TestContractNormalizeFinishReason ensures unknown provider reasons collapse to
// a safe default rather than leaking raw strings to callers.
func TestContractNormalizeFinishReason(t *testing.T) {
	reason := "vendor_specific"
	resp := responseFromWire(chatResponseWire{
		Choices: []chatChoiceWire{{
			FinishReason: &reason,
			Message:      chatMessageWire{Content: flexibleContent{Text: "ok", Present: true}},
		}},
	})
	if resp.FinishReason != domain.FinishStop {
		t.Fatalf("finish = %q, want stop", resp.FinishReason)
	}
}

func jsonString(s string) string {
	b := strings.Builder{}
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
