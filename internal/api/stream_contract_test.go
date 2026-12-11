package api_test

// End-to-end contract tests for W-13: streaming turn output over SSE and
// cancellation propagation into a running provider request.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// recordingProvider is a deterministic streaming adapter. It can either finish
// immediately or block after the first chunk until the caller cancels ctx.
type recordingProvider struct {
	chunks           []string
	delay            time.Duration
	blockUntilCancel bool

	started   chan struct{}
	canceled  chan struct{}
	startOnce sync.Once
	once      sync.Once
}

func newRecordingProvider(chunks ...string) *recordingProvider {
	return &recordingProvider{
		chunks:   chunks,
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
}

func (p *recordingProvider) Name() string { return "openai" }

func (p *recordingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *recordingProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *recordingProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	var text strings.Builder
	for _, chunk := range p.chunks {
		if err := ctx.Err(); err != nil {
			p.markCanceled()
			return provider.ChatResponse{}, err
		}
		text.WriteString(chunk)
		if yield != nil {
			if err := yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: chunk}); err != nil {
				return provider.ChatResponse{}, err
			}
		}
		if p.delay > 0 {
			select {
			case <-time.After(p.delay):
			case <-ctx.Done():
				p.markCanceled()
				return provider.ChatResponse{}, ctx.Err()
			}
		}
	}
	if p.blockUntilCancel {
		p.startOnce.Do(func() { close(p.started) })
		<-ctx.Done()
		p.markCanceled()
		return provider.ChatResponse{}, ctx.Err()
	}
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: text.String()},
		FinishReason: domain.FinishStop,
		Usage:        domain.Usage{PromptTokens: 2, CompletionTokens: len(p.chunks), TotalTokens: 2 + len(p.chunks)},
	}, nil
}

func (p *recordingProvider) markCanceled() {
	p.once.Do(func() { close(p.canceled) })
}

type sseMessage struct {
	Event string
	Data  map[string]any
}

type sseStream struct {
	msgs chan sseMessage
}

func openSSE(t *testing.T, env *contractEnv, sessionID string) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.baseURL+"/v1/sessions/"+sessionID+"/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		t.Fatalf("SSE status = %d, want 200; body=%s", resp.StatusCode, truncate(b))
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	stream := &sseStream{msgs: make(chan sseMessage, 64)}
	go stream.read(resp.Body)
	return stream
}

func (s *sseStream) read(body io.Reader) {
	defer close(s.msgs)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var (
		event string
		data  []string
	)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if event != "" {
				var payload map[string]any
				_ = json.Unmarshal([]byte(strings.Join(data, "\n")), &payload)
				s.msgs <- sseMessage{Event: event, Data: payload}
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
			// heartbeat / comment
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
}

func (s *sseStream) next(t *testing.T) sseMessage {
	t.Helper()
	select {
	case msg, ok := <-s.msgs:
		if !ok {
			t.Fatal("SSE stream closed before the expected event")
		}
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for an SSE event")
		return sseMessage{}
	}
}

func (s *sseStream) waitFor(t *testing.T, event string) sseMessage {
	t.Helper()
	for {
		msg := s.next(t)
		if msg.Event == event {
			return msg
		}
	}
}

func (s *sseStream) waitTurnFinished(t *testing.T, turnID string) sseMessage {
	t.Helper()
	for {
		msg := s.next(t)
		if msg.Event != "turn.finished" {
			continue
		}
		if id, _ := msg.Data["turn_id"].(string); id == turnID {
			return msg
		}
	}
}

func newStreamContractEnv(t *testing.T, prov provider.Provider) *contractEnv {
	t.Helper()
	return newStreamContractEnvWithTools(t, prov, nil)
}

func newStreamContractEnvWithTools(t *testing.T, prov provider.Provider, registry *tools.Registry) *contractEnv {
	t.Helper()
	baseURL, token := startInProcessWith(t, prov, registry)
	env := &contractEnv{
		t:       t,
		baseURL: baseURL,
		token:   token,
		client:  &http.Client{Timeout: 10 * time.Second},
	}
	status, _, body := env.request(http.MethodGet, "/v1/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("healthz: status = %d; body=%s", status, truncate(body))
	}
	return env
}

func TestContractStreamingTurn(t *testing.T) {
	prov := newRecordingProvider("Hel", "lo ", "world")
	prov.delay = 5 * time.Millisecond
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "say hi")

	var (
		deltas   strings.Builder
		finished sseMessage
	)
	for finished.Event == "" {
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
	}

	if got := deltas.String(); got != "Hello world" {
		t.Fatalf("streamed deltas = %q, want %q", got, "Hello world")
	}
	if got, _ := finished.Data["status"].(string); got != "completed" {
		t.Fatalf("turn.finished status = %q, want completed", got)
	}
	if got, _ := finished.Data["finish_reason"].(string); got != "stop" {
		t.Fatalf("turn.finished finish_reason = %q, want stop", got)
	}

	turn := env.waitTurnStatus(t, s.ID, turnID, "completed", 5*time.Second)
	if got, _ := turn["finish_reason"].(string); got != "stop" {
		t.Fatalf("persisted turn finish_reason = %q, want stop", got)
	}

	msgs := env.listMessages(t, s.ID)
	var assistant string
	for _, m := range msgs {
		if m["role"] == "assistant" && m["turn_id"] == turnID {
			assistant, _ = m["content"].(string)
		}
	}
	if assistant != "Hello world" {
		t.Fatalf("assistant message = %q, want %q", assistant, "Hello world")
	}
	if got := env.getSession(t, s.ID); got.Status != "idle" {
		t.Fatalf("session status = %q, want idle", got.Status)
	}
	sess := env.getSession(t, s.ID)
	if sess.Usage == nil || sess.Usage.TotalTokens != 5 {
		t.Fatalf("session usage = %+v, want total_tokens=5", sess.Usage)
	}
}

