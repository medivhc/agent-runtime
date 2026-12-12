package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/store"
)

// memoryIdempotencyStore mirrors the production reservation contract without
// SQLite. Tests use it to exercise the middleware's singleflight and waiting
// paths deterministically.
type memoryIdempotencyStore struct {
	mu      sync.Mutex
	records map[string]IdempotencyRecord
}

func newMemoryIdempotencyStore() *memoryIdempotencyStore {
	return &memoryIdempotencyStore{records: make(map[string]IdempotencyRecord)}
}

func (s *memoryIdempotencyStore) Get(_ context.Context, key string) (IdempotencyRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	return rec, ok, nil
}

func (s *memoryIdempotencyStore) Reserve(_ context.Context, key string, rec IdempotencyRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.records[key]; ok {
		if !rec.CreatedAt.After(existing.ExpiresAt) {
			return false, nil
		}
	}
	rec.Pending = true
	rec.StatusCode = 0
	rec.Body = nil
	s.records[key] = rec
	return true, nil
}

func (s *memoryIdempotencyStore) Complete(_ context.Context, key string, rec IdempotencyRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.records[key]
	if !ok || !existing.Pending || existing.RequestHash != rec.RequestHash ||
		!existing.CreatedAt.Equal(rec.CreatedAt) {
		return false, nil
	}
	rec.Pending = false
	s.records[key] = rec
	return true, nil
}

func (s *memoryIdempotencyStore) Release(_ context.Context, key string, rec IdempotencyRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.records[key]
	if !ok || !existing.Pending || existing.RequestHash != rec.RequestHash ||
		!existing.CreatedAt.Equal(rec.CreatedAt) {
		return nil
	}
	delete(s.records, key)
	return nil
}

func (s *memoryIdempotencyStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, key)
	return nil
}

func (s *memoryIdempotencyStore) recordCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

type idemHTTPResult struct {
	status int
	body   string
	err    error
}

func runIdemRequests(t *testing.T, urls []string, bodies [][]byte, key string) []idemHTTPResult {
	t.Helper()
	start := make(chan struct{})
	results := make(chan idemHTTPResult, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func(i int, body []byte) {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, urls[i%len(urls)]+"/v1/sessions", bytes.NewReader(body))
			if err != nil {
				results <- idemHTTPResult{err: err}
				return
			}
			req.Header.Set("Idempotency-Key", key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- idemHTTPResult{err: err}
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			results <- idemHTTPResult{status: resp.StatusCode, body: string(data), err: err}
		}(i, body)
	}
	close(start)
	wg.Wait()
	close(results)

	out := make([]idemHTTPResult, 0, len(bodies))
	for r := range results {
		out = append(out, r)
	}
	return out
}

