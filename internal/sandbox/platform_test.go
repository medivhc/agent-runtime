package sandbox

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildEnvUsesPlatformSafePath(t *testing.T) {
	p := Policy{EnvAllow: []string{"DEMO_ALLOWED"}}
	env := p.buildEnv(t.TempDir(), []string{"DEMO_ALLOWED=1", "DEMO_SECRET=leak"})
	values := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			values[k] = v
		}
	}
	path := values["PATH"]
	if runtime.GOOS == "windows" {
		if !strings.Contains(path, ";") {
			t.Fatalf("Windows PATH = %q, want ;-separated", path)
		}
		if !strings.Contains(strings.ToLower(path), "system32") {
			t.Fatalf("Windows PATH = %q, want System32", path)
		}
		if values["TEMP"] == "" || values["TMP"] == "" {
			t.Fatalf("Windows TEMP/TMP missing: %v", values)
		}
	} else {
		if !strings.Contains(path, ":") || !strings.Contains(path, "/usr/bin") {
			t.Fatalf("Unix PATH = %q", path)
		}
		if values["TMPDIR"] == "" {
			t.Fatalf("Unix TMPDIR missing: %v", values)
		}
	}
	if values["DEMO_SECRET"] != "" {
		t.Fatalf("secret env leaked: %v", values)
	}
	if values["HOME"] == "" || values["USERPROFILE"] == "" {
		t.Fatalf("home env missing: %v", values)
	}
}

func TestResolvePathRejectsRootedPaths(t *testing.T) {
	root := t.TempDir()
	p := Policy{WorkspaceRoot: root}
	rel := "/etc/passwd"
	if runtime.GOOS == "windows" {
		rel = `\Windows\System32\drivers\etc\hosts`
	}
	if _, err := p.ResolvePath(rel, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("ResolvePath(%q) = %v, want ErrDenied", rel, err)
	}
	if _, err := p.ResolvePath(filepath.Join("sub", "..", ".."), true); !errors.Is(err, ErrDenied) {
		t.Fatalf("ResolvePath(parent escape) = %v, want ErrDenied", err)
	}
}
