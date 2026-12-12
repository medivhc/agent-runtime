package audit

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/store"
)

// TestAuditChainInPlatformPath keeps the tamper-evident chain in a nested path
// containing spaces and non-ASCII characters. On Windows this also exercises
// the file:///C:/... SQLite DSN used for the audit database.
func TestAuditChainInPlatformPath(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "audit data 审计", "子目录", "agent.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	logger := NewLogger(st, testRedactor{})
	base := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	if err := logger.Emit(ctx, Event{
		Time: base, SessionID: "ses_path", Actor: "engine",
		Action: "tool.start", Outcome: "ok", Target: "read_file",
		Detail: json.RawMessage(`{"path":"子目录/说明.txt"}`),
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	events, err := logger.List(ctx, Filter{SessionID: "ses_path", Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("List len = %d, want 1", len(events))
	}
	res, err := logger.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !res.OK || res.Checked != 1 {
		t.Fatalf("Verify = %+v, want ok with 1 event", res)
	}
}
