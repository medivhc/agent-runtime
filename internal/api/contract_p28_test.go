package api_test

// P28 cross-endpoint contract matrix.
//
// P26 pinned the wire shape of each REST resource and P27 pinned SSE, idempotent
// replay and a first/second page cursor. This iteration adds a table-driven
// matrix that makes endpoint coverage explicit and closes the remaining
// boundary gaps:
//
//   - success status, JSON content type and top-level field set for 12 routes;
//   - the standard error envelope across 401/400/404/405/409/413 and every
//     session-scoped route;
//   - terminal pagination pages, short-page cursor omission and limit=0/limit
//     larger than the result set for turns/messages/audit/sessions.
//
// Adding or renaming a top-level field still requires updating this file and
// docs/api-contract.md together.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestP28ContractEndpointMatrix(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p28 ", "hello"))
	base := env.createSession(t)

	// Complete one turn so turns/messages/audit are non-empty.
	status, _, body := env.requestJSON(http.MethodPost,
		"/v1/sessions/"+base.ID+"/turns", map[string]any{"input": "matrix"}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("submit turn = %d, want 202; body=%s", status, truncate(body))
	}
	var submitted turnResponse
	decodeJSON(t, body, &submitted)
	env.waitTurnStatus(t, base.ID, submitted.TurnID, "completed", 5*time.Second)

	submitSess := env.createSession(t)
	cancelSess := env.createSession(t)
	completeSess := env.createSession(t)

	cases := []struct {
		name       string
		method     string
		path       string
		payload    any
		wantStatus int
		required   []string
		optional   []string
	}{
		{
			name: "healthz", method: http.MethodGet, path: "/v1/healthz",
			wantStatus: http.StatusOK,
			required:   []string{"status"},
		},
		{
			name: "version", method: http.MethodGet, path: "/v1/version",
			wantStatus: http.StatusOK,
			required:   []string{"version", "commit", "build_date", "schema_version"},
		},
		{
			name: "create session", method: http.MethodPost, path: "/v1/sessions",
			payload: map[string]any{
				"title":     "p28 matrix",
				"provider":  "openai",
				"model":     "gpt-contract",
				"workspace": t.TempDir(),
			},
			wantStatus: http.StatusCreated,
			required:   p26SessionRequired,
			optional:   p26SessionOptional,
		},
		{
			name: "get session", method: http.MethodGet, path: "/v1/sessions/" + base.ID,
			wantStatus: http.StatusOK,
			required:   p26SessionRequired,
			optional:   p26SessionOptional,
		},
		{
			name: "list sessions", method: http.MethodGet, path: "/v1/sessions?limit=1",
			wantStatus: http.StatusOK,
			required:   []string{"sessions"},
			optional:   []string{"next_after"},
		},
		{
			name: "submit turn", method: http.MethodPost,
			path:       "/v1/sessions/" + submitSess.ID + "/turns",
			payload:    map[string]any{"input": "queued by matrix"},
			wantStatus: http.StatusAccepted,
			required:   []string{"turn_id", "status", "queue_position"},
		},
		{
			name: "list turns", method: http.MethodGet,
			path:       "/v1/sessions/" + base.ID + "/turns",
			wantStatus: http.StatusOK,
			required:   []string{"turns"},
			optional:   []string{"next_after_seq"},
		},
		{
			name: "list messages", method: http.MethodGet,
			path:       "/v1/sessions/" + base.ID + "/messages",
			wantStatus: http.StatusOK,
			required:   []string{"messages"},
			optional:   []string{"next_after_seq"},
		},
		{
			name: "list audit", method: http.MethodGet,
			path:       "/v1/sessions/" + base.ID + "/audit",
			wantStatus: http.StatusOK,
			required:   []string{"events"},
			optional:   []string{"next_after_seq"},
		},
		{
			name: "audit verify", method: http.MethodGet, path: "/v1/audit/verify",
			wantStatus: http.StatusOK,
			required:   []string{"ok", "checked", "broken_seq", "reason"},
		},
		{
			name: "cancel", method: http.MethodPost,
			path:       "/v1/sessions/" + cancelSess.ID + "/cancel",
			wantStatus: http.StatusOK,
			required:   []string{"cancelled_turns"},
		},
		{
			name: "complete", method: http.MethodPost,
			path:       "/v1/sessions/" + completeSess.ID + "/complete",
			wantStatus: http.StatusOK,
			required:   p26SessionRequired,
			optional:   p26SessionOptional,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				status int
				hdr    http.Header
				body   []byte
			)
			if tc.payload != nil {
				status, hdr, body = env.requestJSON(tc.method, tc.path, tc.payload, nil)
			} else {
				status, hdr, body = env.request(tc.method, tc.path, nil, nil)
			}
			if status != tc.wantStatus {
				t.Fatalf("%s %s = %d, want %d; body=%s",
					tc.method, tc.path, status, tc.wantStatus, truncate(body))
			}
			assertJSONContentType(t, hdr)
			p26Keys(t, p26Object(t, body), tc.required, tc.optional)
		})
	}
}

