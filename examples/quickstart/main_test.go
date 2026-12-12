package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecodeAPIError(t *testing.T) {
	body := []byte(`{"error":{"code":"session_not_found","message":"session not found","retryable":false}}`)
	err := decodeAPIError(http.StatusNotFound, body)
	if err.Code != "session_not_found" || err.StatusCode != http.StatusNotFound {
		t.Fatalf("decode = %+v", err)
	}
	if err.Retryable {
		t.Fatal("retryable = true, want false")
	}

	fallback := decodeAPIError(http.StatusBadGateway, []byte("upstream down"))
	if fallback.Code != "http_502" || fallback.Message != "upstream down" {
		t.Fatalf("fallback = %+v", fallback)
	}
}

func TestShouldRetry(t *testing.T) {
	cases := []struct {
		status int
		err    *apiError
		want   bool
	}{
		{http.StatusServiceUnavailable, &apiError{Retryable: true}, true},
		{http.StatusTooManyRequests, nil, true},
		{http.StatusBadGateway, nil, true},
		{http.StatusInternalServerError, &apiError{Retryable: false}, false},
		{http.StatusBadRequest, nil, false},
	}
	for _, tc := range cases {
		if got := shouldRetry(tc.status, tc.err); got != tc.want {
			t.Errorf("shouldRetry(%d) = %t, want %t", tc.status, got, tc.want)
		}
	}
}

func TestDoJSONRetriesWithSameIdempotencyKey(t *testing.T) {
	var (
		calls int32
		mu    sync.Mutex
		keys  []string
		auths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"unavailable","message":"busy","retryable":true}}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"ses_1"}`)
	}))
	defer srv.Close()

	c := &client{
		base:       srv.URL,
		token:      "secret",
		http:       srv.Client(),
		maxRetries: 1,
		backoff:    time.Millisecond,
		out:        io.Discard,
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.doJSON(context.Background(), http.MethodPost, "/v1/sessions",
		map[string]string{"provider": "openai"}, &out, "key-1")
	if err != nil {
		t.Fatalf("doJSON: %v", err)
	}
	if out.ID != "ses_1" {
		t.Fatalf("id = %q", out.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] != "key-1" || keys[1] != "key-1" {
		t.Fatalf("idempotency keys = %v", keys)
	}
	for _, auth := range auths {
		if auth != "Bearer secret" {
			t.Fatalf("authorization = %q", auth)
		}
	}
}

func TestDoJSONDoesNotRetryNonIdempotentPost(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"unavailable","message":"busy","retryable":true}}`)
	}))
	defer srv.Close()

	c := &client{
		base:       srv.URL,
		token:      "secret",
		http:       srv.Client(),
		maxRetries: 3,
		backoff:    time.Millisecond,
		out:        io.Discard,
	}
	err := c.doJSON(context.Background(), http.MethodPost, "/v1/sessions", map[string]string{"x": "y"}, nil, "")
	var apiErr *apiError
	if err == nil || !asAPIError(err, &apiErr) || apiErr.Code != "unavailable" {
		t.Fatalf("err = %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func asAPIError(err error, target **apiError) bool {
	ae, ok := err.(*apiError)
	if ok {
		*target = ae
	}
	return ok
}

func TestConsumeEvents(t *testing.T) {
	stream := strings.Join([]string{
		": keepalive",
		"",
		"event: turn.started",
		`data: {"turn_id":"t1","status":"running"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"t1","text":"hel"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"other","text":"ignore"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"t1","text":"lo"}`,
		"",
		"event: tool.finished",
		`data: {"turn_id":"t1","name":"write_file","status":"succeeded"}`,
		"",
		"event: turn.finished",
		`data: {"turn_id":"t1","status":"completed","finish_reason":"stop","error_code":""}`,
		"",
	}, "\n") + "\n"

	var out strings.Builder
	res, err := consumeEvents(context.Background(), strings.NewReader(stream), "t1", &out)
	if err != nil {
		t.Fatalf("consumeEvents: %v", err)
	}
	if res.Text != "hello" || res.Status != "completed" || res.FinishReason != "stop" {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(out.String(), "[tool.finished]") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestConsumeEventsEndsEarly(t *testing.T) {
	stream := "event: message.delta\ndata: {\"turn_id\":\"t1\",\"text\":\"partial\"}\n\n"
	_, err := consumeEvents(context.Background(), strings.NewReader(stream), "t1", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "before turn") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AGENT_RUNTIME_TOKEN", "")
	t.Setenv("AGENT_RUNTIME_DATA_DIR", "")

	dir := filepath.Join(home, ".agent-runtime")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api-token"), []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := resolveToken("")
	if err != nil {
		t.Fatalf("resolveToken: %v", err)
	}
	if token != "file-token" {
		t.Fatalf("token = %q", token)
	}
	if token, _ := resolveToken("flag-token"); token != "flag-token" {
		t.Fatalf("flag token = %q", token)
	}
	t.Setenv("AGENT_RUNTIME_TOKEN", "env-token")
	if token, _ := resolveToken(""); token != "env-token" {
		t.Fatalf("env token = %q", token)
	}
}
