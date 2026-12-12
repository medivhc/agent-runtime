package api_test

// P20 contract iteration: cancellation is a hard output boundary.
//
// The documented contract is "cancel stops the running turn". For streaming
// clients that must also mean: after POST /cancel returns, no additional
// message.delta (or tool event) may be published for that turn, and a queued
// turn that never ran produces no output at all. These tests deliberately use
// providers that ignore or delay cancellation to prove the engine, not the
// provider, enforces the boundary.

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/provider"
)

// lateOutputProvider emits one chunk, then waits for its context to be
// cancelled and *attempts* one more delta before returning. A correct engine
// refuses to publish the late delta even though the provider ignored the
// cancellation.
type lateOutputProvider struct {
	first        string
	late         string
	started      chan struct{}
	canceled     chan struct{}
	release      chan struct{}
	lateAttempt  chan struct{}
	startOnce    sync.Once
	lateAttOnce  sync.Once
	canceledOnce sync.Once
}

func newLateOutputProvider(first, late string) *lateOutputProvider {
	return &lateOutputProvider{
		first:       first,
		late:        late,
		started:     make(chan struct{}),
		canceled:    make(chan struct{}),
		release:     make(chan struct{}),
		lateAttempt: make(chan struct{}),
	}
}

func (p *lateOutputProvider) Name() string { return "openai" }

func (p *lateOutputProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *lateOutputProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *lateOutputProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	if yield != nil {
		_ = yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: p.first})
	}
	p.startOnce.Do(func() { close(p.started) })

	<-ctx.Done()
	p.canceledOnce.Do(func() { close(p.canceled) })
	<-p.release

	// Deliberately ignore the error returned by yield: the engine must still
	// refuse to emit after cancellation.
	if yield != nil {
		p.lateAttOnce.Do(func() { close(p.lateAttempt) })
		_ = yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: p.late})
	}
	return provider.ChatResponse{}, ctx.Err()
}

// TestContractCancelStopsLateProviderOutput asserts that a delta attempted
// after cancellation never reaches the stream, the persisted partial text is
// exactly what was emitted before cancel, and the turn terminates cancelled.
func TestContractCancelStopsLateProviderOutput(t *testing.T) {
	prov := newLateOutputProvider("before ", "after-cancel ")
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "cancel me")

	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called; the turn did not start")
	}

	var deltas strings.Builder
	for {
		msg := stream.next(t)
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		if msg.Event == "message.delta" {
			text, _ := msg.Data["text"].(string)
			deltas.WriteString(text)
			break
		}
	}

	// Let the provider proceed as soon as its context is cancelled, then
	// cancel synchronously. POST /cancel waits for the worker, so any late
	// output is already published (or suppressed) when it returns.
	close(prov.release)
	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/cancel",
		map[string]any{"reason": "contract cancel"}, nil)
	if status != http.StatusOK {
		t.Fatalf("cancel: status = %d, want 200; body=%s", status, truncate(body))
	}
	var cancelRes struct {
		CancelledTurns int `json:"cancelled_turns"`
	}
	decodeJSON(t, body, &cancelRes)
	if cancelRes.CancelledTurns != 1 {
		t.Fatalf("cancel: cancelled_turns = %d, want 1", cancelRes.CancelledTurns)
	}
	select {
	case <-prov.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("provider context was not cancelled")
	}
	select {
	case <-prov.lateAttempt:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not attempt the post-cancel delta")
	}

	var finished sseMessage
	for {
		msg := stream.next(t)
		if id, _ := msg.Data["turn_id"].(string); id != turnID {
			continue
		}
		switch msg.Event {
		case "message.delta":
			text, _ := msg.Data["text"].(string)
			deltas.WriteString(text)
		case "turn.finished":
			finished = msg
		}
		if finished.Event != "" {
			break
		}
	}

	if got := deltas.String(); got != "before " {
		t.Fatalf("streamed text = %q, want %q; a delta was emitted after cancellation", got, "before ")
	}
	if got := statusOf(finished); got != "cancelled" {
		t.Fatalf("turn.finished status = %q, want cancelled", got)
	}
	if msg, ok := stream.nextWithin(300 * time.Millisecond); ok {
		if id, _ := msg.Data["turn_id"].(string); id == turnID {
			t.Fatalf("event %q (id %d) arrived after turn.finished for %s", msg.Event, msg.ID, turnID)
		}
	}

	var assistant string
	for _, m := range env.listMessages(t, s.ID) {
		if m["role"] == "assistant" && m["turn_id"] == turnID {
			assistant, _ = m["content"].(string)
		}
	}
	if assistant != "before " {
		t.Fatalf("persisted assistant = %q, want %q", assistant, "before ")
	}
}