func TestP28ContractErrorMatrix(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p28err"))
	base := env.createSession(t)
	missing := "ses_p28_missing"

	t.Run("unauthorized", func(t *testing.T) {
		status, hdr, body := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "")
		p28AssertErrorJSON(t, status, hdr, body, http.StatusUnauthorized, "unauthorized")
	})

	t.Run("session scoped not found", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
		}{
			{"get session", http.MethodGet, "/v1/sessions/" + missing},
			{"list turns", http.MethodGet, "/v1/sessions/" + missing + "/turns"},
			{"list messages", http.MethodGet, "/v1/sessions/" + missing + "/messages"},
			{"list audit", http.MethodGet, "/v1/sessions/" + missing + "/audit"},
			{"cancel", http.MethodPost, "/v1/sessions/" + missing + "/cancel"},
			{"complete", http.MethodPost, "/v1/sessions/" + missing + "/complete"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, hdr, body := env.request(tc.method, tc.path, nil, nil)
				p28AssertErrorJSON(t, status, hdr, body, http.StatusNotFound, "session_not_found")
			})
		}
	})

	t.Run("invalid request", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			body   []byte
		}{
			{"malformed json", http.MethodPost, "/v1/sessions", []byte(`{`)},
			{"unknown field", http.MethodPost, "/v1/sessions", []byte(`{"bogus":true}`)},
			{"sessions limit", http.MethodGet, "/v1/sessions?limit=abc", nil},
			{"sessions status", http.MethodGet, "/v1/sessions?status=bogus", nil},
			{"turns after_seq", http.MethodGet, "/v1/sessions/" + base.ID + "/turns?after_seq=abc", nil},
			{"turns limit", http.MethodGet, "/v1/sessions/" + base.ID + "/turns?limit=abc", nil},
			{"messages after_seq", http.MethodGet, "/v1/sessions/" + base.ID + "/messages?after_seq=abc", nil},
			{"messages limit", http.MethodGet, "/v1/sessions/" + base.ID + "/messages?limit=abc", nil},
			{"audit after_seq", http.MethodGet, "/v1/sessions/" + base.ID + "/audit?after_seq=abc", nil},
			{"audit limit", http.MethodGet, "/v1/sessions/" + base.ID + "/audit?limit=abc", nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, hdr, body := env.request(tc.method, tc.path, tc.body, nil)
				p28AssertErrorJSON(t, status, hdr, body, http.StatusBadRequest, "invalid_request")
			})
		}
	})

	t.Run("unknown sessions cursor", func(t *testing.T) {
		status, hdr, body := env.request(http.MethodGet,
			"/v1/sessions?after=ses_p28_unknown_cursor", nil, nil)
		p28AssertErrorJSON(t, status, hdr, body, http.StatusNotFound, "session_not_found")
	})

	t.Run("method not allowed", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			allow  []string
		}{
			{"healthz", http.MethodDelete, "/v1/healthz", []string{http.MethodGet}},
			{"sessions", http.MethodPut, "/v1/sessions", []string{http.MethodGet, http.MethodPost}},
			{"session detail", http.MethodDelete, "/v1/sessions/" + base.ID, []string{http.MethodGet}},
			{"audit verify", http.MethodPost, "/v1/audit/verify", []string{http.MethodGet}},
			{"events", http.MethodPost, "/v1/sessions/" + base.ID + "/events", []string{http.MethodGet}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, hdr, body := env.request(tc.method, tc.path, nil, nil)
				p28AssertErrorJSON(t, status, hdr, body, http.StatusMethodNotAllowed, "method_not_allowed")
				allow := hdr.Get("Allow")
				if allow == "" {
					t.Fatalf("%s %s: missing Allow header", tc.method, tc.path)
				}
				for _, method := range tc.allow {
					if !strings.Contains(allow, method) {
						t.Fatalf("Allow = %q, want it to contain %s", allow, method)
					}
				}
			})
		}
	})

	t.Run("payload too large", func(t *testing.T) {
		large := []byte(`{"title":"` + strings.Repeat("x", contractMaxBody) + `"}`)
		status, hdr, body := env.request(http.MethodPost, "/v1/sessions", large, nil)
		p28AssertErrorJSON(t, status, hdr, body, http.StatusRequestEntityTooLarge, "payload_too_large")
	})

	t.Run("idempotency conflict", func(t *testing.T) {
		headers := map[string]string{"Idempotency-Key": "p28-idem-conflict"}
		first := mustJSON(t, map[string]any{
			"title": "p28 first", "provider": "openai",
			"model": "gpt-contract", "workspace": t.TempDir(),
		})
		status, _, body := env.request(http.MethodPost, "/v1/sessions", first, headers)
		if status != http.StatusCreated {
			t.Fatalf("first create = %d, want 201; body=%s", status, truncate(body))
		}
		second := mustJSON(t, map[string]any{
			"title": "p28 second", "provider": "openai",
			"model": "gpt-contract", "workspace": t.TempDir(),
		})
		status, hdr, body := env.request(http.MethodPost, "/v1/sessions", second, headers)
		p28AssertErrorJSON(t, status, hdr, body, http.StatusConflict, "idempotency_conflict")
	})

	t.Run("session terminal", func(t *testing.T) {
		sess := env.createSession(t)
		status, _, body := env.request(http.MethodPost,
			"/v1/sessions/"+sess.ID+"/complete", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("complete = %d, want 200; body=%s", status, truncate(body))
		}
		status, hdr, body := env.requestJSON(http.MethodPost,
			"/v1/sessions/"+sess.ID+"/turns", map[string]any{"input": "too late"}, nil)
		p28AssertErrorJSON(t, status, hdr, body, http.StatusConflict, "session_terminal")
	})
}

