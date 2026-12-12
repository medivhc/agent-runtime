package api_test

// P20 contract iteration: the idempotency conflict response and the replay
// response are part of the public API contract, not just an implementation
// detail.
//
// Pinned here:
//   - same key + same method/path/body replays the first response byte for byte;
//   - same key + different body returns 409 with the unified error envelope;
//   - reusing a key on a different endpoint is a conflict (the key is scoped to
//     method+path per docs/API.md §3.1);
//   - a conflicting request never leaks the winner's resource id;
//   - a conflicting turn submit does not enqueue a second turn.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestContractIdempotencyReplayAndConflict(t *testing.T) {
	env := newContractEnv(t)
	key := "p20-idem-create-key"
	winnerBody, err := json.Marshal(map[string]any{
		"title":     "p20 idempotency winner",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": t.TempDir(),
	})
	if err != nil {
		t.Fatalf("marshal create body: %v", err)
	}
	headers := map[string]string{"Idempotency-Key": key}

	status, hdr, body := env.request(http.MethodPost, "/v1/sessions", winnerBody, headers)
	if status != http.StatusCreated {
		t.Fatalf("first create: status = %d, want 201; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	var winner sessionResponse
	decodeJSON(t, body, &winner)
	if winner.ID == "" {
		t.Fatalf("first create returned no session id: %s", truncate(body))
	}

	// Same request -> identical status and body (byte-for-byte replay).
	status, hdr, replay := env.request(http.MethodPost, "/v1/sessions", winnerBody, headers)
	if status != http.StatusCreated {
		t.Fatalf("replay: status = %d, want 201; body=%s", status, truncate(replay))
	}
	assertJSONContentType(t, hdr)
	if !bytes.Equal(replay, body) {
		t.Fatalf("replayed body differs from the first response:\nfirst: %s\nreplay: %s", truncate(body), truncate(replay))
	}

	// Same key, different body -> 409 + unified envelope, and no leakage of
	// the winning resource id.
	conflictBody, err := json.Marshal(map[string]any{
		"title":     "p20 idempotency loser",
		"provider":  "openai",
		"model":     "gpt-contract",
		"workspace": t.TempDir(),
	})
	if err != nil {
		t.Fatalf("marshal conflict body: %v", err)
	}
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions", conflictBody, headers)
	if status != http.StatusConflict {
		t.Fatalf("same key different body: status = %d, want 409; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	assertConflictEnvelope(t, body)
	if bytes.Contains(body, []byte(winner.ID)) {
		t.Fatalf("409 body leaked the winning session id %q: %s", winner.ID, truncate(body))
	}

	// Same key on a different endpoint is a conflict even with identical bytes:
	// the key's scope includes method+path.
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions/"+winner.ID+"/turns", winnerBody, headers)
	if status != http.StatusConflict {
		t.Fatalf("cross-endpoint key reuse: status = %d, want 409; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	assertConflictEnvelope(t, body)
}

func TestContractIdempotentTurnConflictDoesNotEnqueue(t *testing.T) {
	env := newContractEnv(t)
	s := env.createSession(t)
	key := "p20-idem-turn-key"
	path := "/v1/sessions/" + s.ID + "/turns"
	headers := map[string]string{"Idempotency-Key": key}
	first, err := json.Marshal(map[string]any{"input": "the only turn"})
	if err != nil {
		t.Fatalf("marshal turn body: %v", err)
	}

	status, _, body := env.request(http.MethodPost, path, first, headers)
	if status != http.StatusAccepted {
		t.Fatalf("first submit: status = %d, want 202; body=%s", status, truncate(body))
	}

	// Replay: same status, same body, no second turn.
	status, _, replay := env.request(http.MethodPost, path, first, headers)
	if status != http.StatusAccepted {
		t.Fatalf("replay submit: status = %d, want 202; body=%s", status, truncate(replay))
	}
	if !bytes.Equal(replay, body) {
		t.Fatalf("replayed turn body differs:\nfirst: %s\nreplay: %s", truncate(body), truncate(replay))
	}

	// Different body -> 409 envelope and still only one turn.
	second, err := json.Marshal(map[string]any{"input": "a different turn"})
	if err != nil {
		t.Fatalf("marshal second turn body: %v", err)
	}
	status, hdr, body := env.request(http.MethodPost, path, second, headers)
	if status != http.StatusConflict {
		t.Fatalf("conflicting submit: status = %d, want 409; body=%s", status, truncate(body))
	}
	assertJSONContentType(t, hdr)
	assertConflictEnvelope(t, body)

	status, _, body = env.request(http.MethodGet, path, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("list turns: status = %d; body=%s", status, truncate(body))
	}
	var listed struct {
		Turns []struct {
			ID string `json:"id"`
		} `json:"turns"`
	}
	decodeJSON(t, body, &listed)
	if len(listed.Turns) != 1 {
		t.Fatalf("turns = %d, want 1; a conflicting idempotent request enqueued a turn", len(listed.Turns))
	}
}

// TestContractIdempotencyConcurrentConflictResponse runs many different bodies
// against one key and asserts the response contract holds for every loser.
func TestContractIdempotencyConcurrentConflictResponse(t *testing.T) {
	env := newContractEnv(t)
	key := "p20-idem-concurrent-conflict"
	const callers = 12

	type result struct {
		status int
		hdr    http.Header
		body   []byte
		err    error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	workspaces := make([]string, callers)
	for i := range workspaces {
		workspaces[i] = t.TempDir()
	}
	for i := 0; i < callers; i++ {
		go func(i int) {
			<-start
			payload, err := json.Marshal(map[string]any{
				"title":     "p20 concurrent " + strings.Repeat("x", i),
				"provider":  "openai",
				"model":     "gpt-contract",
				"workspace": workspaces[i],
			})
			if err != nil {
				results <- result{err: err}
				return
			}
			req, err := http.NewRequest(http.MethodPost, env.baseURL+"/v1/sessions", bytes.NewReader(payload))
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
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			results <- result{status: resp.StatusCode, hdr: resp.Header, body: raw, err: readErr}
		}(i)
	}
	close(start)

	created, conflicts := 0, 0
	for i := 0; i < callers; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("request: %v", res.err)
		}
		switch res.status {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
			assertJSONContentType(t, res.hdr)
			assertConflictEnvelope(t, res.body)
		default:
			t.Fatalf("status = %d, want 201 or 409; body=%s", res.status, truncate(res.body))
		}
	}
	if created != 1 || conflicts != callers-1 {
		t.Fatalf("statuses = %d created / %d conflicts, want 1 / %d", created, conflicts, callers-1)
	}
}

func assertConflictEnvelope(t *testing.T, body []byte) {
	t.Helper()
	got := decodeError(t, body)
	if got.Error.Code != "idempotency_conflict" {
		t.Fatalf("error.code = %q, want idempotency_conflict; body=%s", got.Error.Code, truncate(body))
	}
	if strings.TrimSpace(got.Error.Message) == "" {
		t.Fatalf("error.message is empty; body=%s", truncate(body))
	}
	if got.Error.Retryable {
		t.Fatalf("idempotency_conflict must not be retryable; body=%s", truncate(body))
	}
}
