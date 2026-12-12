package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckArgvRequiresAllowlist(t *testing.T) {
	p := Policy{}
	err := p.CheckArgv([]string{"echo", "hi"})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("empty allowlist error = %v, want ErrDenied", err)
	}
}

func TestCheckArgvMatchesNamesAndAbsolutePaths(t *testing.T) {
	echo, err := lookPath("echo")
	if err != nil {
		t.Skipf("echo not available: %v", err)
	}
	name := filepath.Base(echo)

	cases := []struct {
		name    string
		allow   []string
		argv    []string
		wantErr bool
	}{
		{name: "name match", allow: []string{name}, argv: []string{name, "hi"}},
		{name: "absolute match", allow: []string{echo}, argv: []string{echo, "hi"}},
		{name: "absolute path with name allowlist is rejected", allow: []string{name}, argv: []string{echo, "hi"}, wantErr: true},
		{name: "name with absolute allowlist is rejected", allow: []string{echo}, argv: []string{name, "hi"}, wantErr: true},
		{name: "unknown command", allow: []string{name}, argv: []string{"definitely-not-a-command"}, wantErr: true},
		{name: "relative path", allow: []string{"../bin/echo"}, argv: []string{"../bin/echo"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Policy{CommandAllow: tc.allow}.CheckArgv(tc.argv)
			if tc.wantErr {
				if !errors.Is(err, ErrDenied) {
					t.Fatalf("CheckArgv(%v) = %v, want ErrDenied", tc.argv, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckArgv(%v): %v", tc.argv, err)
			}
		})
	}
}

func TestCheckArgvRejectsMalformedArgv(t *testing.T) {
	p := Policy{CommandAllow: []string{"echo"}}
	for _, argv := range [][]string{
		nil,
		{},
		{""},
		{"echo", "bad\x00arg"},
		{"echo", strings.Repeat("x", maxArgBytes+1)},
	} {
		if err := p.CheckArgv(argv); !errors.Is(err, ErrDenied) {
			t.Fatalf("CheckArgv(%v) = %v, want ErrDenied", argv, err)
		}
	}
}

func TestResolvePathRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "secret-link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	p := Policy{WorkspaceRoot: root}
	if got, err := p.ResolvePath("sub/a.txt", false); err != nil || !strings.HasSuffix(got, filepath.Join("sub", "a.txt")) {
		t.Fatalf("resolve normal = %q, %v", got, err)
	}
	for _, rel := range []string{"../outside", "/etc/passwd", "escape/secret", "secret-link", "a\x00b"} {
		if _, err := p.ResolvePath(rel, false); !errors.Is(err, ErrDenied) && err == nil {
			t.Fatalf("ResolvePath(%q) = nil, want error", rel)
		}
	}
	if _, err := p.ResolvePath("escape/new.txt", true); !errors.Is(err, ErrDenied) {
		t.Fatalf("write through symlinked parent = %v, want ErrDenied", err)
	}
	if _, err := p.ResolvePath("sub/new.txt", true); err != nil {
		t.Fatalf("write normal: %v", err)
	}
}

func TestFilterEnvDropsSecrets(t *testing.T) {
	p := Policy{EnvAllow: []string{"DEMO_ALLOWED"}}
	got := p.filterEnv([]string{
		"DEMO_ALLOWED=1",
		"DEMO_SECRET=leak",
		"LD_PRELOAD=/tmp/evil.so",
		"HOME=/elsewhere",
	})
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "DEMO_ALLOWED=1") {
		t.Fatalf("allowed env missing: %q", joined)
	}
	for _, bad := range []string{"DEMO_SECRET=leak", "LD_PRELOAD", "HOME=/elsewhere"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("filtered env contains %q: %q", bad, joined)
		}
	}
}

func TestDetectCapabilities(t *testing.T) {
	c := DetectCapabilities()
	if c.Platform != runtime.GOOS {
		t.Fatalf("platform = %q, want %q", c.Platform, runtime.GOOS)
	}
	if !c.ProcessGroup {
		t.Skip("platform does not provide process groups")
	}
}

func TestDeniedError(t *testing.T) {
	var nilErr *DeniedError
	if nilErr.Error() != ErrDenied.Error() {
		t.Fatalf("nil error = %q", nilErr.Error())
	}
	err := &DeniedError{Reason: "command not allowed"}
	if !errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), "command not allowed") {
		t.Fatalf("denied error = %v", err)
	}
}

func lookPath(name string) (string, error) {
	for _, dir := range safePathDirs() {
		for _, candidate := range executableCandidates(name) {
			p := filepath.Join(dir, candidate)
			if info, err := os.Stat(p); err == nil && isExecutableFile(info) {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found in safe path", name)
}