func TestP28ContractPaginationBoundaries(t *testing.T) {
	env := newStreamContractEnv(t, newRecordingProvider("p28 ", "hello"))
	sess := env.createSession(t)

	for i := 0; i < 2; i++ {
		status, _, body := env.requestJSON(http.MethodPost,
			"/v1/sessions/"+sess.ID+"/turns",
			map[string]any{"input": fmt.Sprintf("page turn %d", i)}, nil)
		if status != http.StatusAccepted {
			t.Fatalf("submit turn %d = %d, want 202; body=%s", i, status, truncate(body))
		}
		var submitted turnResponse
		decodeJSON(t, body, &submitted)
		env.waitTurnStatus(t, sess.ID, submitted.TurnID, "completed", 5*time.Second)
	}

	sessionPath := "/v1/sessions/" + sess.ID
	t.Run("turns", func(t *testing.T) {
		p28NestedPagination(t, env, sessionPath+"/turns", "turns")
	})
	t.Run("messages", func(t *testing.T) {
		p28NestedPagination(t, env, sessionPath+"/messages", "messages")
	})
	t.Run("audit", func(t *testing.T) {
		p28NestedPagination(t, env, sessionPath+"/audit", "events")
	})
	t.Run("sessions", func(t *testing.T) {
		env.createSession(t)
		env.createSession(t)
		p28SessionPagination(t, env)
	})
}

// p28AssertErrorJSON asserts both the HTTP status/code and that the error body
// is served as JSON, which the error envelope contract requires.
func p28AssertErrorJSON(t *testing.T, status int, hdr http.Header, body []byte,
	wantStatus int, wantCode string) {
	t.Helper()
	assertJSONContentType(t, hdr)
	p26AssertError(t, status, body, wantStatus, wantCode)
}

