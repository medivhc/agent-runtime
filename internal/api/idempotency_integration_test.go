package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestConcurrentIdempotentCreateCreatesOneSession is the end-to-end guard for
// the P11 defect: many callers share one Idempotency-Key, so the API must
// create exactly one session and return the same id to all of them.
func TestConcurrentIdempotentCreateCreatesOneSession(t *testing.T) {
	env := newContractEnv(t)
	title := fmt.Sprintf("idem-concurrent-%d", time.Now().UnixNano())
	body, err := json.Marshal(map[string]any{
		"title":     title,
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": t.TempDir(),
	})
	if err != nil {
		t.Fatalf("marshal create body: %v", err)
	}
	const (
		callers = 32
		key     = "concurrent-create-key"
	)

	type result struct {
		status int
		id     string
		body   []byte
		err    error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		go func() {
			<-start
			req, err := http.NewRequest(http.MethodPost, env.baseURL+"/v1/sessions", bytes.NewReader(body))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+env.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, err := env.client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			var created sessionResponse
			if err == nil && len(raw) > 0 {
				err = json.Unmarshal(raw, &created)
			}
			results <- result{status: resp.StatusCode, id: created.ID, body: raw, err: err}
		}()
	}
	close(start)

	var firstID string
	for i := 0; i < callers; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("create request: %v", r.err)
		}
		if r.status != http.StatusCreated {
			t.Fatalf("create status = %d, want %d; body=%s", r.status, http.StatusCreated, r.body)
		}
		if r.id == "" {
			t.Fatalf("create returned empty session id; body=%s", r.body)
		}
		if firstID == "" {
			firstID = r.id
			continue
		}
		if r.id != firstID {
			t.Fatalf("response ids differ: %s vs %s", firstID, r.id)
		}
	}

	after := ""
	found := 0
	for {
		path := "/v1/sessions?limit=200"
		if after != "" {
			path += "&after=" + url.QueryEscape(after)
		}
		status, _, raw := env.request(http.MethodGet, path, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("list sessions: status = %d; body=%s", status, truncate(raw))
		}
		var page struct {
			Sessions []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"sessions"`
			NextAfter string `json:"next_after"`
		}
		decodeJSON(t, raw, &page)
		for _, s := range page.Sessions {
			if s.Title == title {
				found++
			}
		}
		if page.NextAfter == "" {
			break
		}
		after = page.NextAfter
	}
	if found != 1 {
		t.Fatalf("sessions with title %q = %d, want 1 (duplicate side effects)", title, found)
	}
}

// TestConcurrentIdempotentCreateDifferentBodyConflicts is the different-body
// stress case: the same key with different bodies must produce one 201 and
// N-1 409s, and only the winner may create a session.
func TestConcurrentIdempotentCreateDifferentBodyConflicts(t *testing.T) {
	env := newContractEnv(t)
	prefix := fmt.Sprintf("idem-diff-%d", time.Now().UnixNano())
	const (
		callers = 32
		key     = "concurrent-different-body-key"
	)

	type result struct {
		status int
		id     string
		body   []byte
		err    error
	}
	workspaces := make([]string, callers)
	for i := range workspaces {
		workspaces[i] = t.TempDir()
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		go func(i int) {
			<-start
			body, err := json.Marshal(map[string]any{
				"title":     fmt.Sprintf("%s-%d", prefix, i),
				"provider":  "openai",
				"model":     "gpt-contract",
				"workspace": workspaces[i],
			})
			if err != nil {
				results <- result{err: err}
				return
			}
			req, err := http.NewRequest(http.MethodPost, env.baseURL+"/v1/sessions", bytes.NewReader(body))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+env.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, err := env.client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			var created sessionResponse
			if err == nil && len(raw) > 0 {
				_ = json.Unmarshal(raw, &created)
			}
			results <- result{status: resp.StatusCode, id: created.ID, body: raw, err: err}
		}(i)
	}
	close(start)

	created, conflicts := 0, 0
	for i := 0; i < callers; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("create request: %v", r.err)
		}
		switch r.status {
		case http.StatusCreated:
			created++
			if r.id == "" {
				t.Fatalf("created response has empty session id; body=%s", r.body)
			}
		case http.StatusConflict:
			conflicts++
			got := decodeError(t, r.body)
			if got.Error.Code != "idempotency_conflict" {
				t.Fatalf("conflict error.code = %q, want idempotency_conflict; body=%s", got.Error.Code, r.body)
			}
		default:
			t.Fatalf("create status = %d, want 201 or 409; body=%s", r.status, r.body)
		}
	}
	if created != 1 || conflicts != callers-1 {
		t.Fatalf("statuses = %d created / %d conflicts, want 1 / %d", created, conflicts, callers-1)
	}

	after := ""
	found := 0
	for {
		path := "/v1/sessions?limit=200"
		if after != "" {
			path += "&after=" + url.QueryEscape(after)
		}
		status, _, raw := env.request(http.MethodGet, path, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("list sessions: status = %d; body=%s", status, truncate(raw))
		}
		var page struct {
			Sessions []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"sessions"`
			NextAfter string `json:"next_after"`
		}
		decodeJSON(t, raw, &page)
		for _, s := range page.Sessions {
			if strings.HasPrefix(s.Title, prefix) {
				found++
			}
		}
		if page.NextAfter == "" {
			break
		}
		after = page.NextAfter
	}
	if found != 1 {
		t.Fatalf("sessions with title prefix %q = %d, want 1 (duplicate side effects)", prefix, found)
	}
}
