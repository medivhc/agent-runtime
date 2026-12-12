package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestEnsureCreatesAndValidatesTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	token, err := Ensure(path)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(token) < minTokenLen {
		t.Fatalf("token too short: %q", token)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("mode = %04o, want 0600", got)
		}
	}
	again, err := Ensure(path)
	if err != nil || again != token {
		t.Fatalf("Ensure again = %q, %v; want stable token", again, err)
	}
	if raw, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(raw)) != token {
		t.Fatalf("first line = %q, %v; want bare token", raw, err)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Ensure(path); err == nil {
			t.Fatal("Ensure accepted a token file with wide permissions")
		}
		if _, err := Load(path); err == nil {
			t.Fatal("Load accepted a token file with wide permissions")
		}
	}
}

func TestLoadClientsAndAuthenticate(t *testing.T) {
	path := writeTokenFile(t, `
# comment
`+strings.Repeat("a", 40)+`
nexus:`+strings.Repeat("b", 40)+`
ops:`+strings.Repeat("c", 40)+`
`)
	mgr, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := mgr.ClientIDs(); strings.Join(got, ",") != "default,nexus,ops" {
		t.Fatalf("clients = %v", got)
	}
	cases := map[string]string{
		strings.Repeat("a", 40): DefaultClientID,
		strings.Repeat("b", 40): "nexus",
		strings.Repeat("c", 40): "ops",
	}
	for token, want := range cases {
		got, ok := mgr.Authenticate(token)
		if !ok || got != want {
			t.Fatalf("Authenticate(%q) = %q,%v; want %q,true", token, got, ok, want)
		}
	}
	if _, ok := mgr.Authenticate("wrong"); ok {
		t.Fatal("Authenticate accepted a wrong token")
	}
	if _, ok := mgr.Authenticate(""); ok {
		t.Fatal("Authenticate accepted an empty token")
	}
}

func TestLoadRejectsMalformedFiles(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty", "# only comments\n\n"},
		{"short", "abc\n"},
		{"duplicate", strings.Repeat("a", 40) + "\n" + strings.Repeat("a", 40) + "\n"},
		{"empty client", ":" + strings.Repeat("a", 40) + "\n"},
		{"bad client", "bad client:" + strings.Repeat("a", 40) + "\n"},
		{"whitespace token", "default:" + strings.Repeat("a", 40) + " b\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTokenFile(t, tc.body)
			if _, err := Load(path); err == nil {
				t.Fatal("Load succeeded, want error")
			}
		})
	}
}

func TestManagerReloadsAndFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	first, err := Ensure(path)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Authenticate(first); !ok {
		t.Fatal("first token rejected")
	}

	second, err := Add(path, "nexus")
	if err != nil {
		t.Fatal(err)
	}
	// Make the mtime change deterministic on coarse filesystems.
	time.Sleep(10 * time.Millisecond)
	if _, err := Add(path, "ops"); err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Authenticate(second.Token); !ok {
		t.Fatal("hot reload did not pick up the added token")
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, ok := mgr.Authenticate(first); ok {
			t.Fatal("authentication did not fail closed after permissions widened")
		}
		if err := mgr.LastError(); err == nil {
			t.Fatal("LastError is nil after a failed reload")
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := mgr.Authenticate(first); !ok {
			t.Fatal("authentication did not recover after permissions were fixed")
		}
	}
}

func TestAddRotateRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	current, err := Ensure(path)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := Add(path, "nexus")
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Authenticate(extra.Token); !ok {
		t.Fatal("added token rejected")
	}

	rotated, err := Rotate(path, DefaultClientID, 2)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{rotated.Token, current} {
		if _, ok := mgr.Authenticate(token); !ok {
			t.Fatalf("rotation-grace token rejected: %.8s", token)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if lines[0] != rotated.Token {
		t.Fatalf("first line = %q, want rotated default token", lines[0])
	}

	// A second rotation keeps at most two default tokens: the new one and the
	// previous current, dropping the oldest.
	rotated2, err := Rotate(path, DefaultClientID, 2)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Authenticate(rotated.Token); !ok {
		t.Fatal("previous rotation token should remain valid")
	}
	if _, ok := mgr.Authenticate(current); ok {
		t.Fatal("oldest rotation token should have been dropped")
	}
	if _, ok := mgr.Authenticate(rotated2.Token); !ok {
		t.Fatal("new rotation token rejected")
	}
	if _, ok := mgr.Authenticate(extra.Token); !ok {
		t.Fatal("non-default client token was lost during rotation")
	}

	removed, err := Remove(path, "nexus")
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	mgr, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Authenticate(extra.Token); ok {
		t.Fatal("removed token still authenticates")
	}
}

func TestAddAfterRotationKeepsNewestTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	first, err := Ensure(path)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := Rotate(path, DefaultClientID, 2)
	if err != nil {
		t.Fatal(err)
	}
	added, err := Add(path, DefaultClientID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Rotate(path, DefaultClientID, 2)
	if err != nil {
		t.Fatal(err)
	}

	mgr, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{again.Token, added.Token} {
		if _, ok := mgr.Authenticate(token); !ok {
			t.Fatalf("newest token rejected after rotation: %.8s", token)
		}
	}
	for _, token := range []string{rotated.Token, first} {
		if _, ok := mgr.Authenticate(token); ok {
			t.Fatalf("stale token still accepted after two rotations: %.8s", token)
		}
	}
}

func TestRemoveRefusesLastToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-token")
	if _, err := Ensure(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(path, DefaultClientID); err == nil {
		t.Fatal("Remove deleted the last token")
	}
}

func TestRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-token")
	if _, err := Ensure(target); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "api-token")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := Load(link); err == nil {
		t.Fatal("Load followed a symlink")
	}
}

func writeTokenFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api-token")
	if err := os.WriteFile(path, []byte(strings.TrimLeft(body, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
