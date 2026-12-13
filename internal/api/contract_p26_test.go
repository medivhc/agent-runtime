package api_test

// P26 request/response contract tests.
//
// The behavioral suite in contract_test.go checks that endpoints work. This
// file pins the wire shape instead: the exact top-level field set, JSON types,
// identifier prefixes and timestamp format for the core API. It is deliberately
// stricter than the behavioral tests so that adding or renaming a response
// field requires updating docs/api-contract.md and this file together.

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

var (
	p26SessionRequired = []string{
		"id", "title", "status", "provider", "model", "workspace",
		"created_at", "updated_at",
	}
	p26SessionOptional = []string{
		"system_prompt", "client_id", "parent_session", "metadata",
		"completed_at", "usage",
	}
	p26TurnRequired = []string{
		"id", "session_id", "seq", "status", "input", "queued_at",
	}
	p26TurnOptional = []string{
		"finish_reason", "error_code", "error_message", "started_at", "finished_at",
	}
	p26MessageRequired = []string{
		"id", "session_id", "seq", "role", "content", "created_at",
	}
	p26MessageOptional = []string{
		"turn_id", "name", "tool_call_id", "tool_calls",
	}
	p26AuditRequired = []string{"seq", "ts", "actor", "action", "outcome", "detail"}
	p26AuditOptional = []string{"session_id", "turn_id", "tool_call_id", "target"}
)

func TestP26ContractHealthAndVersion(t *testing.T) {
	env := newContractEnv(t)

	t.Run("healthz", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet, "/v1/healthz", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /v1/healthz = %d, want 200; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		obj := p26Object(t, body)
		p26Keys(t, obj, []string{"status"}, nil)
		if got := p26String(t, obj, "status"); got != "ok" {
			t.Fatalf("healthz.status = %q, want %q", got, "ok")
		}
	})

	t.Run("version", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet, "/v1/version", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /v1/version = %d, want 200; body=%s", status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		obj := p26Object(t, body)
		p26Keys(t, obj,
			[]string{"version", "commit", "build_date", "schema_version"}, nil)
		p26String(t, obj, "version")
		p26String(t, obj, "commit")
		p26String(t, obj, "build_date")
		if n := p26Int(t, obj, "schema_version"); n < 1 {
			t.Fatalf("version.schema_version = %d, want >= 1", n)
		}
	})
}

func TestP26ContractCreateSession(t *testing.T) {
	env := newContractEnv(t)
	workspace := t.TempDir()

	status, hdr, body := env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":         "p26 contract",
		"provider":      "openai",
		"model":         "gpt-contract",
		"system_prompt": "answer tersely",
		"workspace":     workspace,
		"metadata":      map[string]any{"source": "p26", "attempt": 1},
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("POST /v1/sessions = %d, want 201; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)

	obj := p26Object(t, body)
	p26Keys(t, obj, p26SessionRequired, p26SessionOptional)

	if id := p26String(t, obj, "id"); !strings.HasPrefix(id, "ses_") {
		t.Fatalf("session.id = %q, want ses_ prefix", id)
	}
	want := map[string]string{
		"title":         "p26 contract",
		"provider":      "openai",
		"model":         "gpt-contract",
		"system_prompt": "answer tersely",
		"workspace":     workspace,
		"status":        "idle",
	}
	for field, value := range want {
		if got := p26String(t, obj, field); got != value {
			t.Fatalf("session.%s = %q, want %q", field, got, value)
		}
	}
	if got := p26String(t, obj, "client_id"); got == "" {
		t.Fatalf("session.client_id is empty; expected the authenticated client identity")
	}
	meta := p26RawObject(t, obj["metadata"])
	if got := p26String(t, meta, "source"); got != "p26" {
		t.Fatalf("session.metadata.source = %q, want p26", got)
	}
	p26Timestamp(t, p26String(t, obj, "created_at"))
	p26Timestamp(t, p26String(t, obj, "updated_at"))

	// Request-side contract: unknown fields are rejected by strict decoding.
	status, _, body = env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": workspace,
		"bogus":     true,
	}, nil)
	p26AssertError(t, status, body, http.StatusBadRequest, "invalid_request")

	// Required fields are enforced with the same error code.
	status, _, body = env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"model":     "gpt-contract",
		"workspace": workspace,
	}, nil)
	p26AssertError(t, status, body, http.StatusBadRequest, "invalid_request")
}

