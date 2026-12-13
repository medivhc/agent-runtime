package api_test

// P27 cross-endpoint contract tests.
//
// P26 pinned the JSON shape of the REST resources. This file extends the
// contract to the parts that are easiest to break silently:
//
//   - SSE event names and data fields (text turns and tool turns);
//   - idempotent replay identity and conflict behaviour;
//   - list pagination boundaries and cursor semantics.
//
// The assertions are intentionally strict: adding or renaming an event data
// field requires updating this file and docs/api-contract.md together.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tools"
)

func TestP27ContractSSETextEventFields(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p27 ", "hello"))
	sess := env.createSession(t)
	stream := openSSE(t, env, sess.ID)

	status, _, body := env.requestJSON(http.MethodPost,
		"/v1/sessions/"+sess.ID+"/turns", map[string]any{"input": "stream me"}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("submit turn = %d, want 202; body=%s", status, truncate(body))
	}
	turnID := p26String(t, p26Object(t, body), "turn_id")

	events := p27CollectUntilFinished(t, stream, turnID)
	p27AssertMonotonicIDs(t, events)

	var (
		deltas      strings.Builder
		seenQueued  bool
		seenRunning bool
		finished    sseMessage
	)
	for _, msg := range events {
		switch msg.Event {
		case "turn.started":
			p27DataKeys(t, msg.Data, []string{"turn_id", "status", "at"}, nil)
			if got := p27DataString(t, msg.Data, "turn_id"); got != turnID {
				t.Fatalf("turn.started turn_id = %q, want %q", got, turnID)
			}
			switch got := p27DataString(t, msg.Data, "status"); got {
			case "queued":
				seenQueued = true
			case "running":
				seenRunning = true
			default:
				t.Fatalf("turn.started status = %q, want queued or running", got)
			}
			p26Timestamp(t, p27DataString(t, msg.Data, "at"))
		case "message.delta":
			p27DataKeys(t, msg.Data, []string{"turn_id", "text", "at"}, nil)
			if got := p27DataString(t, msg.Data, "turn_id"); got != turnID {
				t.Fatalf("message.delta turn_id = %q, want %q", got, turnID)
			}
			if text := p27DataString(t, msg.Data, "text"); text != "" {
				deltas.WriteString(text)
			} else {
				t.Fatalf("message.delta text is empty")
			}
			p26Timestamp(t, p27DataString(t, msg.Data, "at"))
		case "turn.finished":
			p27DataKeys(t, msg.Data,
				[]string{"turn_id", "status", "finish_reason", "error_code", "at"},
				[]string{"persisted"})
			if got := p27DataString(t, msg.Data, "turn_id"); got != turnID {
				t.Fatalf("turn.finished turn_id = %q, want %q", got, turnID)
			}
			if got := p27DataString(t, msg.Data, "status"); got != "completed" {
				t.Fatalf("turn.finished status = %q, want completed", got)
			}
			if got := p27DataString(t, msg.Data, "finish_reason"); got != "stop" {
				t.Fatalf("turn.finished finish_reason = %q, want stop", got)
			}
			if got := p27DataString(t, msg.Data, "error_code"); got != "" {
				t.Fatalf("turn.finished error_code = %q, want empty", got)
			}
			p26Timestamp(t, p27DataString(t, msg.Data, "at"))
			finished = msg
		}
	}
	if !seenQueued || !seenRunning {
		t.Fatalf("turn.started events: queued=%v running=%v, want both", seenQueued, seenRunning)
	}
	if got := deltas.String(); got != "p27 hello" {
		t.Fatalf("message.delta text = %q, want %q", got, "p27 hello")
	}
	if finished.Event == "" {
		t.Fatalf("missing turn.finished event")
	}
}

