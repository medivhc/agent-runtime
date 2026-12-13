package session

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/store"
)

// BenchmarkManagerContext isolates the model-context assembly that runs at the
// start of every turn (DESIGN §9.5): the session read, the message read,
// tool-call group repair, grouping and the maxBytes trim. The fixture is one
// session with 200 messages (~120 KiB) and a 64 KiB budget, so the trim path
// runs on every iteration.
//
// Single-shot samples are taken with -benchtime=1x -count=20 and the median is
// reported in docs/benchmarks.md §16, alongside the startup and dispatch
// latency samples from bench/regression.
func BenchmarkManagerContext(b *testing.B) {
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
	sess, err := m.Create(ctx, CreateOptions{
		Title:     "bench-context",
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: "/tmp/bench",
	})
	if err != nil {
		b.Fatal(err)
	}
	content := strings.Repeat("x", 600)
	for i := 0; i < 200; i++ {
		role := domain.RoleUser
		if i%2 == 1 {
			role = domain.RoleAssistant
		}
		if _, err := m.AppendMessage(ctx, domain.Message{
			SessionID: sess.ID,
			Role:      role,
			Content:   content,
		}); err != nil {
			b.Fatal(err)
		}
	}

	const budget = 64 << 10
	if _, err := m.Context(ctx, sess.ID, budget); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := m.Context(ctx, sess.ID, budget); err != nil {
			b.Fatal(err)
		}
	}
}
