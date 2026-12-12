package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkFreshOpenMigrate measures opening, migrating and closing a brand new
// database. This is the store part of a cold `agent-runtime serve` startup.
func BenchmarkFreshOpenMigrate(b *testing.B) {
	ctx := context.Background()
	parent := b.TempDir()
	for i := 0; i < b.N; i++ {
		dir, err := os.MkdirTemp(parent, "fresh-*")
		if err != nil {
			b.Fatal(err)
		}
		st, err := Open(ctx, filepath.Join(dir, "agent.db"))
		if err != nil {
			b.Fatal(err)
		}
		if err := st.Migrate(ctx); err != nil {
			b.Fatal(err)
		}
		if err := st.Close(); err != nil {
			b.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWarmOpenMigrate measures re-opening an already migrated database,
// which is the common case for a restart against an existing data dir.
func BenchmarkWarmOpenMigrate(b *testing.B) {
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "agent.db")
	st, err := Open(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		b.Fatal(err)
	}
	if err := st.Close(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st, err := Open(ctx, path)
		if err != nil {
			b.Fatal(err)
		}
		if err := st.Migrate(ctx); err != nil {
			b.Fatal(err)
		}
		if err := st.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