func TestP27ContractSSEToolEventFields(t *testing.T) {
	workspace := t.TempDir()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{}); err != nil {
		t.Fatalf("register file tools: %v", err)
	}
	env := newStreamContractEnvWithTools(t, &scriptedToolProvider{}, registry)

	status, _, body := env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":     "p27 tool events",
		"provider":  "openai",
		"model":     "gpt-e2e",
		"workspace": workspace,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create session = %d, want 201; body=%s", status, truncate(body))
	}
	sessID := p26String(t, p26Object(t, body), "id")
	stream := openSSE(t, env, sessID)

	status, _, body = env.requestJSON(http.MethodPost,
		"/v1/sessions/"+sessID+"/turns", map[string]any{"input": "use tools"}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("submit turn = %d, want 202; body=%s", status, truncate(body))
	}
	turnID := p26String(t, p26Object(t, body), "turn_id")

	events := p27CollectUntilFinished(t, stream, turnID)
	p27AssertMonotonicIDs(t, events)

	started := make(map[string]map[string]any)
	finished := make(map[string]map[string]any)
	for _, msg := range events {
		switch msg.Event {
		case "tool.started":
			p27DataKeys(t, msg.Data,
				[]string{"turn_id", "tool_call_id", "name", "at"}, nil)
			if got := p27DataString(t, msg.Data, "turn_id"); got != turnID {
				t.Fatalf("tool.started turn_id = %q, want %q", got, turnID)
			}
			callID := p27DataString(t, msg.Data, "tool_call_id")
			if callID == "" {
				t.Fatalf("tool.started tool_call_id is empty")
			}
			if name := p27DataString(t, msg.Data, "name"); name == "" {
				t.Fatalf("tool.started name is empty")
			}
			p26Timestamp(t, p27DataString(t, msg.Data, "at"))
			started[callID] = msg.Data
		case "tool.finished":
			p27DataKeys(t, msg.Data,
				[]string{"turn_id", "tool_call_id", "name", "status", "duration_ms", "at"},
				[]string{"error_code"})
			if got := p27DataString(t, msg.Data, "turn_id"); got != turnID {
				t.Fatalf("tool.finished turn_id = %q, want %q", got, turnID)
			}
			callID := p27DataString(t, msg.Data, "tool_call_id")
			if _, ok := started[callID]; !ok {
				t.Fatalf("tool.finished for %q arrived before tool.started", callID)
			}
			if got := p27DataString(t, msg.Data, "status"); got != "succeeded" {
				t.Fatalf("tool.finished status = %q, want succeeded", got)
			}
			if ms := p27DataInt(t, msg.Data, "duration_ms"); ms < 0 {
				t.Fatalf("tool.finished duration_ms = %d, want >= 0", ms)
			}
			p26Timestamp(t, p27DataString(t, msg.Data, "at"))
			finished[callID] = msg.Data
		}
	}
	if len(started) != 2 || len(finished) != 2 {
		t.Fatalf("tool events: started=%d finished=%d, want 2/2", len(started), len(finished))
	}
	for callID, start := range started {
		end, ok := finished[callID]
		if !ok {
			t.Fatalf("tool call %q has no tool.finished", callID)
		}
		if got, want := p27DataString(t, end, "name"), p27DataString(t, start, "name"); got != want {
			t.Fatalf("tool call %q name = %q, want %q", callID, got, want)
		}
	}
}

func TestP27ContractIdempotentReplayIdentity(t *testing.T) {
	env := newContractEnv(t)
	workspace := t.TempDir()
	payload := map[string]any{
		"title":     "p27 idempotent",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": workspace,
	}
	body := mustJSON(t, payload)
	headers := map[string]string{"Idempotency-Key": "p27-idem-key"}

	status, _, first := env.request(http.MethodPost, "/v1/sessions", body, headers)
	if status != http.StatusCreated {
		t.Fatalf("first create = %d, want 201; body=%s", status, truncate(first))
	}
	status, _, replay := env.request(http.MethodPost, "/v1/sessions", body, headers)
	if status != http.StatusCreated {
		t.Fatalf("replay create = %d, want 201; body=%s", status, truncate(replay))
	}
	if !bytes.Equal(first, replay) {
		t.Fatalf("idempotent replay body changed:\nfirst: %s\nreplay: %s",
			truncate(first), truncate(replay))
	}

	conflict := mustJSON(t, map[string]any{
		"title":     "p27 different body",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": workspace,
	})
	status, _, conflictBody := env.request(http.MethodPost, "/v1/sessions", conflict, headers)
	p26AssertError(t, status, conflictBody, http.StatusConflict, "idempotency_conflict")

	status, _, listBody := env.request(http.MethodGet, "/v1/sessions?limit=10", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list sessions = %d, want 200; body=%s", status, truncate(listBody))
	}
	list := p26Object(t, listBody)
	items := p26Array(t, list, "sessions")
	count := 0
	for _, raw := range items {
		if p26String(t, p26RawObject(t, raw), "title") == "p27 idempotent" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("idempotent replay created %d sessions, want 1", count)
	}
}