func TestP26ContractSessionDetailAndList(t *testing.T) {
	env := newContractEnv(t)
	sess := env.createSession(t)

	status, hdr, body := env.request(http.MethodGet, "/v1/sessions/"+sess.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/sessions/{id} = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	obj := p26Object(t, body)
	p26Keys(t, obj, p26SessionRequired, p26SessionOptional)
	if got := p26String(t, obj, "id"); got != sess.ID {
		t.Fatalf("session.id = %q, want %q", got, sess.ID)
	}
	usage, ok := obj["usage"]
	if !ok {
		t.Fatalf("GET /v1/sessions/{id} is missing usage: %s", truncate(body))
	}
	usageObj := p26RawObject(t, usage)
	p26Keys(t, usageObj, []string{
		"prompt_tokens", "completion_tokens", "cached_tokens",
		"reasoning_tokens", "total_tokens", "cost_usd",
	}, nil)
	for _, field := range []string{
		"prompt_tokens", "completion_tokens", "cached_tokens",
		"reasoning_tokens", "total_tokens",
	} {
		if n := p26Int(t, usageObj, field); n < 0 {
			t.Fatalf("usage.%s = %d, want >= 0", field, n)
		}
	}
	if v := p26Number(t, usageObj, "cost_usd"); v < 0 {
		t.Fatalf("usage.cost_usd = %v, want >= 0", v)
	}

	status, hdr, body = env.request(http.MethodGet, "/v1/sessions?limit=1", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/sessions?limit=1 = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	list := p26Object(t, body)
	p26Keys(t, list, []string{"sessions"}, []string{"next_after"})
	items := p26Array(t, list, "sessions")
	if len(items) != 1 {
		t.Fatalf("sessions length = %d, want 1", len(items))
	}
	item := p26RawObject(t, items[0])
	p26Keys(t, item, p26SessionRequired, p26SessionOptional)
	if next, ok := list["next_after"]; ok {
		var cursor string
		if err := json.Unmarshal(next, &cursor); err != nil {
			t.Fatalf("next_after is not a string: %v", err)
		}
		if cursor != p26String(t, item, "id") {
			t.Fatalf("next_after = %q, want last item id %q", cursor, p26String(t, item, "id"))
		}
	}

	status, _, body = env.request(http.MethodGet, "/v1/sessions?status=not-a-status", nil, nil)
	p26AssertError(t, status, body, http.StatusBadRequest, "invalid_request")
}

func TestP26ContractTurnSubmitAndList(t *testing.T) {
	env := newContractEnv(t)
	sess := env.createSession(t)

	path := "/v1/sessions/" + sess.ID + "/turns"
	status, hdr, body := env.requestJSON(http.MethodPost, path, map[string]any{
		"input": "hello contract",
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST %s = %d, want 202; body=%s", path, status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	submitted := p26Object(t, body)
	p26Keys(t, submitted, []string{"turn_id", "status", "queue_position"}, nil)
	turnID := p26String(t, submitted, "turn_id")
	if !strings.HasPrefix(turnID, "turn_") {
		t.Fatalf("turn_id = %q, want turn_ prefix", turnID)
	}
	if got := p26String(t, submitted, "status"); got != "queued" {
		t.Fatalf("submit.status = %q, want queued", got)
	}
	if pos := p26Int(t, submitted, "queue_position"); pos < 0 {
		t.Fatalf("queue_position = %d, want >= 0", pos)
	}

	status, hdr, body = env.request(http.MethodGet, path+"?limit=1", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s?limit=1 = %d, want 200; body=%s", path, status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	list := p26Object(t, body)
	p26Keys(t, list, []string{"turns"}, []string{"next_after_seq"})
	items := p26Array(t, list, "turns")
	if len(items) != 1 {
		t.Fatalf("turns length = %d, want 1", len(items))
	}
	turn := p26RawObject(t, items[0])
	p26Keys(t, turn, p26TurnRequired, p26TurnOptional)
	if got := p26String(t, turn, "id"); got != turnID {
		t.Fatalf("turn.id = %q, want %q", got, turnID)
	}
	if got := p26String(t, turn, "session_id"); got != sess.ID {
		t.Fatalf("turn.session_id = %q, want %q", got, sess.ID)
	}
	if seq := p26Int(t, turn, "seq"); seq < 1 {
		t.Fatalf("turn.seq = %d, want >= 1", seq)
	}
	switch got := p26String(t, turn, "status"); got {
	case "queued", "running", "completed", "failed", "cancelled", "interrupted":
	default:
		t.Fatalf("turn.status = %q, want a documented turn status", got)
	}
	if got := p26String(t, turn, "input"); got != "hello contract" {
		t.Fatalf("turn.input = %q, want %q", got, "hello contract")
	}
	p26Timestamp(t, p26String(t, turn, "queued_at"))
	for _, field := range []string{"started_at", "finished_at"} {
		if _, ok := turn[field]; ok {
			p26Timestamp(t, p26String(t, turn, field))
		}
	}
	if next, ok := list["next_after_seq"]; ok {
		var cursor int64
		if err := json.Unmarshal(next, &cursor); err != nil {
			t.Fatalf("next_after_seq is not an integer: %v", err)
		}
		if cursor != p26Int(t, turn, "seq") {
			t.Fatalf("next_after_seq = %d, want last turn seq %d", cursor, p26Int(t, turn, "seq"))
		}
	}

	status, _, body = env.requestJSON(http.MethodPost, path, map[string]any{
		"input": "hello", "bogus": 1,
	}, nil)
	p26AssertError(t, status, body, http.StatusBadRequest, "invalid_request")
}

func TestP26ContractMessages(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p26 ", "hello"))
	sess := env.createSession(t)

	path := "/v1/sessions/" + sess.ID + "/turns"
	status, _, body := env.requestJSON(http.MethodPost, path, map[string]any{
		"input": "say hello",
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST %s = %d, want 202; body=%s", path, status, truncate(body))
	}
	var submitted struct {
		TurnID string `json:"turn_id"`
	}
	decodeJSON(t, body, &submitted)
	env.waitTurnStatus(t, sess.ID, submitted.TurnID, "completed", 5*time.Second)

	status, hdr, body := env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/messages?after_seq=0", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET messages = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	list := p26Object(t, body)
	p26Keys(t, list, []string{"messages"}, []string{"next_after_seq"})
	items := p26Array(t, list, "messages")
	if len(items) < 2 {
		t.Fatalf("messages length = %d, want at least user+assistant", len(items))
	}
	roles := make(map[string]bool)
	var lastSeq int64
	for _, raw := range items {
		msg := p26RawObject(t, raw)
		p26Keys(t, msg, p26MessageRequired, p26MessageOptional)
		seq := p26Int(t, msg, "seq")
		if seq <= lastSeq {
			t.Fatalf("message seq = %d, want strictly increasing after %d", seq, lastSeq)
		}
		lastSeq = seq
		role := p26String(t, msg, "role")
		switch role {
		case "system", "user", "assistant", "tool":
		default:
			t.Fatalf("message.role = %q, want a documented role", role)
		}
		roles[role] = true
		p26String(t, msg, "content")
		p26Timestamp(t, p26String(t, msg, "created_at"))
		if rawCalls, ok := msg["tool_calls"]; ok {
			var calls []json.RawMessage
			if err := json.Unmarshal(rawCalls, &calls); err != nil {
				t.Fatalf("message.tool_calls is not an array: %v", err)
			}
		}
	}
	if !roles["user"] || !roles["assistant"] {
		t.Fatalf("message roles = %v, want both user and assistant", roles)
	}
}

func TestP26ContractAuditListAndVerify(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("audit"))
	sess := env.createSession(t)

	path := "/v1/sessions/" + sess.ID + "/turns"
	status, _, body := env.requestJSON(http.MethodPost, path, map[string]any{
		"input": "audit me",
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST %s = %d, want 202; body=%s", path, status, truncate(body))
	}
	var submitted struct {
		TurnID string `json:"turn_id"`
	}
	decodeJSON(t, body, &submitted)
	env.waitTurnStatus(t, sess.ID, submitted.TurnID, "completed", 5*time.Second)

	status, hdr, body := env.request(http.MethodGet,
		"/v1/sessions/"+sess.ID+"/audit?limit=20", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET audit = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	list := p26Object(t, body)
	p26Keys(t, list, []string{"events"}, []string{"next_after_seq"})
	items := p26Array(t, list, "events")
	if len(items) == 0 {
		t.Fatalf("audit events is empty after session create + turn")
	}
	var lastSeq int64
	seenCreate := false
	for _, raw := range items {
		ev := p26RawObject(t, raw)
		p26Keys(t, ev, p26AuditRequired, p26AuditOptional)
		seq := p26Int(t, ev, "seq")
		if seq <= lastSeq {
			t.Fatalf("audit seq = %d, want strictly increasing after %d", seq, lastSeq)
		}
		lastSeq = seq
		p26Timestamp(t, p26String(t, ev, "ts"))
		if p26String(t, ev, "actor") == "" {
			t.Fatalf("audit.actor is empty: %s", truncate(raw))
		}
		action := p26String(t, ev, "action")
		if action == "" {
			t.Fatalf("audit.action is empty: %s", truncate(raw))
		}
		if p26String(t, ev, "outcome") == "" {
			t.Fatalf("audit.outcome is empty: %s", truncate(raw))
		}
		if !json.Valid(ev["detail"]) {
			t.Fatalf("audit.detail is not valid JSON: %s", truncate(raw))
		}
		if action == "session.create" {
			seenCreate = true
		}
	}
	if !seenCreate {
		t.Fatalf("audit events do not contain session.create")
	}

	status, hdr, body = env.request(http.MethodGet, "/v1/audit/verify", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/audit/verify = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	verify := p26Object(t, body)
	p26Keys(t, verify, []string{"ok", "checked", "broken_seq", "reason"}, nil)
	if !p26Bool(t, verify, "ok") {
		t.Fatalf("audit verify ok = false: %s", truncate(body))
	}
	if n := p26Int(t, verify, "checked"); n < 1 {
		t.Fatalf("audit verify checked = %d, want >= 1", n)
	}
	if n := p26Int(t, verify, "broken_seq"); n != 0 {
		t.Fatalf("audit verify broken_seq = %d, want 0", n)
	}
	p26String(t, verify, "reason")
}

func TestP26ContractCancelAndComplete(t *testing.T) {
	env := newContractEnv(t)
	sess := env.createSession(t)

	status, hdr, body := env.request(http.MethodPost,
		"/v1/sessions/"+sess.ID+"/cancel", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("POST cancel = %d, want 200; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	cancel := p26Object(t, body)
	p26Keys(t, cancel, []string{"cancelled_turns"}, nil)
	if n := p26Int(t, cancel, "cancelled_turns"); n < 0 {
		t.Fatalf("cancelled_turns = %d, want >= 0", n)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		status, hdr, body = env.request(http.MethodPost,
			"/v1/sessions/"+sess.ID+"/complete", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("complete attempt %d = %d, want 200; body=%s", attempt, status, truncate(body))
		}
		assertJSONContentType(t, hdr)
		obj := p26Object(t, body)
		p26Keys(t, obj, p26SessionRequired, p26SessionOptional)
		if got := p26String(t, obj, "status"); got != "completed" {
			t.Fatalf("complete attempt %d status = %q, want completed", attempt, got)
		}
		completedAt, ok := obj["completed_at"]
		if !ok {
			t.Fatalf("complete attempt %d is missing completed_at", attempt)
		}
		var ts string
		if err := json.Unmarshal(completedAt, &ts); err != nil {
			t.Fatalf("completed_at is not a string: %v", err)
		}
		p26Timestamp(t, ts)
	}

	status, _, body = env.requestJSON(http.MethodPost,
		"/v1/sessions/"+sess.ID+"/turns", map[string]any{"input": "too late"}, nil)
	p26AssertError(t, status, body, http.StatusConflict, "session_terminal")
}

func TestP26ContractErrorEnvelopeAndRouting(t *testing.T) {
	env := newContractEnv(t)

	t.Run("unknown session", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions/ses_p26_missing", nil, nil)
		p26AssertError(t, status, body, http.StatusNotFound, "session_not_found")
	})
	t.Run("unknown route", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/p26-unknown", nil, nil)
		p26AssertError(t, status, body, http.StatusNotFound, "not_found")
	})
	t.Run("method not allowed", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodDelete, "/v1/healthz", nil, nil)
		p26AssertError(t, status, body, http.StatusMethodNotAllowed, "method_not_allowed")
		if allow := hdr.Get("Allow"); !strings.Contains(allow, http.MethodGet) {
			t.Fatalf("Allow = %q, want it to contain GET", allow)
		}
	})
	t.Run("invalid pagination", func(t *testing.T) {
		status, _, body := env.request(http.MethodGet, "/v1/sessions?limit=not-a-number", nil, nil)
		p26AssertError(t, status, body, http.StatusBadRequest, "invalid_request")
	})
}

// p26Object decodes a JSON object into raw fields so shape assertions do not
// silently coerce numbers or drop unknown keys.
func p26Object(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("decode JSON object %q: %v", truncate(body), err)
	}
	if obj == nil {
		t.Fatalf("expected a JSON object, got %q", truncate(body))
	}
	return obj
}

func p26RawObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("decode nested JSON object %q: %v", truncate(raw), err)
	}
	if obj == nil {
		t.Fatalf("expected a nested JSON object, got %q", truncate(raw))
	}
	return obj
}

// p26Keys asserts that every required key is present and that no field outside
// required+optional is returned.
func p26Keys(t *testing.T, obj map[string]json.RawMessage, required, optional []string) {
	t.Helper()
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, key := range required {
		allowed[key] = true
		if _, ok := obj[key]; !ok {
			t.Errorf("missing field %q; got %v", key, p26KeyList(obj))
		}
	}
	for _, key := range optional {
		allowed[key] = true
	}
	for key := range obj {
		if !allowed[key] {
			t.Errorf("unexpected field %q; allowed fields are %v", key, p26KeyList(obj))
		}
	}
}

func p26KeyList(obj map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func p26String(t *testing.T, obj map[string]json.RawMessage, key string) string {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing field %q", key)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("field %q is not a string: %v", key, err)
	}
	return value
}

func p26Int(t *testing.T, obj map[string]json.RawMessage, key string) int64 {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing field %q", key)
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("field %q is not an integer: %v", key, err)
	}
	return value
}

func p26Number(t *testing.T, obj map[string]json.RawMessage, key string) float64 {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing field %q", key)
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("field %q is not a number: %v", key, err)
	}
	return value
}

func p26Bool(t *testing.T, obj map[string]json.RawMessage, key string) bool {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing field %q", key)
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("field %q is not a boolean: %v", key, err)
	}
	return value
}

func p26Array(t *testing.T, obj map[string]json.RawMessage, key string) []json.RawMessage {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing field %q", key)
	}
	var value []json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("field %q is not an array: %v", key, err)
	}
	return value
}

func p26Timestamp(t *testing.T, value string) {
	t.Helper()
	assertRFC3339Nano(t, value)
}

func p26AssertError(t *testing.T, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", status, wantStatus, truncate(body))
	}
	obj := p26Object(t, body)
	p26Keys(t, obj, []string{"error"}, nil)
	errObj := p26RawObject(t, obj["error"])
	p26Keys(t, errObj, []string{"code", "message", "retryable"}, nil)
	if got := p26String(t, errObj, "code"); got != wantCode {
		t.Fatalf("error.code = %q, want %q; body=%s", got, wantCode, truncate(body))
	}
	if got := p26String(t, errObj, "message"); got == "" {
		t.Fatalf("error.message is empty; body=%s", truncate(body))
	}
	p26Bool(t, errObj, "retryable")
}
