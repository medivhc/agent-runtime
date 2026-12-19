package tracing

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailHardeningSkipsCorruptAndUnsafeSegments(t *testing.T) {
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	dir := t.TempDir()
	legacyDir := t.TempDir()

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("tracekit-1-1.ndjson", "{\"event\":\"one\"}\nnot-json\n{\"event\":\"partial\"}")
	write("tracekit-2-1.ndjson", "{\"event\":\"two\"}\r\n\n{\"event\":\"three\"}\n")
	write("tracekit-3-1.ndjson", "{\"event\":\"huge\",\"pad\":\""+strings.Repeat("x", maxTraceTailLineBytes)+"\"}\n")

	outside := filepath.Join(t.TempDir(), "outside.ndjson")
	if err := os.WriteFile(outside, []byte("{\"event\":\"symlink\"}\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "tracekit-0-link.ndjson")); err != nil {
		t.Logf("symlink unavailable, skipping symlink assertion: %v", err)
	}

	t.Setenv("AGENT_TRACE", "")
	t.Setenv("PLTN_TRACE", "")
	t.Setenv("AGENT_TRACE_DIR", legacyDir)
	t.Setenv("PLTN_TRACE_DIR", dir)

	want := "{\"event\":\"one\"}\n{\"event\":\"two\"}\n{\"event\":\"three\"}\n"
	if got := Tail(200); got != want {
		t.Fatalf("Tail(200) = %q, want %q", got, want)
	}
	if got := Tail(2); got != "{\"event\":\"two\"}\n{\"event\":\"three\"}\n" {
		t.Fatalf("Tail(2) = %q", got)
	}
	if got := Tail(1); got != "{\"event\":\"three\"}\n" {
		t.Fatalf("Tail(1) = %q", got)
	}

	// PLTN_TRACE_DIR wins over the legacy directory; removing it falls back.
	t.Setenv("PLTN_TRACE_DIR", "")
	if got := Tail(200); got != "" {
		t.Fatalf("Tail with empty PLTN_TRACE_DIR should read empty legacy dir, got %q", got)
	}
	t.Setenv("AGENT_TRACE_DIR", dir)
	if got := Tail(1); got != "{\"event\":\"three\"}\n" {
		t.Fatalf("Tail legacy fallback = %q", got)
	}

	// An explicit PLTN_TRACE=off disables even an otherwise readable directory.
	t.Setenv("PLTN_TRACE", "off")
	if got := Tail(200); got != "" {
		t.Fatalf("Tail with PLTN_TRACE=off = %q, want empty", got)
	}
}
