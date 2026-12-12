package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExpandHomeUsesPlatformHome ensures the "~" prefix resolves through the
// platform home directory (HOME on Unix, USERPROFILE on Windows).
func TestExpandHomeUsesPlatformHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("home directory unavailable: %v", err)
	}
	if got, want := ExpandHome("~"), home; got != want {
		t.Fatalf("ExpandHome(~) = %q, want %q", got, want)
	}
	if got, want := ExpandHome("~/agent-runtime"), filepath.Join(home, "agent-runtime"); got != want {
		t.Fatalf("ExpandHome(~/agent-runtime) = %q, want %q", got, want)
	}
	if got := ExpandHome("relative/path"); got != "relative/path" {
		t.Fatalf("ExpandHome(relative/path) = %q, want unchanged", got)
	}
}

// TestTokenPathStaysInsideDataDir covers spaces, Unicode and nested data
// directories. It runs on every platform in the CI matrix.
func TestTokenPathStaysInsideDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent data", "子目录")
	got := TokenPath(dir)
	want := filepath.Join(dir, "api-token")
	if got != want {
		t.Fatalf("TokenPath = %q, want %q", got, want)
	}
	rel, err := filepath.Rel(dir, got)
	if err != nil {
		t.Fatalf("Rel: %v", err)
	}
	if rel != "api-token" || strings.Contains(rel, "..") {
		t.Fatalf("token path escaped data dir: rel=%q", rel)
	}
}
