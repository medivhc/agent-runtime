package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/store"
)

type testRedactor struct{}

func (testRedactor) Redact(in []byte) []byte {
	return bytes.ReplaceAll(in, []byte("s3cret"), []byte("[redacted]"))
}

func newTestLogger(t *testing.T) (*LoggerImpl, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return NewLogger(st, testRedactor{}), st
}

func TestEmitListVerifyAndRedaction(t *testing.T) {
	ctx := context.Background()
	logger, _ := newTestLogger(t)

	base := time.Date(2026, 12, 12, 3, 0, 0, 123456789, time.UTC)
	if err := logger.Emit(ctx, Event{
		Time: base, SessionID: "ses_1", TurnID: "turn_1", Actor: "engine",
		Action: "tool.start", Outcome: "ok", Target: "read_file",
		Detail: json.RawMessage(`{"args":{"token":"s3cret"},"b":2}`),
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if err := logger.Emit(ctx, Event{
		Time: base.Add(time.Second), SessionID: "ses_2", Actor: "api",
		Action: "api.request", Outcome: "error", Target: "GET /v1/x",
		Detail: json.RawMessage(`{"status":404}`),
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	events, err := logger.List(ctx, Filter{SessionID: "ses_1", Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("List len = %d, want 1", len(events))
	}
	if !strings.Contains(string(events[0].Detail), "[redacted]") ||
		strings.Contains(string(events[0].Detail), "s3cret") {
		t.Fatalf("detail not redacted: %s", events[0].Detail)
	}

	res, err := logger.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !res.OK || res.Checked != 2 {
		t.Fatalf("Verify = %+v, want ok with 2 events", res)
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	ctx := context.Background()
	logger, st := newTestLogger(t)

	if err := logger.Emit(ctx, Event{
		Time: time.Now().UTC(), Actor: "api", Action: "api.request", Outcome: "ok",
		Target: "GET /v1/healthz", Detail: json.RawMessage(`{"status":200}`),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := st.DB().ExecContext(ctx, `DROP TRIGGER audit_events_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx,
		`UPDATE audit_events SET detail_json = '{"status":500}' WHERE seq = 1`); err != nil {
		t.Fatal(err)
	}

	res, err := logger.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.OK || res.BrokenSeq != 1 || res.Reason == "" {
		t.Fatalf("Verify = %+v, want broken at seq 1", res)
	}
}
