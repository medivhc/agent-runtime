package api_test

// P33 contract coverage for the three failure modes that are easy to get
// wrong and expensive in production:
//
//   - error-code semantics: an invalid SSE resume cursor must be
//     `400 bad_request`, not the generic `invalid_request`;
//   - timeout semantics: a provider deadline ends the turn with
//     `error_code=timeout`, is visible over SSE and GET /turns, and does not
//     wedge the session for the next turn;
//   - reconnect semantics: replay is per-session, strictly monotonic, stable
//     across repeated reconnects, and a lost in-memory window is signalled with
//     `X-SSE-Replay-Truncated`.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
)

// p33TimeoutOnceProvider fails the first call with a deadline (the normalized
// provider timeout class) and answers the next one, proving the session is not
// poisoned by a timeout.
type p33TimeoutOnceProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *p33TimeoutOnceProvider) Name() string { return "openai" }

func (p *p33TimeoutOnceProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true}
}

func (p *p33TimeoutOnceProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *p33TimeoutOnceProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()

	if call == 1 {
		return provider.ChatResponse{}, context.DeadlineExceeded
	}
	if yield != nil {
		if err := yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: "recovered"}); err != nil {
			return provider.ChatResponse{}, err
		}
	}
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: "recovered"},
		FinishReason: domain.FinishStop,
		Usage:        domain.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
	}, nil
}

func TestP33ContractProviderTimeoutRecovers(t *testing.T) {
	env := newStreamContractEnv(t, &p33TimeoutOnceProvider{})
	s := env.createSession(t)
	stream := openSSE(t, env, s.ID)

	failedTurn := env.submitTurn(t, s.ID, "first call times out")
	finished := stream.waitTurnFinished(t, failedTurn)
	if got, _ := finished.Data["status"].(string); got != "failed" {
		t.Fatalf("turn.finished status = %q, want failed", got)
	}
	if got, _ := finished.Data["finish_reason"].(string); got != "error" {
		t.Fatalf("turn.finished finish_reason = %q, want error", got)
	}
	if got, _ := finished.Data["error_code"].(string); got != "timeout" {
		t.Fatalf("turn.finished error_code = %q, want timeout", got)
	}

	turn := env.waitTurnStatus(t, s.ID, failedTurn, "failed", 5*time.Second)
	if got, _ := turn["error_code"].(string); got != "timeout" {
		t.Fatalf("persisted error_code = %q, want timeout", got)
	}
	if got := env.getSession(t, s.ID); got.Status != "idle" {
		t.Fatalf("session status after timeout = %q, want idle", got.Status)
	}

	// The failure must not wedge the session: the next turn succeeds.
	okTurn := env.submitTurn(t, s.ID, "second call succeeds")
	done := stream.waitTurnFinished(t, okTurn)
	if got, _ := done.Data["status"].(string); got != "completed" {
		t.Fatalf("recovered turn status = %q, want completed", got)
	}
	if got, _ := done.Data["error_code"].(string); got != "" {
		t.Fatalf("recovered turn error_code = %q, want empty", got)
	}
	env.waitTurnStatus(t, s.ID, okTurn, "completed", 5*time.Second)
}

