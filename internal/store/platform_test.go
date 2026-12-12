package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildDSNEscapesPlatformPaths covers spaces, Unicode and drive letters.
// On Windows this exercises the file:///C:/... form; on Unix it keeps the
// existing file:///tmp/... form.
func TestBuildDSNEncodesPlatformPaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data dir 空格", "agent.db")
	dsn, resolved, inMemory, err := buildDSN(path)
	if err != nil {
		t.Fatalf("buildDSN: %v", err)
	}
	if inMemory {
		t.Fatal("inMemory = true")
	}
	if !strings.HasPrefix(dsn, "file://") {
		t.Fatalf("dsn = %q, want file:// prefix", dsn)
	}
	if strings.Contains(dsn, "file://C:") || strings.Contains(dsn, "file://c:") {
		t.Fatalf("dsn treats a drive letter as a host: %q", dsn)
	}
	if !strings.Contains(dsn, "_pragma=") {
		t.Fatalf("dsn lost pragmas: %q", dsn)
	}
	if resolved != path {
		t.Fatalf("resolved = %q, want %q", resolved, path)
	}
}

// TestOpenDatabaseInPlatformPath verifies the audit/state database opens in a
// workspace path with spaces and non-ASCII characters.
func TestOpenDatabaseInPlatformPath(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agent data", "子目录", "agent.db")
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	v, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if v == 0 {
		t.Fatal("schema version = 0")
	}
}
