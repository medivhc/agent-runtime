package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadStreamDrops(t *testing.T) {
	stream := strings.Join([]string{
		"event: turn.started",
		`data: {"turn_id":"t1","status":"running"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"t1","text":"never read"}`,
		"",
	}, "\n") + "\n"

	result, dropped, err := readStream(context.Background(), strings.NewReader(stream), "t1", 1, io.Discard)
	if err != nil {
		t.Fatalf("readStream: %v", err)
	}
	if !dropped {
		t.Fatal("dropped = false, want true")
	}
	if result.Text != "" || result.Status != "" {
		t.Fatalf("result = %+v, want empty (drop after first event)", result)
	}
}

func TestReadStreamCompletes(t *testing.T) {
	stream := strings.Join([]string{
		"event: message.delta",
		`data: {"turn_id":"t1","text":"hel"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"other","text":"ignore"}`,
		"",
		"event: message.delta",
		`data: {"turn_id":"t1","text":"lo"}`,
		"",
		"event: turn.finished",
		`data: {"turn_id":"t1","status":"completed","finish_reason":"stop","error_code":""}`,
		"",
	}, "\n") + "\n"

	var out strings.Builder
	result, dropped, err := readStream(context.Background(), strings.NewReader(stream), "t1", 0, &out)
	if err != nil {
		t.Fatalf("readStream: %v", err)
	}
	if dropped {
		t.Fatal("dropped = true, want false")
	}
	if result.Text != "hello" || result.Status != "completed" || result.FinishReason != "stop" {
		t.Fatalf("result = %+v", result)
	}
}

func TestReadStreamEndsEarly(t *testing.T) {
	stream := "event: message.delta\ndata: {\"turn_id\":\"t1\",\"text\":\"partial\"}\n\n"
	_, _, err := readStream(context.Background(), strings.NewReader(stream), "t1", 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "before turn finished") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckpointRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "resume.json")
	want := &checkpoint{SessionID: "ses_1", TurnID: "turn_1", AfterSeq: 7}
	if err := saveCheckpoint(path, want); err != nil {
		t.Fatalf("saveCheckpoint: %v", err)
	}
	got, err := loadCheckpoint(path)
	if err != nil {
		t.Fatalf("loadCheckpoint: %v", err)
	}
	if got.SessionID != want.SessionID || got.TurnID != want.TurnID || got.AfterSeq != want.AfterSeq {
		t.Fatalf("got = %+v, want %+v", got, want)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("UpdatedAt is zero")
	}
}

func TestCollectMessagesAdvancesCheckpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path != "/v1/sessions/ses_1/messages" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("after_seq") != "1" {
			t.Errorf("after_seq = %q", r.URL.Query().Get("after_seq"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"messages":[
			{"seq":2,"role":"assistant","content":"done"},
			{"seq":3,"role":"tool","tool_call_id":"call_1","content":"{\"ok\":true}"}
		]}`)
	}))
	defer srv.Close()

	c := &client{base: srv.URL, token: "secret", http: srv.Client()}
	cp := &checkpoint{SessionID: "ses_1", TurnID: "turn_1", AfterSeq: 1}

	var out strings.Builder
	n, err := collectMessages(context.Background(), c, cp, &out)
	if err != nil {
		t.Fatalf("collectMessages: %v", err)
	}
	if n != 2 || cp.AfterSeq != 3 {
		t.Fatalf("n=%d after_seq=%d, want 2 and 3", n, cp.AfterSeq)
	}
	if !strings.Contains(out.String(), "done") || !strings.Contains(out.String(), "call_1") {
		t.Fatalf("output = %q", out.String())
	}
}
