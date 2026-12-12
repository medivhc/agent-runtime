package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadSSE(t *testing.T) {
	stream := strings.Join([]string{
		": keepalive",
		"",
		"event: turn.started",
		`data: {"turn_id":"t1","status":"running"}`,
		"",
		"event: message.delta",
		"data: line one",
		"data: line two",
		"",
		"retry: 1000",
		"",
	}, "\r\n")

	var events []sseEvent
	err := readSSE(strings.NewReader(stream), func(event sseEvent) (bool, error) {
		events = append(events, event)
		return false, nil
	})
	if err != nil {
		t.Fatalf("readSSE: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v, want 2", events)
	}
	if events[0].Name != "turn.started" || events[0].Data != `{"turn_id":"t1","status":"running"}` {
		t.Fatalf("event[0] = %+v", events[0])
	}
	if events[1].Name != "message.delta" || events[1].Data != "line one\nline two" {
		t.Fatalf("event[1] = %+v", events[1])
	}
}

func TestReadSSEStops(t *testing.T) {
	calls := 0
	err := readSSE(strings.NewReader("data: first\n\ndata: second\n\n"), func(sseEvent) (bool, error) {
		calls++
		return true, nil
	})
	if err != nil {
		t.Fatalf("readSSE: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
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
		"event: tool.started",
		`data: {"turn_id":"t1","tool_call_id":"call_1","name":"write_file"}`,
		"",
		"event: tool.finished",
		`data: {"turn_id":"t1","tool_call_id":"call_1","name":"write_file","status":"succeeded"}`,
		"",
		"event: turn.finished",
		`data: {"turn_id":"t1","status":"completed","finish_reason":"stop","error_code":""}`,
		"",
	}, "\n") + "\n"

	var out strings.Builder
	result, err := consumeEvents(context.Background(), strings.NewReader(stream), "t1", &out)
	if err != nil {
		t.Fatalf("consumeEvents: %v", err)
	}
	if result.Text != "hello" || result.Status != "completed" || result.FinishReason != "stop" {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(out.String(), "[tool.finished] write_file succeeded") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestConsumeEventsEndsEarly(t *testing.T) {
	stream := "event: message.delta\ndata: {\"turn_id\":\"t1\",\"text\":\"partial\"}\n\n"
	_, err := consumeEvents(context.Background(), strings.NewReader(stream), "t1", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "before turn finished") {
		t.Fatalf("err = %v", err)
	}
}

func TestDecodeAPIError(t *testing.T) {
	err := decodeAPIError(http.StatusNotFound, []byte(
		`{"error":{"code":"session_not_found","message":"session not found","retryable":false}}`))
	if err.Code != "session_not_found" || err.StatusCode != http.StatusNotFound || err.Retryable {
		t.Fatalf("decode = %+v", err)
	}

	fallback := decodeAPIError(http.StatusBadGateway, []byte("upstream down"))
	if fallback.Code != "http_502" || fallback.Message != "upstream down" {
		t.Fatalf("fallback = %+v", fallback)
	}
}

func TestDoJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path == "/v1/missing" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"missing","retryable":false}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer srv.Close()

	c := &client{base: srv.URL, token: "secret", http: srv.Client()}
	var out struct {
		Status string `json:"status"`
	}
	if err := c.doJSON(context.Background(), http.MethodGet, "/v1/healthz", nil, &out); err != nil {
		t.Fatalf("doJSON: %v", err)
	}
	if out.Status != "ok" {
		t.Fatalf("status = %q", out.Status)
	}

	err := c.doJSON(context.Background(), http.MethodGet, "/v1/missing", nil, nil)
	apiErr, ok := err.(*apiError)
	if !ok || apiErr.Code != "not_found" || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %#v", err)
	}
}