// TestContractCancelQueuedTurnProducesNoOutput cancels a session with one
// running and one queued turn. The queued turn must never emit running/delta
// events or persist an assistant message, and the cancel summary must account
// for both turns.
func TestContractCancelQueuedTurnProducesNoOutput(t *testing.T) {
	prov := newRecordingProvider("partial ")
	prov.blockUntilCancel = true
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	runningTurn := env.submitTurn(t, s.ID, "running")

	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called; the running turn did not start")
	}
	queuedTurn := env.submitTurn(t, s.ID, "queued")

	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/cancel",
		map[string]any{"reason": "cancel queued"}, nil)
	if status != http.StatusOK {
		t.Fatalf("cancel: status = %d, want 200; body=%s", status, truncate(body))
	}
	var cancelRes struct {
		CancelledTurns int `json:"cancelled_turns"`
	}
	decodeJSON(t, body, &cancelRes)
	if cancelRes.CancelledTurns != 2 {
		t.Fatalf("cancel: cancelled_turns = %d, want 2 (running + queued)", cancelRes.CancelledTurns)
	}

	var (
		queuedStartedRunning bool
		queuedDelta          bool
		runningFinished      sseMessage
		summarySeen          bool
	)
	for !summarySeen || runningFinished.Event == "" {
		msg := stream.next(t)
		turnID, _ := msg.Data["turn_id"].(string)
		if turnID == "" {
			// The API broadcasts a summary turn.finished with cancelled_turns
			// and no turn_id after Engine.Cancel returns.
			if msg.Event == "turn.finished" {
				if n, ok := msg.Data["cancelled_turns"].(float64); ok && int(n) == cancelRes.CancelledTurns {
					summarySeen = true
				}
			}
			continue
		}
		switch turnID {
		case queuedTurn:
			if msg.Event == "turn.started" && statusOf(msg) == "running" {
				queuedStartedRunning = true
			}
			if msg.Event == "message.delta" {
				queuedDelta = true
			}
		case runningTurn:
			if msg.Event == "turn.finished" {
				runningFinished = msg
			}
		}
	}

	if queuedStartedRunning {
		t.Fatal("queued turn emitted turn.started(running) after cancellation")
	}
	if queuedDelta {
		t.Fatal("queued turn emitted message.delta; a cancelled queued turn must produce no output")
	}
	if got := statusOf(runningFinished); got != "cancelled" {
		t.Fatalf("running turn.finished status = %q, want cancelled", got)
	}

	for _, m := range env.listMessages(t, s.ID) {
		if m["role"] != "assistant" {
			continue
		}
		if id, _ := m["turn_id"].(string); id == queuedTurn {
			t.Fatalf("queued turn persisted an assistant message: %+v", m)
		}
	}
	if got := env.getSession(t, s.ID); got.Status != "idle" {
		t.Fatalf("session status after cancel = %q, want idle", got.Status)
	}

	status, _, body = env.request(http.MethodGet, "/v1/sessions/"+s.ID+"/turns", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list turns: status = %d; body=%s", status, truncate(body))
	}
	var listed struct {
		Turns []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turns"`
	}
	decodeJSON(t, body, &listed)
	if len(listed.Turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(listed.Turns))
	}
	for _, turn := range listed.Turns {
		if turn.Status != "cancelled" {
			t.Fatalf("turn %s status = %q, want cancelled", turn.ID, turn.Status)
		}
	}
}
