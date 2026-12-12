package api_test

// P19 GA hardening load regressions: concurrent idempotent writes, concurrent
// cancellation, and SSE reconnect while a turn is still streaming.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestGAIdempotencyMixedBodiesUnderLoad reuses one key with distinct bodies
// across many concurrent callers. Exactly one caller may win; every other
// caller must get a stable 409 and the first side effect must happen once.
func TestGAIdempotencyMixedBodiesUnderLoad(t *testing.T) {
	env := newContractEnv(t)
	const callers = 32
	key := fmt.Sprintf("ga-mixed-%d", time.Now().UnixNano())
	prefix := "ga-mixed-title-"

	bodies := make([][]byte, callers)
	for i := range bodies {
		bodies[i], _ = json.Marshal(map[string]any{
			"title":     fmt.Sprintf("%s%d", prefix, i),
			"provider":  "openai",
			"model":     "gpt-contract",
			"workspace": t.TempDir(),
		})
	}

	type result struct {
		status int
		body   []byte
		err    error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		go func(body []byte) {
			<-start
			req, err := http.NewRequest(http.MethodPost, env.baseURL+"/v1/sessions", bytes.NewReader(body))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+env.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, err := env.client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			results <- result{status: resp.StatusCode, body: data, err: readErr}
		}(bodies[i])
	}
	close(start)

	created, conflicts := 0, 0
	for i := 0; i < callers; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("request: %v", res.err)
		}
		switch res.status {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
			if !strings.Contains(string(res.body), "idempotency_conflict") {
				t.Fatalf("409 body = %s, want idempotency_conflict", res.body)
			}
		default:
			t.Fatalf("status = %d, want 201 or 409; body=%s", res.status, res.body)
		}
	}
	if created != 1 || conflicts != callers-1 {
		t.Fatalf("statuses = %d created / %d conflicts, want 1 / %d", created, conflicts, callers-1)
	}

	status, _, body := env.request(http.MethodGet, "/v1/sessions?limit=200", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list sessions: status = %d body=%s", status, body)
	}
	var listed struct {
		Sessions []struct {
			Title string `json:"title"`
		} `json:"sessions"`
	}
	decodeJSON(t, body, &listed)
	matches := 0
	for _, s := range listed.Sessions {
		if strings.HasPrefix(s.Title, prefix) {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("sessions with title prefix %q = %d, want exactly 1", prefix, matches)
	}
}

// TestGAIdempotentTurnSubmitMixedBodiesUnderLoad is the same-key/different-body
// guard for POST /turns: one turn is enqueued, everyone else gets 409.
func TestGAIdempotentTurnSubmitMixedBodiesUnderLoad(t *testing.T) {
	env := newContractEnv(t)
	s := env.createSession(t)
	const callers = 16
	key := fmt.Sprintf("ga-turn-mixed-%d", time.Now().UnixNano())

	type result struct {
		status int
		body   []byte
		err    error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		go func(i int) {
			<-start
			payload, _ := json.Marshal(map[string]any{"input": fmt.Sprintf("input-%d", i)})
			req, err := http.NewRequest(http.MethodPost, env.baseURL+"/v1/sessions/"+s.ID+"/turns", bytes.NewReader(payload))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+env.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, err := env.client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			results <- result{status: resp.StatusCode, body: data, err: readErr}
		}(i)
	}
	close(start)

	accepted, conflicts := 0, 0
	for i := 0; i < callers; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("request: %v", res.err)
		}
		switch res.status {
		case http.StatusAccepted:
			accepted++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("status = %d, want 202 or 409; body=%s", res.status, res.body)
		}
	}
	if accepted != 1 || conflicts != callers-1 {
		t.Fatalf("statuses = %d accepted / %d conflicts, want 1 / %d", accepted, conflicts, callers-1)
	}

	status, _, body := env.request(http.MethodGet, "/v1/sessions/"+s.ID+"/turns", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list turns: status = %d body=%s", status, body)
	}
	var listed struct {
		Turns []map[string]any `json:"turns"`
	}
	decodeJSON(t, body, &listed)
	if len(listed.Turns) != 1 {
		t.Fatalf("turns = %d, want exactly 1", len(listed.Turns))
	}
}

