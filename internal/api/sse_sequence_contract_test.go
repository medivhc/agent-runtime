package api_test

// P20 contract iteration: pin the ordered SSE event stream for a turn.
//
// Clients reconstruct a turn from the event sequence alone, so the contract is
// not just "these event names exist" but "they arrive in this order, with
// monotonic ids, and nothing follows the terminal turn.finished".

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tools"
)

// nextWithin is a non-fatal probe used to assert that no further event arrives
// (the regular next helper treats a timeout as a test failure).
func (s *sseStream) nextWithin(d time.Duration) (sseMessage, bool) {
	select {
	case msg, ok := <-s.msgs:
		return msg, ok
	case <-time.After(d):
		return sseMessage{}, false
	}
}

// TestContractSSETextEventSequence asserts the canonical text-only turn
// sequence: queued start, running start, one delta per provider chunk, then a
// single terminal event. It also asserts ids are consecutive so a resuming
// client can detect gaps, and that no event for the turn follows the terminal
// one.
func TestContractSSETextEventSequence(t *testing.T) {
	prov := newRecordingProvider("Hello", ", ", "world")
	prov.delay = 2 * time.Millisecond
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "sequence")

	var events []sseMessage
	for {
		msg := stream.next(t)
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		events = append(events, msg)
		if msg.Event == "turn.finished" {
			break
		}
	}

	if len(events) < 4 {
		t.Fatalf("turn %s produced %d events, want queued, running, deltas and finished: %+v", turnID, len(events), events)
	}
	for i := 1; i < len(events); i++ {
		if events[i].ID != events[i-1].ID+1 {
			t.Fatalf("event ids are not consecutive: %d followed by %d (%s -> %s)",
				events[i-1].ID, events[i].ID, events[i-1].Event, events[i].Event)
		}
	}

	if events[0].Event != "turn.started" || statusOf(events[0]) != "queued" {
		t.Fatalf("first turn event = %s/%q, want turn.started/queued", events[0].Event, statusOf(events[0]))
	}
	if events[1].Event != "turn.started" || statusOf(events[1]) != "running" {
		t.Fatalf("second turn event = %s/%q, want turn.started/running", events[1].Event, statusOf(events[1]))
	}

	var text strings.Builder
	for _, ev := range events[2 : len(events)-1] {
		if ev.Event != "message.delta" {
			t.Fatalf("event %q appeared between turn.started(running) and turn.finished; want only message.delta", ev.Event)
		}
		chunk, _ := ev.Data["text"].(string)
		if chunk == "" {
			t.Fatalf("message.delta has an empty text field: %+v", ev.Data)
		}
		text.WriteString(chunk)
	}
	if got := text.String(); got != "Hello, world" {
		t.Fatalf("streamed text = %q, want %q", got, "Hello, world")
	}

	last := events[len(events)-1]
	if status := statusOf(last); status != "completed" {
		t.Fatalf("terminal status = %q, want completed", status)
	}
	if got, _ := last.Data["finish_reason"].(string); got != "stop" {
		t.Fatalf("terminal finish_reason = %q, want stop", got)
	}

	if msg, ok := stream.nextWithin(300 * time.Millisecond); ok {
		if id, _ := msg.Data["turn_id"].(string); id == turnID {
			t.Fatalf("event %q (id %d) arrived after turn.finished for %s", msg.Event, msg.ID, turnID)
		}
	}
}

// TestContractSSEToolEventSequence pins the tool-loop ordering: the running
// start precedes every delta, every tool.started is matched by a later
// tool.finished for the same call id, and turn.finished is last.
func TestContractSSEToolEventSequence(t *testing.T) {
	workspace := t.TempDir()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{}); err != nil {
		t.Fatalf("register file tools: %v", err)
	}
	prov := &scriptedToolProvider{}
	env := newStreamContractEnvWithTools(t, prov, registry)

	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":     "sse tool sequence",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": workspace,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create session: status = %d; body=%s", status, truncate(body))
	}
	var created sessionResponse
	decodeJSON(t, body, &created)

	stream := openSSE(t, env, created.ID)
	turnID := env.submitTurn(t, created.ID, "write and read")

	var events []sseMessage
	for {
		msg := stream.next(t)
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		events = append(events, msg)
		if msg.Event == "turn.finished" {
			break
		}
	}

	if len(events) < 2 {
		t.Fatalf("tool turn produced %d events: %+v", len(events), events)
	}
	if events[0].Event != "turn.started" || statusOf(events[0]) != "queued" {
		t.Fatalf("first turn event = %s/%q, want turn.started/queued", events[0].Event, statusOf(events[0]))
	}
	if events[1].Event != "turn.started" || statusOf(events[1]) != "running" {
		t.Fatalf("second turn event = %s/%q, want turn.started/running", events[1].Event, statusOf(events[1]))
	}

	for i := 1; i < len(events); i++ {
		if events[i].ID != events[i-1].ID+1 {
			t.Fatalf("event ids are not consecutive: %d followed by %d (%s -> %s)",
				events[i-1].ID, events[i].ID, events[i-1].Event, events[i].Event)
		}
	}

	started := make(map[string]int)
	finished := make(map[string]int)
	var text strings.Builder
	for i, ev := range events[2:] {
		switch ev.Event {
		case "message.delta":
			chunk, _ := ev.Data["text"].(string)
			text.WriteString(chunk)
		case "tool.started":
			id, _ := ev.Data["tool_call_id"].(string)
			if id == "" {
				t.Fatalf("tool.started has no tool_call_id: %+v", ev.Data)
			}
			started[id] = i
		case "tool.finished":
			id, _ := ev.Data["tool_call_id"].(string)
			if id == "" {
				t.Fatalf("tool.finished has no tool_call_id: %+v", ev.Data)
			}
			at, ok := started[id]
			if !ok {
				t.Fatalf("tool.finished for %q arrived before tool.started", id)
			}
			if at >= i {
				t.Fatalf("tool.finished for %q did not follow tool.started", id)
			}
			finished[id] = i
		case "turn.finished":
			// handled below
		default:
			t.Fatalf("unexpected event %q in tool turn", ev.Event)
		}
	}
	if len(started) != 2 || len(finished) != 2 {
		t.Fatalf("tool events = %d started / %d finished, want 2/2: %+v", len(started), len(finished), events)
	}
	for id := range started {
		if _, ok := finished[id]; !ok {
			t.Fatalf("tool %q started but never finished", id)
		}
	}
	if got := text.String(); got != "writing reading done" {
		t.Fatalf("streamed text = %q, want %q", got, "writing reading done")
	}
	last := events[len(events)-1]
	if last.Event != "turn.finished" || statusOf(last) != "completed" {
		t.Fatalf("last event = %s/%q, want turn.finished/completed", last.Event, statusOf(last))
	}
}

func statusOf(ev sseMessage) string {
	status, _ := ev.Data["status"].(string)
	return status
}