func TestP27ContractPaginationBoundaries(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p27"))
	sess := env.createSession(t)

	for i := 0; i < 2; i++ {
		status, _, body := env.requestJSON(http.MethodPost,
			"/v1/sessions/"+sess.ID+"/turns", map[string]any{"input": "page me"}, nil)
		if status != http.StatusAccepted {
			t.Fatalf("submit turn %d = %d, want 202; body=%s", i, status, truncate(body))
		}
		var submitted struct {
			TurnID string `json:"turn_id"`
		}
		decodeJSON(t, body, &submitted)
		env.waitTurnStatus(t, sess.ID, submitted.TurnID, "completed", 5*time.Second)
	}

	turnsPath := "/v1/sessions/" + sess.ID + "/turns"
	turnSeq1, turnNext := p27FirstSeq(t, env, turnsPath+"?limit=1", "turns")
	if turnNext != turnSeq1 {
		t.Fatalf("turns next_after_seq = %d, want first page seq %d", turnNext, turnSeq1)
	}
	turnSeq2, _ := p27FirstSeq(t, env, turnsPath+"?limit=1&after_seq="+p27Itoa(turnSeq1), "turns")
	if turnSeq2 <= turnSeq1 {
		t.Fatalf("turns page 2 seq = %d, want > %d", turnSeq2, turnSeq1)
	}

	messagesPath := "/v1/sessions/" + sess.ID + "/messages"
	msgSeq1, msgNext := p27FirstSeq(t, env, messagesPath+"?limit=1", "messages")
	if msgNext != msgSeq1 {
		t.Fatalf("messages next_after_seq = %d, want first page seq %d", msgNext, msgSeq1)
	}
	msgSeq2, _ := p27FirstSeq(t, env, messagesPath+"?limit=1&after_seq="+p27Itoa(msgSeq1), "messages")
	if msgSeq2 <= msgSeq1 {
		t.Fatalf("messages page 2 seq = %d, want > %d", msgSeq2, msgSeq1)
	}

	auditPath := "/v1/sessions/" + sess.ID + "/audit"
	auditSeq1, auditNext := p27FirstSeq(t, env, auditPath+"?limit=1", "events")
	if auditNext != auditSeq1 {
		t.Fatalf("audit next_after_seq = %d, want first page seq %d", auditNext, auditSeq1)
	}
	auditSeq2, _ := p27FirstSeq(t, env, auditPath+"?limit=1&after_seq="+p27Itoa(auditSeq1), "events")
	if auditSeq2 <= auditSeq1 {
		t.Fatalf("audit page 2 seq = %d, want > %d", auditSeq2, auditSeq1)
	}

	// Sessions use `next_after` (id cursor) rather than `next_after_seq`.
	second := env.createSession(t)
	status, _, body := env.request(http.MethodGet, "/v1/sessions?limit=1", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list sessions = %d, want 200; body=%s", status, truncate(body))
	}
	firstPage := p26Object(t, body)
	firstItems := p26Array(t, firstPage, "sessions")
	if len(firstItems) != 1 {
		t.Fatalf("sessions page size = %d, want 1", len(firstItems))
	}
	firstID := p26String(t, p26RawObject(t, firstItems[0]), "id")
	next, ok := firstPage["next_after"]
	if !ok {
		t.Fatalf("sessions first page is missing next_after")
	}
	var cursor string
	if err := json.Unmarshal(next, &cursor); err != nil {
		t.Fatalf("next_after is not a string: %v", err)
	}
	status, _, body = env.request(http.MethodGet,
		"/v1/sessions?limit=1&after="+cursor, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list sessions page 2 = %d, want 200; body=%s", status, truncate(body))
	}
	secondItems := p26Array(t, p26Object(t, body), "sessions")
	if len(secondItems) != 1 {
		t.Fatalf("sessions page 2 size = %d, want 1", len(secondItems))
	}
	secondID := p26String(t, p26RawObject(t, secondItems[0]), "id")
	if secondID == firstID {
		t.Fatalf("sessions page 2 repeated id %q", firstID)
	}
	ids := map[string]bool{firstID: true, secondID: true}
	if !ids[sess.ID] || !ids[second.ID] {
		t.Fatalf("sessions pages returned %v, want both %q and %q", ids, sess.ID, second.ID)
	}
}