// TestGACancelUnderLoad cancels many sessions concurrently while their turns
// are running or queued. Every turn must reach a terminal state and every
// worker/cancel call must return promptly.
func TestGACancelUnderLoad(t *testing.T) {
	prov := newRecordingProvider("partial ")
	prov.blockUntilCancel = true
	env := newStreamContractEnv(t, prov)

	const (
		sessions        = 10
		turnsPerSession = 4
	)
	ids := make([]string, sessions)
	for i := range ids {
		ids[i] = env.createSession(t).ID
	}
	for i, id := range ids {
		for j := 0; j < turnsPerSession; j++ {
			status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+id+"/turns",
				map[string]any{"input": fmt.Sprintf("load-%d-%d", i, j)}, nil)
			if status != http.StatusAccepted {
				t.Fatalf("submit %s/%d: status = %d body=%s", id, j, status, body)
			}
		}
	}
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start; turns never reached the worker")
	}

	type cancelResult struct {
		id      string
		n       int
		elapsed time.Duration
		err     string
	}
	results := make(chan cancelResult, sessions)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			begin := time.Now()
			status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+id+"/cancel",
				map[string]any{"reason": "load"}, nil)
			elapsed := time.Since(begin)
			if status != http.StatusOK {
				results <- cancelResult{id: id, elapsed: elapsed, err: fmt.Sprintf("status=%d body=%s", status, body)}
				return
			}
			var res struct {
				Cancelled int `json:"cancelled_turns"`
			}
			if err := json.Unmarshal(body, &res); err != nil {
				results <- cancelResult{id: id, elapsed: elapsed, err: err.Error()}
				return
			}
			results <- cancelResult{id: id, n: res.Cancelled, elapsed: elapsed}
		}(id)
	}
	close(start)
	wg.Wait()
	close(results)

	for res := range results {
		if res.err != "" {
			t.Errorf("cancel %s: %s", res.id, res.err)
			continue
		}
		if res.n != turnsPerSession {
			t.Errorf("cancel %s: cancelled_turns = %d, want %d", res.id, res.n, turnsPerSession)
		}
		if res.elapsed > 4*time.Second {
			t.Errorf("cancel %s took %s; a missed running turn must not wait for the 5s finish timeout", res.id, res.elapsed)
		}
	}

	for _, id := range ids {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/"+id+"/turns", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("list turns %s: status = %d body=%s", id, status, body)
		}
		var listed struct {
			Turns []struct {
				Status string `json:"status"`
			} `json:"turns"`
		}
		decodeJSON(t, body, &listed)
		if len(listed.Turns) != turnsPerSession {
			t.Fatalf("session %s turns = %d, want %d", id, len(listed.Turns), turnsPerSession)
		}
		for _, turn := range listed.Turns {
			if turn.Status != "cancelled" {
				t.Fatalf("session %s has turn status %q after cancel", id, turn.Status)
			}
		}
		if got := env.getSession(t, id); got.Status != "idle" {
			t.Fatalf("session %s status = %q after cancel, want idle", id, got.Status)
		}
	}
}

// TestGASSEReconnectDuringStreamingBurst reconnects mid-stream while the
// provider is still emitting. Events published while the replay is being
// written must not be dropped inside the 256-event window, and the resumed
// stream must be exactly-once and gap-free.
func TestGASSEReconnectDuringStreamingBurst(t *testing.T) {
	const chunks = 120
	text := make([]string, chunks)
	for i := range text {
		text[i] = "x"
	}
	prov := newRecordingProvider(text...)
	prov.delay = time.Millisecond
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "burst")

	var (
		firstID   int64
		firstText string
	)
	for {
		msg := stream.next(t)
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		if msg.Event == "message.delta" {
			firstID = msg.ID
			firstText, _ = msg.Data["text"].(string)
			break
		}
	}
	if firstID == 0 {
		t.Fatal("first message.delta has no SSE id")
	}
	stream.close()

	// Reconnect immediately; the turn is still streaming and publishes events
	// while the handler drains replay.
	resumed := openSSEAfter(t, env, s.ID, firstID)
	var deltas strings.Builder
	deltas.WriteString(firstText)
	lastID := firstID
	for {
		msg := resumed.next(t)
		if msg.ID != lastID+1 {
			t.Fatalf("resume gap: got id %d after %d (first id %d)", msg.ID, lastID, firstID)
		}
		lastID = msg.ID
		if id, _ := msg.Data["turn_id"].(string); id != "" && id != turnID {
			continue
		}
		if msg.Event == "message.delta" {
			chunk, _ := msg.Data["text"].(string)
			deltas.WriteString(chunk)
		}
		if msg.Event == "turn.finished" {
			if status, _ := msg.Data["status"].(string); status != "completed" {
				t.Fatalf("turn.finished status = %q, want completed", status)
			}
			break
		}
	}
	if got := deltas.String(); got != strings.Repeat("x", chunks) {
		t.Fatalf("reconstructed text length = %d, want %d (gap or duplicate after reconnect)", len(got), chunks)
	}
}
