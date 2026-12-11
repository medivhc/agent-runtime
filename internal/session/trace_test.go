package session

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

type sessionTraceEvent struct {
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func readSessionTrace(t *testing.T, dir string) []sessionTraceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []sessionTraceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev sessionTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode: %v (%q)", err, line)
			}
			out = append(out, ev)
		}
		_ = f.Close()
	}
	return out
}

func sessionTraceByName(events []sessionTraceEvent, name string) (sessionTraceEvent, bool) {
	for _, ev := range events {
		if ev.Event == name {
			return ev, true
		}
	}
	return sessionTraceEvent{}, false
}

func TestSessionLifecycleEmitsTrace(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	m, _, _ := newTestManager(t)
	ctx, span := tracing.Start(context.Background(), "test.session")
	wantTrace := tracing.SpanTraceID(span)

	s, err := m.Create(ctx, CreateOptions{
		Title:     "traced",
		Provider:  "openai",
		Model:     "gpt-test",
		Workspace: "/tmp/workspace",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := m.EnqueueTurn(ctx, s.ID, "hello"); err != nil {
		t.Fatalf("EnqueueTurn: %v", err)
	}
	turn, err := m.ClaimNextTurn(ctx, s.ID)
	if err != nil {
		t.Fatalf("ClaimNextTurn: %v", err)
	}
	if turn == nil {
		t.Fatal("ClaimNextTurn returned nil")
	}
	if err := m.FinishTurn(ctx, turn.ID, TurnCompleted, domain.FinishStop, "", ""); err != nil {
		t.Fatalf("FinishTurn: %v", err)
	}
	if _, err := m.CancelQueued(ctx, s.ID, "test cleanup"); err != nil {
		t.Fatalf("CancelQueued: %v", err)
	}
	tracing.End(ctx, span)

	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readSessionTrace(t, dir)

	for _, name := range []string{"session.create", "turn.enqueue", "turn.claim", "turn.finish", "session.cancel"} {
		ev, ok := sessionTraceByName(events, name)
		if !ok {
			t.Fatalf("missing event %q in %+v", name, events)
		}
		if ev.Trace != wantTrace {
			t.Fatalf("%s trace = %q, want %q", name, ev.Trace, wantTrace)
		}
	}

	created, _ := sessionTraceByName(events, "session.create")
	if created.KV["session"] != s.ID || created.KV["provider"] != "openai" {
		t.Fatalf("session.create kv = %+v", created.KV)
	}
	finished, _ := sessionTraceByName(events, "turn.finish")
	if finished.KV["status"] != string(TurnCompleted) || finished.KV["reason"] != string(domain.FinishStop) {
		t.Fatalf("turn.finish kv = %+v", finished.KV)
	}
}
