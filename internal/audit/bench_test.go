package audit

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/store"
)

// BenchmarkLoggerEmit isolates the audit append path: hash canonicalization,
// LastAuditEvent lookup, and the SQLite insert.
func BenchmarkLoggerEmit(b *testing.B) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(b.TempDir(), "agent.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		b.Fatal(err)
	}
	logger := NewLogger(st, testRedactor{})
	base := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		err := logger.Emit(ctx, Event{
			Time:    base.Add(time.Duration(i) * time.Microsecond),
			Actor:   "api",
			Action:  "bench.request",
			Outcome: "ok",
			Target:  "POST /v1/sessions",
			Detail:  json.RawMessage(`{"status":201,"client_id":"default"}`),
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
