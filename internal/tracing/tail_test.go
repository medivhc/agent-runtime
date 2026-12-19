package tracing

import (
	"strings"
	"testing"
)

func TestTailReturnsRecentLinesAndEmptyWhenDisabled(t *testing.T) {
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := Tail(200); got != "" {
		t.Fatalf("Tail when disabled = %q, want empty", got)
	}

	initTestTracer(t)
	Event(nil, LevelInfo, "tail.one")
	Event(nil, LevelInfo, "tail.two")
	text := Tail(2)
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 2 {
		t.Fatalf("Tail(2) = %q, want 2 lines", text)
	}
	if !strings.Contains(lines[0], `"event":"tail.one"`) && !strings.Contains(lines[0], `"event":"span.start"`) {
		t.Fatalf("first tail line = %q", lines[0])
	}
	if !strings.Contains(text, "tail.two") {
		t.Fatalf("Tail(2) did not include the latest event: %q", text)
	}
	if strings.Count(text, "\n") != 2 {
		t.Fatalf("Tail should end each line with newline: %q", text)
	}
	if !strings.Contains(Tail(1), "tail.two") {
		t.Fatalf("Tail(1) = %q, want latest event tail.two", Tail(1))
	}
}

func TestFromEnvPLTNPrefix(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")
	t.Setenv("PLTN_TRACE", "on")
	t.Setenv("AGENT_TRACE_DIR", "/tmp/legacy-trace")
	t.Setenv("PLTN_TRACE_DIR", "/tmp/pltn-trace")
	t.Setenv("AGENT_TRACE_LEVEL", "warn")
	t.Setenv("PLTN_TRACE_LEVEL", "debug")
	t.Setenv("AGENT_TRACE_CAPACITY", "128")
	t.Setenv("PLTN_TRACE_CAPACITY", "2048")

	cfg := FromEnv()
	if !cfg.Enabled {
		t.Fatal("PLTN_TRACE=on should override AGENT_TRACE=off")
	}
	if cfg.Dir != "/tmp/pltn-trace" {
		t.Fatalf("Dir = %q, want /tmp/pltn-trace", cfg.Dir)
	}
	if cfg.MinLevel != LevelDebug {
		t.Fatalf("MinLevel = %v, want debug", cfg.MinLevel)
	}
	if cfg.Capacity != 2048 {
		t.Fatalf("Capacity = %d, want 2048", cfg.Capacity)
	}

	t.Setenv("PLTN_TRACE", "off")
	if FromEnv().Enabled {
		t.Fatal("PLTN_TRACE=off should disable tracing")
	}
}
