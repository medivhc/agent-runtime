package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

const benchToken = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

var benchCreateBody = []byte(`{"title":"bench","provider":"openai","model":"gpt-test","workspace":"/tmp/bench"}`)

// newBenchServer boots the real manager/store/audit stack behind httptest so
// the benchmark includes HTTP decoding, middleware, response encoding, and the
// two audit events emitted per successful create.
func newBenchServer(b *testing.B) *httptest.Server {
	b.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(b.TempDir(), "agent.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		b.Fatal(err)
	}
	clk := clock.System{}
	ids := id.New()
	sessions := session.NewManager(session.NewSQLRepository(st, ids, clk), ids, clk)
	logger := audit.NewLogger(st, tools.BasicRedactor{})
	srv := New(Deps{
		Sessions:    sessions,
		Audit:       logger,
		Idempotency: NewIdempotencyStore(st),
		Token:       benchToken,
		Version:     "bench",
	})
	ts := httptest.NewServer(srv.Handler())
	b.Cleanup(ts.Close)
	return ts
}

func doBenchCreate(ts *httptest.Server, key string) error {
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/sessions", bytes.NewReader(benchCreateBody))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+benchToken)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("POST /v1/sessions = %d, want 201", resp.StatusCode)
	}
	return nil
}

// BenchmarkAPICreateSession measures the full create path without an
// Idempotency-Key.
func BenchmarkAPICreateSession(b *testing.B) {
	ts := newBenchServer(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := doBenchCreate(ts, ""); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkAPICreateSessionIdempotent measures the extra Get/Put cost for a
// unique Idempotency-Key.
func BenchmarkAPICreateSessionIdempotent(b *testing.B) {
	ts := newBenchServer(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := doBenchCreate(ts, "bench-"+strconv.Itoa(i)); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkAPICreateSessionParallel measures the same path under concurrent
// callers; SQLite serializes the writes, so this exposes queueing overhead.
func BenchmarkAPICreateSessionParallel(b *testing.B) {
	ts := newBenchServer(b)
	var (
		mu       sync.Mutex
		firstErr error
	)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := doBenchCreate(ts, ""); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
		}
	})
	b.StopTimer()
	if firstErr != nil {
		b.Fatal(firstErr)
	}
}
