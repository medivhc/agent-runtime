package store

// Store core-path microbenchmarks (P30).
//
// These isolate the SQLite work behind session creation, session lookup,
// message append and message listing. They complement the startup benchmarks
// in startup_bench_test.go and the end-to-end HTTP benchmarks under
// bench/regression.

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

var benchBaseTime = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func benchOpenStore(b *testing.B) *Store {
	b.Helper()
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(b.TempDir(), "agent.db"))
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		b.Fatalf("migrate store: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })
	return st
}

func benchSessionRow(id string) SessionRow {
	at := benchBaseTime.Format(time.RFC3339Nano)
	return SessionRow{
		ID:           id,
		Title:        "bench",
		Status:       "idle",
		Provider:     "openai",
		Model:        "gpt-bench",
		Workspace:    "/tmp/bench",
		MetadataJSON: "{}",
		CreatedAt:    at,
		UpdatedAt:    at,
	}
}

// BenchmarkStoreInsertSession measures the session INSERT used by create.
func BenchmarkStoreInsertSession(b *testing.B) {
	ctx := context.Background()
	st := benchOpenStore(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := fmt.Sprintf("ses_bench_%08d", i)
		if err := st.InsertSession(ctx, benchSessionRow(id)); err != nil {
			b.Fatalf("insert session: %v", err)
		}
	}
}

// BenchmarkStoreGetSession measures the primary-key read behind GET /sessions.
func BenchmarkStoreGetSession(b *testing.B) {
	ctx := context.Background()
	st := benchOpenStore(b)
	const id = "ses_bench_get"
	if err := st.InsertSession(ctx, benchSessionRow(id)); err != nil {
		b.Fatalf("insert session: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := st.GetSession(ctx, id); err != nil {
			b.Fatalf("get session: %v", err)
		}
	}
}

// BenchmarkStoreAppendMessage measures the transactional message append used
// for every user/assistant/tool message in a turn.
func BenchmarkStoreAppendMessage(b *testing.B) {
	ctx := context.Background()
	st := benchOpenStore(b)
	const sessionID = "ses_bench_messages"
	if err := st.InsertSession(ctx, benchSessionRow(sessionID)); err != nil {
		b.Fatalf("insert session: %v", err)
	}
	at := benchBaseTime.Format(time.RFC3339Nano)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m := MessageRow{
			ID:        fmt.Sprintf("msg_bench_%08d", i),
			SessionID: sessionID,
			Role:      "assistant",
			Content:   "benchmark message",
			CreatedAt: at,
		}
		if _, err := st.AppendMessage(ctx, &m); err != nil {
			b.Fatalf("append message: %v", err)
		}
	}
}

// BenchmarkStoreListMessages measures one bounded page of the message list.
func BenchmarkStoreListMessages(b *testing.B) {
	ctx := context.Background()
	st := benchOpenStore(b)
	const sessionID = "ses_bench_list"
	if err := st.InsertSession(ctx, benchSessionRow(sessionID)); err != nil {
		b.Fatalf("insert session: %v", err)
	}
	at := benchBaseTime.Format(time.RFC3339Nano)
	for i := 0; i < 50; i++ {
		m := MessageRow{
			ID:        fmt.Sprintf("msg_seed_%03d", i),
			SessionID: sessionID,
			Role:      "user",
			Content:   "seed message",
			CreatedAt: at,
		}
		if _, err := st.AppendMessage(ctx, &m); err != nil {
			b.Fatalf("seed message: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		msgs, err := st.ListMessages(ctx, sessionID, 0, 20)
		if err != nil {
			b.Fatalf("list messages: %v", err)
		}
		if len(msgs) != 20 {
			b.Fatalf("list messages returned %d rows, want 20", len(msgs))
		}
	}
}
