package engine_test

// P19 GA hardening regressions for the turn event order and cancellation
// scheduling under concurrent submit/cancel load.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/session"
)

// TestSubmitPublishesQueuedBeforeRunning pins the SSE contract under load:
// POST /turns publishes turn.started(status=queued) before the dispatcher is
// woken, so the worker's running event can never overtake it.
func TestSubmitPublishesQueuedBeforeRunning(t *testing.T) {
	env := newEngineTestEnv(t)
	eng := env.newEngine(t, &staticProvider{content: "ok"}, engine.Config{})
	sink := &captureSink{}
	eng.SetEventSink(sink)
	env.start(t, eng)
	sess := env.createSession(t)

	res, err := eng.Submit(context.Background(), sess.ID, "hello", engine.SubmitOptions{})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	waitForTurn(t, env.sessions, sess.ID, res.TurnID, "completed")

	sink.mu.Lock()
	events := append([]sinkEvent(nil), sink.events...)
	sink.mu.Unlock()

	var sequence []string
	for _, ev := range events {
		if id, _ := ev.Data["turn_id"].(string); id != res.TurnID {
			continue
		}
		status, _ := ev.Data["status"].(string)
		sequence = append(sequence, fmt.Sprintf("%s:%s", ev.Event, status))
	}
	want := []string{"turn.started:queued", "turn.started:running"}
	if len(sequence) < len(want) {
		t.Fatalf("turn events = %v, want at least %v", sequence, want)
	}
	for i := range want {
		if sequence[i] != want[i] {
			t.Fatalf("turn events = %v, want prefix %v", sequence, want)
		}
	}
	if last := sequence[len(sequence)-1]; last != "turn.finished:completed" {
		t.Fatalf("last turn event = %q, want turn.finished:completed (all: %v)", last, sequence)
	}
}

// TestCancelRacingSubmitUnderLoad cancels immediately after each submit so the
// cancel snapshot often lands while a worker is transitioning from
// ClaimNextTurn to register. Every submitted turn must still be counted and
// reach cancelled without waiting for the 5s finish deadline.
func TestCancelRacingSubmitUnderLoad(t *testing.T) {
	env := newEngineTestEnv(t)
	prov := newGateProvider() // release is nil: block until the turn context ends
	eng := env.newEngine(t, prov, engine.Config{})
	env.start(t, eng)
	ctx := context.Background()

	const trials = 40
	for i := 0; i < trials; i++ {
		sess := env.createSession(t)
		res, err := eng.Submit(ctx, sess.ID, "race", engine.SubmitOptions{})
		if err != nil {
			t.Fatalf("trial %d submit: %v", i, err)
		}

		begin := time.Now()
		n, err := eng.Cancel(ctx, sess.ID, "race cancel")
		elapsed := time.Since(begin)
		if err != nil {
			t.Fatalf("trial %d cancel: %v", i, err)
		}
		if n != 1 {
			t.Fatalf("trial %d cancelled turns = %d, want 1", i, n)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("trial %d cancel took %s; the worker was missed and waited for the finish deadline", i, elapsed)
		}
		turn := waitForTurn(t, env.sessions, sess.ID, res.TurnID, "cancelled")
		if turn.Status != session.TurnCancelled {
			t.Fatalf("trial %d turn status = %s", i, turn.Status)
		}
	}
}
