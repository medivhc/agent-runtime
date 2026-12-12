package session

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/store"
)

// BenchmarkManagerCreate isolates session creation: ID generation, metadata
// marshaling, and the SQLite insert.
func BenchmarkManagerCreate(b *testing.B) {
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
	m := NewManager(NewSQLRepository(st, ids, clk), ids, clk)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := m.Create(ctx, CreateOptions{
			Title:     "bench",
			Provider:  "openai",
			Model:     "gpt-test",
			Workspace: "/tmp/bench",
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
