package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// barrierIdempotencyStore lets a test hold concurrent Get calls until enough
// callers have observed a miss. That makes the middleware's check-then-act
// window deterministic instead of depending on scheduler luck.
type barrierIdempotencyStore struct {
	mu       sync.Mutex
	records  map[string]IdempotencyRecord
	gets     int
	wantGets int
	release  chan struct{}
	once     sync.Once
	wait     time.Duration
}

func newBarrierIdempotencyStore(wantGets int, wait time.Duration) *barrierIdempotencyStore {
	return &barrierIdempotencyStore{
		records:  make(map[string]IdempotencyRecord),
		wantGets: wantGets,
		release:  make(chan struct{}),
		wait:     wait,
	}
}

func (s *barrierIdempotencyStore) Get(ctx context.Context, key string) (IdempotencyRecord, bool, error) {
	s.mu.Lock()
	if rec, ok := s.records[key]; ok {
		s.mu.Unlock()
		return rec, true, nil
	}
	s.gets++
	if s.gets >= s.wantGets {
		s.once.Do(func() { close(s.release) })
	}
	s.mu.Unlock()

	select {
	case <-s.release:
	case <-time.After(s.wait):
	case <-ctx.Done():
		return IdempotencyRecord{}, false, ctx.Err()
	}
	// Every caller that entered before the barrier released observed a miss.
	// Do not re-check here: a concurrent winner may have Put in the meantime,
	// and hiding that race is exactly what the defect does.
	return IdempotencyRecord{}, false, nil
}

func (s *barrierIdempotencyStore) Put(_ context.Context, key string, rec IdempotencyRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[key]; ok {
		return false, nil
	}
	s.records[key] = rec
	return true, nil
}

func (s *barrierIdempotencyStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, key)
	return nil
}

func (s *barrierIdempotencyStore) recordCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

// TestIdempotentConcurrentSameKeyRunsHandlerOnce reproduces the P11
// check-then-act defect: two callers both Get a miss, both run the handler and
// only one Put wins, leaving duplicate side effects behind.
func TestIdempotentConcurrentSameKeyRunsHandlerOnce(t *testing.T) {
	const (
		callers = 2
		key     = "concurrent-same-key"
	)
	store := newBarrierIdempotencyStore(callers, 250*time.Millisecond)
	srv := New(Deps{Idempotency: store})

	var calls atomic.Int32
	handler := srv.idempotent(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, fmt.Sprintf(`{"id":"ses_%d"}`, n))
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := []byte(`{"title":"same request"}`)
	type result struct {
		status int
		body   string
		err    error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		go func() {
			<-start
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/sessions", bytes.NewReader(body))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Idempotency-Key", key)
			resp, err := ts.Client().Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			results <- result{status: resp.StatusCode, body: string(data), err: err}
		}()
	}
	close(start)

	var first result
	for i := 0; i < callers; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("request: %v", r.err)
		}
		if r.status != http.StatusCreated {
			t.Fatalf("status = %d, want %d; body=%s", r.status, http.StatusCreated, r.body)
		}
		if i == 0 {
			first = r
			continue
		}
		if r.body != first.body {
			t.Fatalf("replay body = %s, want %s", r.body, first.body)
		}
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times for one Idempotency-Key, want 1", got)
	}
	if got := store.recordCount(); got != 1 {
		t.Fatalf("stored records = %d, want 1", got)
	}

	srv.idemGates.mu.Lock()
	gates := len(srv.idemGates.m)
	srv.idemGates.mu.Unlock()
	if gates != 0 {
		t.Fatalf("key gate entries = %d after requests completed, want 0", gates)
	}
}