func TestContractCancelPropagatesToProvider(t *testing.T) {
	prov := newRecordingProvider("partial ")
	prov.blockUntilCancel = true
	env := newStreamContractEnv(t, prov)
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "please wait")

	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called; turn loop did not start")
	}

	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions/"+s.ID+"/cancel",
		map[string]any{"reason": "contract cancel"}, nil)
	if status != http.StatusOK {
		t.Fatalf("cancel: status = %d, want 200; body=%s", status, truncate(body))
	}
	var cancelled struct {
		CancelledTurns int `json:"cancelled_turns"`
	}
	decodeJSON(t, body, &cancelled)
	if cancelled.CancelledTurns < 1 {
		t.Fatalf("cancel: cancelled_turns = %d, want >= 1", cancelled.CancelledTurns)
	}

	select {
	case <-prov.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("provider request context was not cancelled")
	}

	env.waitTurnStatus(t, s.ID, turnID, "cancelled", 5*time.Second)
	if got := env.getSession(t, s.ID); got.Status != "idle" {
		t.Fatalf("session status after cancel = %q, want idle", got.Status)
	}

	var partial string
	for _, m := range env.listMessages(t, s.ID) {
		if m["role"] == "assistant" && m["turn_id"] == turnID {
			partial, _ = m["content"].(string)
		}
	}
	if partial != "partial " {
		t.Fatalf("partial assistant message = %q, want %q", partial, "partial ")
	}

	finished := stream.waitTurnFinished(t, turnID)
	if got, _ := finished.Data["status"].(string); got != "cancelled" {
		t.Fatalf("turn.finished status = %q, want cancelled", got)
	}
}

// failingProvider returns a normalized provider error without streaming text.
type failingProvider struct {
	kind provider.ErrorKind
}

func (p *failingProvider) Name() string { return "openai" }

func (p *failingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalls: true}
}

func (p *failingProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return p.ChatStream(ctx, req, nil)
}

func (p *failingProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, &provider.Error{
		Kind:       p.kind,
		StatusCode: 429,
		Message:    "provider rejected the request",
	}
}

func TestContractTurnFailureSurfacesErrorCode(t *testing.T) {
	env := newStreamContractEnv(t, &failingProvider{kind: provider.ErrRateLimit})
	s := env.createSession(t)

	stream := openSSE(t, env, s.ID)
	turnID := env.submitTurn(t, s.ID, "will fail")

	finished := stream.waitTurnFinished(t, turnID)
	if got, _ := finished.Data["status"].(string); got != "failed" {
		t.Fatalf("turn.finished status = %q, want failed", got)
	}
	if got, _ := finished.Data["error_code"].(string); got != "rate_limit" {
		t.Fatalf("turn.finished error_code = %q, want rate_limit", got)
	}

	turn := env.waitTurnStatus(t, s.ID, turnID, "failed", 5*time.Second)
	if got, _ := turn["error_code"].(string); got != "rate_limit" {
		t.Fatalf("persisted turn error_code = %q, want rate_limit", got)
	}
	if got, _ := turn["finish_reason"].(string); got != "error" {
		t.Fatalf("persisted turn finish_reason = %q, want error", got)
	}
	if got := env.getSession(t, s.ID); got.Status != "idle" {
		t.Fatalf("session status after failed turn = %q, want idle", got.Status)
	}
}

func (e *contractEnv) submitTurn(t *testing.T, sessionID, input string) string {
	t.Helper()
	status, _, body := e.requestJSON(http.MethodPost, "/v1/sessions/"+sessionID+"/turns",
		map[string]any{"input": input}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("submit turn: status = %d, want 202; body=%s", status, truncate(body))
	}
	var turn turnResponse
	decodeJSON(t, body, &turn)
	if turn.TurnID == "" {
		t.Fatalf("submit turn: missing turn_id: %s", truncate(body))
	}
	return turn.TurnID
}

func (e *contractEnv) listMessages(t *testing.T, sessionID string) []map[string]any {
	t.Helper()
	status, _, body := e.request(http.MethodGet, "/v1/sessions/"+sessionID+"/messages", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list messages: status = %d; body=%s", status, truncate(body))
	}
	var out struct {
		Messages []map[string]any `json:"messages"`
	}
	decodeJSON(t, body, &out)
	return out.Messages
}

func (e *contractEnv) waitTurnStatus(t *testing.T, sessionID, turnID, want string, limit time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		status, _, body := e.request(http.MethodGet, "/v1/sessions/"+sessionID+"/turns", nil, nil)
		if status == http.StatusOK {
			var out struct {
				Turns []map[string]any `json:"turns"`
			}
			decodeJSON(t, body, &out)
			for _, turn := range out.Turns {
				if id, _ := turn["id"].(string); id == turnID {
					if got, _ := turn["status"].(string); got == want {
						return turn
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("turn %s did not reach status %q within %s", turnID, want, limit)
	return nil
}