func TestP33ContractSSEReconnectReplayIsolation(t *testing.T) {
	prov := newRecordingProvider("one ", "two ", "three")
	prov.delay = 20 * time.Millisecond
	env := newStreamContractEnv(t, prov)

	sessionA := env.createSession(t)
	sessionB := env.createSession(t)

	streamA := openSSE(t, env, sessionA.ID)
	turnA := env.submitTurn(t, sessionA.ID, "alpha")
	turnB := env.submitTurn(t, sessionB.ID, "beta")

	var (
		first     sseMessage
		firstText string
	)
	for {
		msg := streamA.next(t)
		if msg.Event != "message.delta" {
			continue
		}
		if id, _ := msg.Data["turn_id"].(string); id != turnA {
			continue
		}
		first = msg
		firstText, _ = msg.Data["text"].(string)
		break
	}
	streamA.close()

	env.waitTurnStatus(t, sessionA.ID, turnA, "completed", 5*time.Second)
	env.waitTurnStatus(t, sessionB.ID, turnB, "completed", 5*time.Second)

	// Two independent reconnects with the same cursor must replay the same
	// per-session tail. No event from session B may ever appear.
	collect := func() []sseMessage {
		st := openSSEAfter(t, env, sessionA.ID, first.ID)
		defer st.close()
		var out []sseMessage
		for {
			msg := st.next(t)
			if id, _ := msg.Data["turn_id"].(string); id == turnB {
				t.Fatalf("session B turn leaked into session A replay")
			}
			if msg.ID <= first.ID {
				t.Fatalf("replayed id %d is not after cursor %d", msg.ID, first.ID)
			}
			out = append(out, msg)
			if msg.Event == "turn.finished" {
				if id, _ := msg.Data["turn_id"].(string); id == turnA {
					return out
				}
			}
		}
	}

	firstReplay := collect()
	secondReplay := collect()
	if len(firstReplay) == 0 {
		t.Fatal("reconnect replayed zero events")
	}
	if len(firstReplay) != len(secondReplay) {
		t.Fatalf("replay lengths differ: %d vs %d", len(firstReplay), len(secondReplay))
	}

	var text strings.Builder
	text.WriteString(firstText)
	lastID := first.ID
	for i, msg := range firstReplay {
		if msg.ID != secondReplay[i].ID || msg.Event != secondReplay[i].Event {
			t.Fatalf("replay %d is not stable: %+v vs %+v", i, msg, secondReplay[i])
		}
		if msg.ID != lastID+1 {
			t.Fatalf("replay gap: got id %d after %d", msg.ID, lastID)
		}
		lastID = msg.ID
		if msg.Event == "message.delta" {
			delta, _ := msg.Data["text"].(string)
			if delta == "" {
				t.Fatal("replayed message.delta has empty text")
			}
			text.WriteString(delta)
		}
	}
	if got := text.String(); got != "one two three" {
		t.Fatalf("reconstructed text = %q, want %q", got, "one two three")
	}
}

func TestP33ContractSSEResumeByQueryAndBadRequest(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("q1", "q2"))
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "query resume")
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

	// The query form is equivalent to Last-Event-ID for curl-based clients.
	resp := p33OpenSSERaw(t, env, s.ID, fmt.Sprintf("after_event_id=%d", first.ID), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query resume status = %d, want 200", resp.StatusCode)
	}
	if got := p33FirstSSEID(t, resp.Body); got != first.ID+1 {
		t.Fatalf("query resume first id = %d, want %d", got, first.ID+1)
	}
	_ = resp.Body.Close()

	t.Run("invalid cursors are bad_request", func(t *testing.T) {
		cases := []struct {
			name  string
			path  string
			after string
		}{
			{"header", "/v1/sessions/" + s.ID + "/events", "not-a-number"},
			{"query", "/v1/sessions/" + s.ID + "/events?after_event_id=not-a-number", ""},
			{"negative", "/v1/sessions/" + s.ID + "/events?after_event_id=-1", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				hdr := map[string]string{}
				if tc.after != "" {
					hdr["Last-Event-ID"] = tc.after
				}
				status, _, body := env.request(http.MethodGet, tc.path, nil, hdr)
				assertErrorCode(t, status, body, http.StatusBadRequest, "bad_request", false)
			})
		}
	})
}

func TestP33ContractSSERestartTruncatesReplay(t *testing.T) {
	// A fresh process has an empty in-memory replay window. A client resuming
	// with an id from the previous process must be told to resync rather than
	// waiting forever for that id.
	env := newStreamContractEnv(t, newRecordingProvider("r1"))
	s := env.createSession(t)

	resp := p33OpenSSERaw(t, env, s.ID, "", "5")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restart resume status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-SSE-Replay-Truncated"); got != "true" {
		t.Fatalf("X-SSE-Replay-Truncated = %q, want true", got)
	}
}

// p33OpenSSERaw opens an SSE connection and returns the live response. The
// caller closes the body; the request context is cancelled by cleanup.
func p33OpenSSERaw(t *testing.T, env *contractEnv, sessionID, query, after string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	url := env.baseURL + "/v1/sessions/" + sessionID + "/events"
	if query != "" {
		url += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("new SSE request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	if after != "" {
		req.Header.Set("Last-Event-ID", after)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		cancel()
		t.Fatalf("open SSE: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// p33FirstSSEID reads until the first `id:` line and returns its value.
func p33FirstSSEID(t *testing.T, r io.Reader) int64 {
	t.Helper()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "id: ") {
			var id int64
			if _, err := fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), "%d", &id); err != nil {
				t.Fatalf("parse SSE id %q: %v", line, err)
			}
			return id
		}
	}
	t.Fatalf("stream carried no id line: %v", sc.Err())
	return 0
}