// TestIdempotentSingleflightCoalescesSameKey covers layer 1: identical
// concurrent requests share one handler execution and one response.
func TestIdempotentSingleflightCoalescesSameKey(t *testing.T) {
	const callers = 16
	memStore := newMemoryIdempotencyStore()
	srv := New(Deps{Idempotency: memStore})

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := srv.idempotent(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"id":"ses_%d"}`, n)
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := []byte(`{"title":"same request"}`)
	bodies := make([][]byte, callers)
	for i := range bodies {
		bodies[i] = body
	}
	done := make(chan []idemHTTPResult, 1)
	go func() { done <- runIdemRequests(t, []string{ts.URL}, bodies, "singleflight-key") }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	// Give the remaining callers time to join the in-flight request.
	time.Sleep(20 * time.Millisecond)
	close(release)

	results := <-done
	var first string
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("request: %v", r.err)
		}
		if r.status != http.StatusCreated {
			t.Fatalf("status = %d, want %d; body=%s", r.status, http.StatusCreated, r.body)
		}
		if first == "" {
			first = r.body
		} else if r.body != first {
			t.Fatalf("replay body = %s, want %s", r.body, first)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times for one Idempotency-Key, want 1", got)
	}
	if got := memStore.recordCount(); got != 1 {
		t.Fatalf("stored records = %d, want 1", got)
	}

	srv.idemFlights.mu.Lock()
	flights := len(srv.idemFlights.m)
	srv.idemFlights.mu.Unlock()
	if flights != 0 {
		t.Fatalf("in-flight entries = %d after requests completed, want 0", flights)
	}
}

// TestIdempotentReservationConflictsOnDifferentBody covers layer 2 in one
// process: different bodies for the same key race for the reservation, but
// only one handler runs and everyone else gets 409.
func TestIdempotentReservationConflictsOnDifferentBody(t *testing.T) {
	const callers = 16
	memStore := newMemoryIdempotencyStore()
	srv := New(Deps{Idempotency: memStore})

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := srv.idempotent(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"id":"ses_%d"}`, n)
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	bodies := make([][]byte, callers)
	for i := range bodies {
		bodies[i] = []byte(fmt.Sprintf(`{"title":"different-%d"}`, i))
	}
	done := make(chan []idemHTTPResult, 1)
	go func() { done <- runIdemRequests(t, []string{ts.URL}, bodies, "conflict-key") }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	time.Sleep(20 * time.Millisecond)
	close(release)

	results := <-done
	created, conflicts := 0, 0
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("request: %v", r.err)
		}
		switch r.status {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
			if !strings.Contains(r.body, "idempotency_conflict") {
				t.Fatalf("409 body = %s, want idempotency_conflict", r.body)
			}
		default:
			t.Fatalf("status = %d, want 201 or 409; body=%s", r.status, r.body)
		}
	}
	if created != 1 || conflicts != callers-1 {
		t.Fatalf("statuses = %d created / %d conflicts, want 1 / %d", created, conflicts, callers-1)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times for one Idempotency-Key, want 1", got)
	}
	if got := memStore.recordCount(); got != 1 {
		t.Fatalf("stored records = %d, want 1", got)
	}
}

// TestIdempotentReservationAcrossServers is the cross-process guard: two
// independent server instances share one SQLite file, so only the storage
// reservation (not the in-process singleflight) can prevent duplicate work.
func TestIdempotentReservationAcrossServers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agent.db")

	st1, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("open store 1: %v", err)
	}
	defer st1.Close()
	if err := st1.Migrate(ctx); err != nil {
		t.Fatalf("migrate store 1: %v", err)
	}
	st2, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("open store 2: %v", err)
	}
	defer st2.Close()
	if err := st2.Migrate(ctx); err != nil {
		t.Fatalf("migrate store 2: %v", err)
	}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"id":"ses_%d"}`, n)
	}

	srv1 := New(Deps{Idempotency: NewIdempotencyStore(st1)})
	srv2 := New(Deps{Idempotency: NewIdempotencyStore(st2)})
	ts1 := httptest.NewServer(srv1.idempotent(handler))
	defer ts1.Close()
	ts2 := httptest.NewServer(srv2.idempotent(handler))
	defer ts2.Close()

	const callers = 32
	body := []byte(`{"title":"cross-server"}`)
	bodies := make([][]byte, callers)
	for i := range bodies {
		bodies[i] = body
	}
	done := make(chan []idemHTTPResult, 1)
	go func() {
		done <- runIdemRequests(t, []string{ts1.URL, ts2.URL}, bodies, "cross-server-key")
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	// Hold the winner long enough for the other server to observe the pending
	// reservation instead of the completed response.
	time.Sleep(50 * time.Millisecond)
	close(release)

	results := <-done
	var first string
	for _, r := range results {
		if r.err != nil {
			t.Fatalf("request: %v", r.err)
		}
		if r.status != http.StatusCreated {
			t.Fatalf("status = %d, want %d; body=%s", r.status, http.StatusCreated, r.body)
		}
		if first == "" {
			first = r.body
		} else if r.body != first {
			t.Fatalf("replay body = %s, want %s", r.body, first)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times across two servers, want 1", got)
	}

	row, err := st1.GetIdempotency(ctx, "cross-server-key")
	if err != nil {
		t.Fatalf("get stored record: %v", err)
	}
	if row.State != store.IdempotencyComplete {
		t.Fatalf("stored state = %q, want %q", row.State, store.IdempotencyComplete)
	}
	if row.ResponseCode != http.StatusCreated {
		t.Fatalf("stored status = %d, want %d", row.ResponseCode, http.StatusCreated)
	}
}