// --- helpers -------------------------------------------------------------

func p27CollectUntilFinished(t *testing.T, stream *sseStream, turnID string) []sseMessage {
	t.Helper()
	var out []sseMessage
	for len(out) < 1000 {
		msg := stream.next(t)
		out = append(out, msg)
		if msg.Event != "turn.finished" {
			continue
		}
		if id, _ := msg.Data["turn_id"].(string); id == turnID {
			return out
		}
	}
	t.Fatalf("no turn.finished for %q after %d events", turnID, len(out))
	return nil
}

func p27AssertMonotonicIDs(t *testing.T, events []sseMessage) {
	t.Helper()
	var last int64
	for _, msg := range events {
		if msg.ID <= last {
			t.Fatalf("SSE id = %d, want > %d (event %s)", msg.ID, last, msg.Event)
		}
		last = msg.ID
	}
}

func p27DataKeys(t *testing.T, data map[string]any, required, optional []string) {
	t.Helper()
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, key := range required {
		allowed[key] = true
		if _, ok := data[key]; !ok {
			t.Fatalf("missing event field %q; got %v", key, p27DataKeyList(data))
		}
	}
	for _, key := range optional {
		allowed[key] = true
	}
	for key := range data {
		if !allowed[key] {
			t.Fatalf("unexpected event field %q; allowed fields are %v",
				key, p27DataKeysList(required, optional))
		}
	}
}

func p27DataKeysList(required, optional []string) []string {
	keys := make([]string, 0, len(required)+len(optional))
	keys = append(keys, required...)
	keys = append(keys, optional...)
	return keys
}

func p27DataKeyList(data map[string]any) []string {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	return keys
}

func p27DataString(t *testing.T, data map[string]any, key string) string {
	t.Helper()
	value, ok := data[key]
	if !ok {
		t.Fatalf("missing event field %q", key)
	}
	s, ok := value.(string)
	if !ok {
		t.Fatalf("event field %q is %T, want string", key, value)
	}
	return s
}

func p27DataInt(t *testing.T, data map[string]any, key string) int64 {
	t.Helper()
	value, ok := data[key]
	if !ok {
		t.Fatalf("missing event field %q", key)
	}
	n, ok := value.(float64)
	if !ok {
		t.Fatalf("event field %q is %T, want number", key, value)
	}
	return int64(n)
}

// p27FirstSeq fetches a list page and returns the first item's seq plus the
// page's next_after_seq cursor (0 when the field is absent).
func p27FirstSeq(t *testing.T, env *contractEnv, path, field string) (int64, int64) {
	t.Helper()
	status, _, body := env.request(http.MethodGet, path, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", path, status, truncate(body))
	}
	obj := p26Object(t, body)
	items := p26Array(t, obj, field)
	if len(items) != 1 {
		t.Fatalf("%s page size = %d, want 1", field, len(items))
	}
	first := p26Int(t, p26RawObject(t, items[0]), "seq")
	var next int64
	if raw, ok := obj["next_after_seq"]; ok {
		if err := json.Unmarshal(raw, &next); err != nil {
			t.Fatalf("next_after_seq is not an integer: %v", err)
		}
	}
	return first, next
}

func p27Itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
