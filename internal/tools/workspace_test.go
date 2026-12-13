package tools

// Direct tests for the workspace path-safety helpers and argument-decoding
// seam. Invoke-level tests cover the happy paths; these pin the guard rails
// that must never regress (escape rejection, symlink traversal, partial writes).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCleanRelPathBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		rel       string
		allowRoot bool
		want      string
		wantErr   bool
		denied    bool
	}{
		{name: "empty", rel: "", wantErr: true},
		{name: "nul byte", rel: "a\x00b", wantErr: true},
		{name: "too long", rel: strings.Repeat("a", 4097), wantErr: true},
		{name: "absolute", rel: "/etc/passwd", denied: true},
		{name: "parent", rel: "..", denied: true},
		{name: "parent nested", rel: "../secret", denied: true},
		{name: "root not allowed", rel: ".", denied: true},
		{name: "root allowed", rel: ".", allowRoot: true, want: "."},
		{name: "collapses dot segments", rel: "sub/../file.txt", want: "file.txt"},
		{name: "plain relative", rel: "dir/file.txt", want: "dir/file.txt"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cleanRelPath(tc.rel, tc.allowRoot)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("cleanRelPath(%q) = %q, want error", tc.rel, got)
				}
				return
			}
			if tc.denied {
				var denied *DeniedError
				if !errors.As(err, &denied) {
					t.Fatalf("cleanRelPath(%q) error = %v, want DeniedError", tc.rel, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("cleanRelPath(%q): %v", tc.rel, err)
			}
			if got != tc.want {
				t.Fatalf("cleanRelPath(%q) = %q, want %q", tc.rel, got, tc.want)
			}
		})
	}
}

func TestWorkspaceRootValidation(t *testing.T) {
	if _, err := workspaceRoot("  "); err == nil {
		t.Fatal("empty workspace should fail")
	}
	if _, err := workspaceRoot(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing workspace should fail")
	}

	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if _, err := workspaceRoot(file); err == nil {
		t.Fatal("file workspace should fail")
	}

	dir := t.TempDir()
	got, err := workspaceRoot(dir)
	if err != nil {
		t.Fatalf("workspaceRoot: %v", err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got != want {
		t.Fatalf("workspaceRoot = %q, want %q", got, want)
	}
}

func TestWithinRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	inside := filepath.Join(root, "a", "b")
	outside := filepath.Join(filepath.Dir(root), "other")

	if !withinRoot(root, root) {
		t.Fatal("root should be within itself")
	}
	if !withinRoot(root, inside) {
		t.Fatal("nested path should be within root")
	}
	if withinRoot(root, outside) {
		t.Fatal("sibling path should be outside root")
	}
	if !withinRoot(root, filepath.Join(root, "..", "root", "a")) {
		t.Fatal("lexical parent segment resolving back inside should pass")
	}
}

func TestEnsureDirRejectsSymlinkedComponent(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	if err := ensureDir(root, "."); err != nil {
		t.Fatalf("ensureDir(root): %v", err)
	}
	if err := ensureDir(root, ""); err != nil {
		t.Fatalf("ensureDir(empty): %v", err)
	}
	var denied *DeniedError
	if err := ensureDir(root, "link/sub"); !errors.As(err, &denied) {
		t.Fatalf("symlink component error = %v, want DeniedError", err)
	}
	if err := ensureDir(root, ".."); !errors.As(err, &denied) {
		t.Fatalf("parent component error = %v, want DeniedError", err)
	}

	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := ensureDir(root, "file"); err == nil {
		t.Fatal("file component should not be created as a directory")
	}

	if err := ensureDir(root, "a/b/c"); err != nil {
		t.Fatalf("create nested dirs: %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, "a/b/c")); err != nil || !info.IsDir() {
		t.Fatalf("nested dirs missing: %v", err)
	}
}

func TestPrepareWriteTargetBoundaries(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}

	abs, display, err := prepareWriteTarget(root, "a/b.txt", true)
	if err != nil {
		t.Fatalf("prepareWriteTarget create_dirs: %v", err)
	}
	if display != "a/b.txt" || filepath.Dir(abs) != filepath.Join(root, "a") {
		t.Fatalf("target = %q / %q", abs, display)
	}

	if _, _, err := prepareWriteTarget(root, "missing/b.txt", false); err == nil {
		t.Fatal("missing parent with create_dirs=false should fail")
	}

	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	var denied *DeniedError
	if _, _, err := prepareWriteTarget(root, "escape/file.txt", true); !errors.As(err, &denied) {
		t.Fatalf("symlinked parent error = %v, want DeniedError", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "file-link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, _, err := prepareWriteTarget(root, "file-link", false); !errors.As(err, &denied) {
		t.Fatalf("symlink target error = %v, want DeniedError", err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatalf("mkdir dir: %v", err)
	}
	if _, _, err := prepareWriteTarget(root, "dir", false); err == nil {
		t.Fatal("directory target should fail")
	}
}

func TestAtomicWriteReplacesContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.txt")
	if err := atomicWrite(path, []byte("first"), 0o644); err != nil {
		t.Fatalf("atomicWrite first: %v", err)
	}
	if err := atomicWrite(path, []byte("second"), 0o600); err != nil {
		t.Fatalf("atomicWrite second: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "second" {
		t.Fatalf("content = %q", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
		}
	}

	if err := atomicWrite(filepath.Join(dir, "missing", "out.txt"), []byte("x"), 0o644); err == nil {
		t.Fatal("atomicWrite into a missing directory should fail")
	}
}

func TestDeniedErrorMessages(t *testing.T) {
	var nilDenied *DeniedError
	if got := nilDenied.Error(); got != ErrDenied.Error() {
		t.Fatalf("nil DeniedError = %q", got)
	}
	if got := (&DeniedError{}).Error(); got != ErrDenied.Error() {
		t.Fatalf("empty DeniedError = %q", got)
	}
	denied := &DeniedError{Reason: "escape"}
	if got := denied.Error(); got != ErrDenied.Error()+": escape" {
		t.Fatalf("DeniedError = %q", got)
	}
	if !errors.Is(denied, ErrDenied) {
		t.Fatal("DeniedError should unwrap to ErrDenied")
	}

	r := newTestRegistry(t)
	if err := RegisterFileTools(r, FileToolOptions{}); err != nil {
		t.Fatalf("first RegisterFileTools: %v", err)
	}
	if err := RegisterFileTools(r, FileToolOptions{}); !errors.Is(err, ErrDuplicateTool) {
		t.Fatalf("second RegisterFileTools error = %v, want ErrDuplicateTool", err)
	}
}

func TestToolCallRejectsMalformedArguments(t *testing.T) {
	ws := t.TempDir()
	calls := []struct {
		name string
		tool Tool
	}{
		{name: "read_file", tool: NewReadFile(FileToolOptions{})},
		{name: "write_file", tool: NewWriteFile(FileToolOptions{})},
		{name: "list_dir", tool: NewListDir(FileToolOptions{})},
		{name: "run_command", tool: NewRunCommand(CommandOptions{Runner: &fakeSandbox{}})},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.tool.Call(context.Background(), Call{
				Name:      tc.name,
				Arguments: json.RawMessage(`{"broken":`),
				Workspace: ws,
			})
			if err == nil || !strings.HasPrefix(err.Error(), "invalid arguments:") {
				t.Fatalf("Call error = %v, want invalid arguments", err)
			}
		})
	}
}
