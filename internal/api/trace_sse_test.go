package api_test

// SSE observability contract: a real break-and-resume cycle must emit the
// connection lifecycle events documented in docs/tracing.md, with the resume
// cursor and replay count attached. This is the event-level counterpart to the
// behavioural reconnect tests in contract_p33_test.go.

import (
	"net/http"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

func TestTracekitSSEReconnectEvents(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	prov := newRecordingProvider("sse-one ", "sse-two")
	prov.delay = 20 * time.Millisecond
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "break then resume")
	var first sseMessage
	for {
		msg := stream.next(t)
		if msg.Event != "message.delta" {
			continue
		}
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		first = msg
		break
	}
	stream.close()
	env.waitTurnStatus(t, s.ID, turnID, "completed", 5*time.Second)

	resumed := openSSEAfter(t, env, s.ID, first.ID)
	for {
		msg := resumed.next(t)
		if msg.Event != "turn.finished" {
			continue
		}
		if id, _ := msg.Data["turn_id"].(string); id == turnID {
			break
		}
	}
	resumed.close()

	events := p33AwaitTraceEvents(t, dir, func(events []apiTraceEvent) bool {
		var sub, disconnect bool
		for _, ev := range events {
			switch ev.Event {
			case "api.sse.subscribe":
				sub = sub || traceInt(ev.KV["after"]) == first.ID
			case "api.sse.disconnect":
				disconnect = disconnect || ev.KV["session"] == s.ID
			}
		}
		return sub && disconnect
	})

	var subscribe apiTraceEvent
	for _, ev := range events {
		if ev.Event == "api.sse.subscribe" && traceInt(ev.KV["after"]) == first.ID {
			subscribe = ev
			break
		}
	}
	if subscribe.Event == "" {
		t.Fatalf("missing api.sse.subscribe with after=%d", first.ID)
	}
	if subscribe.Trace == "" || subscribe.Trace == "0" {
		t.Fatalf("api.sse.subscribe has no trace id: %+v", subscribe)
	}
	if subscribe.KV["session"] != s.ID {
		t.Fatalf("api.sse.subscribe session = %v, want %s", subscribe.KV["session"], s.ID)
	}
	if traceInt(subscribe.KV["replayed"]) < 1 {
		t.Fatalf("api.sse.subscribe replayed = %v, want >= 1", subscribe.KV["replayed"])
	}
	if subscribe.KV["truncated"] != false {
		t.Fatalf("api.sse.subscribe truncated = %v, want false", subscribe.KV["truncated"])
	}

	var sawDisconnect bool
	for _, ev := range events {
		if ev.Event != "api.sse.disconnect" || ev.KV["session"] != s.ID {
			continue
		}
		sawDisconnect = true
		if traceInt(ev.KV["delivered"]) == 0 {
			t.Fatalf("api.sse.disconnect delivered = 0: %+v", ev)
		}
	}
	if !sawDisconnect {
		t.Fatal("missing api.sse.disconnect for the broken connection")
	}

	if _, ok := findAPIRequest(events, "/v1/sessions/"+s.ID+"/events", http.StatusOK); !ok {
		t.Fatal("missing api.request for the SSE endpoint")
	}
}

// p33AwaitTraceEvents flushes the tracer and rereads the segments until want
// accepts the event set. The SSE handler emits its disconnect event from a
// separate goroutine, so a single flush can win the race.
func p33AwaitTraceEvents(t *testing.T, dir string, want func([]apiTraceEvent) bool) []apiTraceEvent {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last []apiTraceEvent
	for {
		if err := tracing.Flush(); err != nil {
			t.Fatalf("tracing.Flush: %v", err)
		}
		last = readAPITrace(t, dir)
		if want(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("trace events did not settle; got %+v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
