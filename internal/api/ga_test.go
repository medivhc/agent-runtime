package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/auth"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
)

const (
	gaDefaultToken = "dddddddddddddddddddddddddddddddddddddddd"
	gaNexusToken   = "nnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnn"
)

func newGAEnv(t *testing.T, maxRequests int) (*Server, *httptest.Server, *session.Manager) {
	t.Helper()
	ctx := context.Background()

	tokenPath := filepath.Join(t.TempDir(), "api-token")
	body := gaDefaultToken + "\nnexus:" + gaNexusToken + "\n"
	if err := os.WriteFile(tokenPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.Load(tokenPath)
	if err != nil {
		t.Fatalf("auth.Load: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	ids := id.New()
	clk := clock.System{}
	sessions := session.NewManager(session.NewSQLRepository(st, ids, clk), ids, clk)

	srv := New(Deps{
		Sessions:             sessions,
		Auth:                 tokens,
		MaxRequestsPerClient: maxRequests,
		Version:              "ga-test",
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, sessions
}

func gaRequest(t *testing.T, ts *httptest.Server, method, path, token string, body string, hdr map[string]string) (int, http.Header, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func TestMulticlientSessionsCarryClientIdentity(t *testing.T) {
	_, ts, _ := newGAEnv(t, 0)

	create := func(token string) map[string]any {
		t.Helper()
		status, _, body := gaRequest(t, ts, http.MethodPost, "/v1/sessions", token,
			fmt.Sprintf(`{"provider":"openai","model":"m","workspace":%q}`, t.TempDir()), nil)
		if status != http.StatusCreated {
			t.Fatalf("create: status = %d; body=%s", status, body)
		}
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := create(gaDefaultToken); got["client_id"] != session.DefaultClientID {
		t.Fatalf("default client_id = %v", got["client_id"])
	}
	if got := create(gaNexusToken); got["client_id"] != "nexus" {
		t.Fatalf("nexus client_id = %v", got["client_id"])
	}

	status, _, body := gaRequest(t, ts, http.MethodGet, "/v1/healthz", "wrong-token", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d; body=%s", status, body)
	}
}

func TestPerClientRequestQuota(t *testing.T) {
	srv, ts, sessions := newGAEnv(t, 1)
	sess, err := sessions.Create(context.Background(), session.CreateOptions{
		Provider:  "openai",
		Model:     "m",
		Workspace: t.TempDir(),
		ClientID:  session.DefaultClientID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hold one SSE request open for the default client.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/sessions/"+sess.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+gaDefaultToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}

	status, hdr, body := gaRequest(t, ts, http.MethodGet, "/v1/healthz", gaDefaultToken, "", nil)
	if status != http.StatusTooManyRequests {
		t.Fatalf("second default request: status = %d; body=%s", status, body)
	}
	if hdr.Get("Retry-After") == "" {
		t.Fatal("quota response is missing Retry-After")
	}
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code != "client_quota_exceeded" || !envelope.Error.Retryable {
		t.Fatalf("quota error = %+v", envelope.Error)
	}

	// A different client has an independent quota.
	status, _, body = gaRequest(t, ts, http.MethodGet, "/v1/healthz", gaNexusToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("other client: status = %d; body=%s", status, body)
	}

	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, _, _ = gaRequest(t, ts, http.MethodGet, "/v1/healthz", gaDefaultToken, "", nil)
		if status == http.StatusOK {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status != http.StatusOK {
		t.Fatalf("quota slot was not released after the SSE client left: status = %d", status)
	}

	// The quota middleware is wired into the authenticated route chain.
	if srv.deps.MaxRequestsPerClient != 1 {
		t.Fatalf("max requests = %d", srv.deps.MaxRequestsPerClient)
	}
}

func TestEventHubResumeBoundaries(t *testing.T) {
	newHistory := func(n int) (*eventHub, string) {
		h := newEventHub()
		const sessionID = "ses_boundary"
		for i := 0; i < n; i++ {
			h.publish(sessionID, sseEvent{Event: "x", Data: map[string]any{"n": i}})
		}
		return h, sessionID
	}

	ids := func(events []sseEvent) []int64 {
		out := make([]int64, len(events))
		for i, ev := range events {
			out[i] = ev.ID
		}
		return out
	}

	t.Run("no last id is live only", func(t *testing.T) {
		h, sid := newHistory(5)
		_, replay, truncated, unsub := h.subscribe(sid, 0)
		defer unsub()
		if len(replay) != 0 || truncated {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})
	t.Run("latest id replays nothing", func(t *testing.T) {
		h, sid := newHistory(5)
		_, replay, truncated, unsub := h.subscribe(sid, 5)
		defer unsub()
		if len(replay) != 0 || truncated {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})
	t.Run("one behind replays exactly one", func(t *testing.T) {
		h, sid := newHistory(5)
		_, replay, truncated, unsub := h.subscribe(sid, 4)
		defer unsub()
		if truncated || len(replay) != 1 || replay[0].ID != 5 {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})
	t.Run("oldest retained boundary is complete", func(t *testing.T) {
		h, sid := newHistory(5)
		_, replay, truncated, unsub := h.subscribe(sid, 0)
		defer unsub()
		if len(replay) != 0 || truncated {
			t.Fatalf("afterID=0 must be live-only, got replay=%v truncated=%v", ids(replay), truncated)
		}
		h2, sid2 := newHistory(5)
		_, replay, truncated, unsub2 := h2.subscribe(sid2, 1)
		defer unsub2()
		if truncated || len(replay) != 4 || replay[0].ID != 2 || replay[3].ID != 5 {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})
	t.Run("future id requests a resync", func(t *testing.T) {
		h, sid := newHistory(3)
		_, replay, truncated, unsub := h.subscribe(sid, 99)
		defer unsub()
		if len(replay) != 0 || !truncated {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})
	t.Run("unknown session is truncated", func(t *testing.T) {
		h := newEventHub()
		_, replay, truncated, unsub := h.subscribe("ses_missing", 1)
		defer unsub()
		if len(replay) != 0 || !truncated {
			t.Fatalf("replay=%v truncated=%v", ids(replay), truncated)
		}
	})

	t.Run("retention window boundaries", func(t *testing.T) {
		h, sid := newHistory(sseHistoryLimit + 44) // ids 1..300, retained 45..300
		_, replay, truncated, unsub := h.subscribe(sid, 43)
		defer unsub()
		if !truncated || len(replay) != sseHistoryLimit {
			t.Fatalf("afterID=43 replay=%d truncated=%v, want %d/truncated", len(replay), truncated, sseHistoryLimit)
		}
		_, replay, truncated, unsub = h.subscribe(sid, 44)
		defer unsub()
		if truncated || len(replay) != sseHistoryLimit {
			t.Fatalf("afterID=44 replay=%d truncated=%v, want %d/false", len(replay), truncated, sseHistoryLimit)
		}
		if replay[0].ID != 45 || replay[len(replay)-1].ID != int64(sseHistoryLimit+44) {
			t.Fatalf("window ids = %d..%d", replay[0].ID, replay[len(replay)-1].ID)
		}
	})

	t.Run("sessions have independent ids", func(t *testing.T) {
		h := newEventHub()
		for i := 0; i < 5; i++ {
			h.publish("a", sseEvent{Event: "x"})
		}
		h.publish("b", sseEvent{Event: "x"})
		h.publish("b", sseEvent{Event: "x"})
		_, replay, truncated, unsub := h.subscribe("b", 1)
		defer unsub()
		if truncated || len(replay) != 1 || replay[0].ID != 2 {
			t.Fatalf("b replay=%v truncated=%v", ids(replay), truncated)
		}
		if got := h.history["a"].nextID; got != 5 {
			t.Fatalf("a nextID = %d, want 5", got)
		}
	})
}

func TestResumeEventIDParsing(t *testing.T) {
	cases := []struct {
		name   string
		header string
		query  string
		want   int64
		bad    bool
	}{
		{"absent", "", "", 0, false},
		{"zero", "0", "", 0, false},
		{"header", "42", "", 42, false},
		{"query fallback", "", "7", 7, false},
		{"header wins", "42", "7", 42, false},
		{"negative", "-1", "", 0, true},
		{"not a number", "abc", "", 0, true},
		{"fraction", "1.5", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/sessions/x/events?after_event_id="+tc.query, nil)
			if tc.header != "" {
				req.Header.Set("Last-Event-ID", tc.header)
			}
			got, err := resumeEventID(req)
			if tc.bad {
				if err == nil {
					t.Fatalf("resumeEventID = %d, want error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("resumeEventID = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestHTTPSEResumeTruncationBoundary(t *testing.T) {
	srv, ts, sessions := newGAEnv(t, 0)
	sess, err := sessions.Create(context.Background(), session.CreateOptions{
		Provider:  "openai",
		Model:     "m",
		Workspace: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < sseHistoryLimit+44; i++ {
		srv.events.publish(sess.ID, sseEvent{Event: "tick", Data: map[string]any{"n": i}})
	}

	// openResume returns the truncation flag and a body reader. The caller must
	// close it; callers that expect replay then read the first id from it.
	openResume := func(after string, query string) (int, io.ReadCloser) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		url := ts.URL + "/v1/sessions/" + sess.ID + "/events"
		if query != "" {
			url += "?after_event_id=" + query
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+gaDefaultToken)
		if after != "" {
			req.Header.Set("Last-Event-ID", after)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("SSE: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			cancel()
			t.Fatalf("SSE status = %d", resp.StatusCode)
		}
		truncated := 0
		if resp.Header.Get("X-SSE-Replay-Truncated") == "true" {
			truncated = 1
		}
		// The handler returns when cancel closes the request; wrap the body so
		// closing it also releases the request context.
		return truncated, &cancelReadCloser{ReadCloser: resp.Body, cancel: cancel}
	}

	readFirstID := func(body io.Reader) int64 {
		t.Helper()
		sc := bufio.NewScanner(body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "id: ") {
				var id int64
				fmt.Sscanf(strings.TrimPrefix(line, "id: "), "%d", &id)
				return id
			}
		}
		return 0
	}

	for _, tc := range []struct {
		name, after, query string
		wantTruncated      int
	}{
		{"header after 43", "43", "", 1},
		{"header after 44", "44", "", 0},
		{"query after 44", "", "44", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncated, body := openResume(tc.after, tc.query)
			defer body.Close()
			if truncated != tc.wantTruncated {
				t.Fatalf("truncated=%d, want %d", truncated, tc.wantTruncated)
			}
			if id := readFirstID(body); id != 45 {
				t.Fatalf("first id=%d, want 45", id)
			}
		})
	}

	t.Run("future id requests resync without replay", func(t *testing.T) {
		truncated, body := openResume("9999", "")
		defer body.Close()
		if truncated != 1 {
			t.Fatalf("future id: truncated=%d, want 1", truncated)
		}
	})
}

// cancelReadCloser lets a test close an SSE response and release the request
// context at the same time.
type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
