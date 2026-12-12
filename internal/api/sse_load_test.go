package api

// Load-oriented SSE hub regressions for the P19 GA hardening pass. These tests
// exercise the replay window directly so they do not depend on scheduler timing
// or HTTP flushing speed.

import (
	"fmt"
	"testing"
)

// TestEventHubBurstDuringReplayIsNotDropped covers the reconnect path under
// load: subscribe snapshots the replay events and registers the live channel
// under one lock, but the handler drains the replay before reading the channel.
// A burst published during that window must fit in the subscriber buffer for as
// long as it is still inside the replay window; otherwise a reconnect can lose
// events even though they are retained in history.
func TestEventHubBurstDuringReplayIsNotDropped(t *testing.T) {
	hub := newEventHub()
	const sessionID = "ses_sse_burst"

	const seeded = 10
	for i := 0; i < seeded; i++ {
		hub.publish(sessionID, sseEvent{Event: "message.delta", Data: map[string]any{"i": i}})
	}

	ch, replay, truncated, unsubscribe := hub.subscribe(sessionID, 5)
	defer unsubscribe()
	if truncated {
		t.Fatalf("subscribe(after=5) reported truncation for the retained window")
	}
	if len(replay) != seeded-5 {
		t.Fatalf("replay events = %d, want %d", len(replay), seeded-5)
	}
	lastID := replay[len(replay)-1].ID
	if lastID != seeded {
		t.Fatalf("last replay id = %d, want %d", lastID, seeded)
	}

	// Simulate a burst published while the handler is still writing replay to
	// the client. Every event here is inside the replay window.
	const burst = sseHistoryLimit - 1
	for i := 0; i < burst; i++ {
		hub.publish(sessionID, sseEvent{Event: "message.delta", Data: map[string]any{"burst": i}})
	}

	got := 0
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("subscriber channel closed after %d/%d burst events", got, burst)
			}
			got++
			if ev.ID != lastID+int64(got) {
				t.Fatalf("event %d id = %d, want %d", got, ev.ID, lastID+int64(got))
			}
		default:
			if got != burst {
				t.Fatalf("received %d/%d live events after replay; the subscriber buffer dropped a retained burst", got, burst)
			}
			return
		}
	}
}

// TestEventHubSlowSubscriberDoesNotBlockPublish guards the other side of the
// contract: a subscriber that never drains must not stall turns. Events beyond
// the replay window remain recoverable through messages.
func TestEventHubSlowSubscriberDoesNotBlockPublish(t *testing.T) {
	hub := newEventHub()
	const sessionID = "ses_sse_slow"
	ch, _, _, unsubscribe := hub.subscribe(sessionID, 0)
	defer unsubscribe()

	// Fill and overrun the subscriber buffer; publish must stay non-blocking.
	for i := 0; i < sseHistoryLimit*2; i++ {
		hub.publish(sessionID, sseEvent{Event: "message.delta", Data: map[string]any{"i": i}})
	}

	drained := 0
	for {
		select {
		case <-ch:
			drained++
		default:
			if drained == 0 {
				t.Fatal("slow subscriber received no events")
			}
			if drained > sseHistoryLimit {
				t.Fatalf("drained %d events, buffer grew beyond the replay window", drained)
			}
			return
		}
	}
}

func TestEventHubResumeBeyondWindowIsTruncated(t *testing.T) {
	hub := newEventHub()
	const sessionID = "ses_sse_window"
	for i := 0; i < sseHistoryLimit+40; i++ {
		hub.publish(sessionID, sseEvent{Event: "message.delta", Data: map[string]any{"i": fmt.Sprint(i)}})
	}

	_, replay, truncated, unsubscribe := hub.subscribe(sessionID, 1)
	defer unsubscribe()
	if !truncated {
		t.Fatal("resume before the retained window was not marked truncated")
	}
	if len(replay) != sseHistoryLimit {
		t.Fatalf("replay events = %d, want %d", len(replay), sseHistoryLimit)
	}
}