func p28NestedPage(t *testing.T, env *contractEnv, path, field string) (
	items []map[string]json.RawMessage, nextSeq int64, hasNext bool) {
	t.Helper()
	status, hdr, body := env.request(http.MethodGet, path, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", path, status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	obj := p26Object(t, body)
	for _, raw := range p26Array(t, obj, field) {
		items = append(items, p26RawObject(t, raw))
	}
	if raw, ok := obj["next_after_seq"]; ok {
		if err := json.Unmarshal(raw, &nextSeq); err != nil {
			t.Fatalf("GET %s: next_after_seq is not an integer: %v", path, err)
		}
		hasNext = true
	}
	return items, nextSeq, hasNext
}

func p28Seq(t *testing.T, item map[string]json.RawMessage) int64 {
	t.Helper()
	return p26Int(t, item, "seq")
}

func p28NestedPagination(t *testing.T, env *contractEnv, basePath, field string) {
	t.Helper()

	all, _, hasNext := p28NestedPage(t, env, basePath, field)
	total := len(all)
	if total < 2 {
		t.Fatalf("%s total = %d, want >= 2 for pagination", field, total)
	}
	if hasNext {
		t.Fatalf("%s default page returned next_after_seq without an explicit limit", field)
	}

	first, cursor, ok := p28NestedPage(t, env, basePath+"?limit=1", field)
	if !ok || len(first) != 1 {
		t.Fatalf("%s limit=1: items=%d cursor=%v, want 1 full page", field, len(first), ok)
	}
	if want := p28Seq(t, first[0]); cursor != want {
		t.Fatalf("%s first next_after_seq = %d, want item seq %d", field, cursor, want)
	}

	second, _, _ := p28NestedPage(t, env,
		fmt.Sprintf("%s?limit=1&after_seq=%d", basePath, cursor), field)
	if len(second) != 1 {
		t.Fatalf("%s page 2 items = %d, want 1", field, len(second))
	}
	if got := p28Seq(t, second[0]); got <= cursor {
		t.Fatalf("%s page 2 seq = %d, want > %d", field, got, cursor)
	}

	last := p28Seq(t, all[total-1])
	empty, next, has := p28NestedPage(t, env,
		fmt.Sprintf("%s?limit=1&after_seq=%d", basePath, last), field)
	if len(empty) != 0 || has || next != 0 {
		t.Fatalf("%s terminal page: items=%d next=%d has=%v, want empty without cursor",
			field, len(empty), next, has)
	}

	beyond := last + 1000
	empty, _, has = p28NestedPage(t, env,
		fmt.Sprintf("%s?limit=1&after_seq=%d", basePath, beyond), field)
	if len(empty) != 0 || has {
		t.Fatalf("%s after_seq=%d: items=%d has=%v, want empty without cursor",
			field, beyond, len(empty), has)
	}

	large, _, has := p28NestedPage(t, env, basePath+"?limit=10000", field)
	if len(large) != total || has {
		t.Fatalf("%s limit=10000: items=%d has=%v, want %d without cursor",
			field, len(large), has, total)
	}

	zero, _, has := p28NestedPage(t, env, basePath+"?limit=0", field)
	if len(zero) != total || has {
		t.Fatalf("%s limit=0: items=%d has=%v, want %d without cursor (unbounded)",
			field, len(zero), has, total)
	}

	// Walk one item at a time and prove the cursor never repeats or skips.
	seen := make(map[int64]bool, total)
	after := int64(0)
	for page := 0; ; page++ {
		if page > total+1 {
			t.Fatalf("%s pagination did not terminate after %d pages", field, page)
		}
		items, cur, more := p28NestedPage(t, env,
			fmt.Sprintf("%s?limit=1&after_seq=%d", basePath, after), field)
		if len(items) == 0 {
			if more {
				t.Fatalf("%s empty page reported a cursor", field)
			}
			break
		}
		if len(items) != 1 {
			t.Fatalf("%s limit=1 returned %d items", field, len(items))
		}
		seq := p28Seq(t, items[0])
		if seen[seq] {
			t.Fatalf("%s seq %d repeated across pages", field, seq)
		}
		seen[seq] = true
		if !more {
			break
		}
		after = cur
	}
	if len(seen) != total {
		t.Fatalf("%s walked %d items, want %d", field, len(seen), total)
	}

	status, hdr, body := env.request(http.MethodGet, basePath+"?after_seq=abc", nil, nil)
	p28AssertErrorJSON(t, status, hdr, body, http.StatusBadRequest, "invalid_request")
	status, hdr, body = env.request(http.MethodGet, basePath+"?limit=abc", nil, nil)
	p28AssertErrorJSON(t, status, hdr, body, http.StatusBadRequest, "invalid_request")
}

func p28SessionPage(t *testing.T, env *contractEnv, path string) (
	items []map[string]json.RawMessage, next string, hasNext bool) {
	t.Helper()
	status, hdr, body := env.request(http.MethodGet, path, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", path, status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	obj := p26Object(t, body)
	for _, raw := range p26Array(t, obj, "sessions") {
		items = append(items, p26RawObject(t, raw))
	}
	if raw, ok := obj["next_after"]; ok {
		if err := json.Unmarshal(raw, &next); err != nil {
			t.Fatalf("GET %s: next_after is not a string: %v", path, err)
		}
		hasNext = true
	}
	return items, next, hasNext
}

func p28SessionPagination(t *testing.T, env *contractEnv) {
	t.Helper()
	base := "/v1/sessions"

	all, _, hasNext := p28SessionPage(t, env, base)
	total := len(all)
	if total < 3 {
		t.Fatalf("sessions total = %d, want >= 3", total)
	}
	if hasNext {
		t.Fatalf("default sessions page returned next_after without an explicit limit")
	}

	first, cursor, ok := p28SessionPage(t, env, base+"?limit=1")
	if !ok || len(first) != 1 {
		t.Fatalf("sessions limit=1: items=%d cursor=%v, want 1 full page", len(first), ok)
	}
	if want := p26String(t, first[0], "id"); cursor != want {
		t.Fatalf("sessions first next_after = %q, want item id %q", cursor, want)
	}

	second, _, _ := p28SessionPage(t, env, base+"?limit=1&after="+cursor)
	if len(second) != 1 {
		t.Fatalf("sessions page 2 items = %d, want 1", len(second))
	}
	if got := p26String(t, second[0], "id"); got == cursor {
		t.Fatalf("sessions page 2 repeated cursor %q", cursor)
	}

	lastID := p26String(t, all[total-1], "id")
	empty, _, has := p28SessionPage(t, env, base+"?limit=1&after="+lastID)
	if len(empty) != 0 || has {
		t.Fatalf("sessions terminal page: items=%d has=%v, want empty without cursor",
			len(empty), has)
	}

	seen := make(map[string]bool, total)
	after := ""
	for page := 0; ; page++ {
		if page > total+1 {
			t.Fatalf("sessions pagination did not terminate after %d pages", page)
		}
		path := base + "?limit=1"
		if after != "" {
			path += "&after=" + after
		}
		items, cur, more := p28SessionPage(t, env, path)
		if len(items) == 0 {
			if more {
				t.Fatalf("sessions empty page reported a cursor")
			}
			break
		}
		if len(items) != 1 {
			t.Fatalf("sessions limit=1 returned %d items", len(items))
		}
		id := p26String(t, items[0], "id")
		if seen[id] {
			t.Fatalf("sessions id %q repeated across pages", id)
		}
		seen[id] = true
		if !more {
			break
		}
		after = cur
	}
	if len(seen) != total {
		t.Fatalf("sessions walked %d items, want %d", len(seen), total)
	}

	// A non-positive limit uses the documented default (50), and a limit above
	// the result set is a short page without a cursor.
	for _, path := range []string{base + "?limit=0", base + "?limit=10000"} {
		items, _, has := p28SessionPage(t, env, path)
		if len(items) != total || has {
			t.Fatalf("GET %s: items=%d has=%v, want %d without cursor",
				path, len(items), has, total)
		}
	}

	status, hdr, body := env.request(http.MethodGet,
		base+"?after=ses_p28_unknown_cursor", nil, nil)
	p28AssertErrorJSON(t, status, hdr, body, http.StatusNotFound, "session_not_found")
	status, hdr, body = env.request(http.MethodGet, base+"?limit=abc", nil, nil)
	p28AssertErrorJSON(t, status, hdr, body, http.StatusBadRequest, "invalid_request")
}
