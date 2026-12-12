package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newFileRegistry(t *testing.T, opts FileToolOptions) *Registry {
	t.Helper()
	r := newTestRegistry(t)
	if err := RegisterFileTools(r, opts); err != nil {
		t.Fatalf("RegisterFileTools: %v", err)
	}
	return r
}

func invokeFile(t *testing.T, r *Registry, ws, name, args string) Result {
	t.Helper()
	return r.Invoke(context.Background(), Call{
		ID:        "call_test",
		Name:      name,
		Arguments: json.RawMessage(args),
		Workspace: ws,
	}, InvokeOptions{})
}

func TestReadFile(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	cases := []struct {
		args    string
		want    string
		isError bool
	}{
		{`{"path":"a.txt"}`, "hello world", false},
		{`{"path":"a.txt","offset":6}`, "world", false},
		{`{"path":"a.txt","max_bytes":5}`, "hello", false},
		{`{"path":"a.txt","offset":6,"max_bytes":3}`, "wor", false},
		{`{"path":"a.txt","offset":100}`, "", false},
		{`{"path":"missing.txt"}`, "", true},
	}
	for _, tc := range cases {
		res := invokeFile(t, r, ws, "read_file", tc.args)
		if tc.isError {
			if !res.IsError {
				t.Fatalf("%s: expected error, got %+v", tc.args, res)
			}
			continue
		}
		if res.IsError {
			t.Fatalf("%s: unexpected error %+v", tc.args, res)
		}
		if res.Content != tc.want {
			t.Fatalf("%s: content = %q, want %q", tc.args, res.Content, tc.want)
		}
	}

	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	res := invokeFile(t, r, ws, "read_file", `{"path":"sub"}`)
	if !res.IsError {
		t.Fatalf("reading a directory should fail: %+v", res)
	}
}

func TestReadFileBinaryIsBase64(t *testing.T) {
	ws := t.TempDir()
	raw := []byte{0xff, 0x00, 0xfe, 0x01}
	if err := os.WriteFile(filepath.Join(ws, "bin.dat"), raw, 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, ws, "read_file", `{"path":"bin.dat"}`)
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	if res.Meta["encoding"] != "base64" {
		t.Fatalf("encoding = %q", res.Meta["encoding"])
	}
	if res.Content != base64.StdEncoding.EncodeToString(raw) {
		t.Fatalf("content = %q", res.Content)
	}
}

func TestReadFileRejectsEscapes(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	for _, args := range []string{
		`{"path":"../secret.txt"}`,
		`{"path":"/etc/passwd"}`,
	} {
		res := invokeFile(t, r, ws, "read_file", args)
		if !res.IsError || ResultOutcome(res) != OutcomeDenied {
			t.Fatalf("%s: result = %+v, want denied", args, res)
		}
	}

	if err := os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(ws, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	res := invokeFile(t, r, ws, "read_file", `{"path":"link.txt"}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("symlink escape result = %+v, want denied", res)
	}
}

func TestWriteFile(t *testing.T) {
	ws := t.TempDir()
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, ws, "write_file", `{"path":"sub/dir/b.txt","content":"hello"}`)
	if res.IsError {
		t.Fatalf("write_file: %+v", res)
	}
	data, err := os.ReadFile(filepath.Join(ws, "sub", "dir", "b.txt"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if string(data) != "hello" {
		t.Fatalf("file content = %q", data)
	}
	if res.Meta["path"] != "sub/dir/b.txt" || ResultOutcome(res) != OutcomeOK {
		t.Fatalf("result = %+v", res)
	}
	if matches, _ := filepath.Glob(filepath.Join(ws, "sub", "dir", ".agent-tmp-*")); len(matches) != 0 {
		t.Fatalf("leftover temp files: %v", matches)
	}

	res = invokeFile(t, r, ws, "write_file", `{"path":"missing/c.txt","content":"x","create_dirs":false}`)
	if !res.IsError {
		t.Fatalf("create_dirs=false should fail for missing parent: %+v", res)
	}
}

func TestWriteFileRejectsEscapesAndSymlinks(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, ws, "write_file", `{"path":"../evil.txt","content":"x"}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("escape result = %+v, want denied", res)
	}
	if _, err := os.Stat(filepath.Join(base, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("escape wrote outside workspace: %v", err)
	}

	outside := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	res = invokeFile(t, r, ws, "write_file", `{"path":"link.txt","content":"hacked"}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("symlink write result = %+v, want denied", res)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("read outside: %v", err)
	}
	if string(data) != "original" {
		t.Fatalf("outside file was modified: %q", data)
	}
}

func TestWriteFileSizeLimit(t *testing.T) {
	ws := t.TempDir()
	r := newFileRegistry(t, FileToolOptions{MaxFileBytes: 4})
	res := invokeFile(t, r, ws, "write_file", `{"path":"a.txt","content":"hello"}`)
	if !res.IsError {
		t.Fatalf("expected size limit error: %+v", res)
	}
}

type listPayload struct {
	Path      string      `json:"path"`
	Entries   []listEntry `json:"entries"`
	Truncated bool        `json:"truncated"`
}

func decodeList(t *testing.T, res Result) listPayload {
	t.Helper()
	var p listPayload
	if err := json.Unmarshal([]byte(res.Content), &p); err != nil {
		t.Fatalf("decode list: %v (%q)", err, res.Content)
	}
	return p
}

func TestListDir(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "sub", "deep"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for path, content := range map[string]string{
		"a.txt":         "aaa",
		"sub/b.txt":     "bb",
		"sub/deep/c.md": "c",
	} {
		if err := os.WriteFile(filepath.Join(ws, path), []byte(content), 0o644); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, ws, "list_dir", `{}`)
	if res.IsError {
		t.Fatalf("list: %+v", res)
	}
	p := decodeList(t, res)
	if p.Path != "." {
		t.Fatalf("path = %q", p.Path)
	}
	if !hasEntry(p, "a.txt", "file") || !hasEntry(p, "sub", "dir") {
		t.Fatalf("default listing = %+v", p.Entries)
	}
	if hasEntry(p, "sub/b.txt", "file") {
		t.Fatalf("default depth must not recurse: %+v", p.Entries)
	}

	res = invokeFile(t, r, ws, "list_dir", `{"max_depth":2}`)
	if !hasEntry(decodeList(t, res), "sub/b.txt", "file") {
		t.Fatalf("depth 2 listing missing sub/b.txt: %+v", res.Content)
	}

	res = invokeFile(t, r, ws, "list_dir", `{"path":"sub"}`)
	sub := decodeList(t, res)
	if sub.Path != "sub" || !hasEntry(sub, "b.txt", "file") || !hasEntry(sub, "deep", "dir") {
		t.Fatalf("sub listing = %+v", sub)
	}

	res = invokeFile(t, r, ws, "list_dir", `{"limit":1}`)
	limited := decodeList(t, res)
	if !limited.Truncated || len(limited.Entries) != 1 {
		t.Fatalf("limited listing = %+v", limited)
	}

	res = invokeFile(t, r, ws, "list_dir", `{"path":"a.txt"}`)
	if !res.IsError {
		t.Fatalf("listing a file should fail: %+v", res)
	}

	res = invokeFile(t, r, ws, "list_dir", `{"path":".."}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("list escape result = %+v, want denied", res)
	}
}

func TestListDirDoesNotFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "leak.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "linkdir")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, ws, "list_dir", `{"max_depth":3}`)
	if res.IsError {
		t.Fatalf("list: %+v", res)
	}
	p := decodeList(t, res)
	if !hasEntry(p, "linkdir", "symlink") {
		t.Fatalf("symlink not reported: %+v", p.Entries)
	}
	if hasEntry(p, "linkdir/leak.txt", "file") {
		t.Fatalf("followed symlink outside workspace: %+v", p.Entries)
	}
}

func TestFileToolSchemasRejectOutOfRange(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	cases := []string{
		`{"path":"a.txt","max_bytes":2000000}`,
		`{"path":"a.txt","extra":true}`,
		`{"path":"a.txt","offset":-1}`,
	}
	for _, args := range cases {
		res := invokeFile(t, r, ws, "read_file", args)
		if !res.IsError || !strings.Contains(res.Content, "invalid_arguments") {
			t.Fatalf("%s: result = %+v, want invalid_arguments", args, res)
		}
	}

	for _, args := range []string{`{"max_depth":9}`, `{"limit":5000}`, `{"path":1}`} {
		res := invokeFile(t, r, ws, "list_dir", args)
		if !res.IsError || !strings.Contains(res.Content, "invalid_arguments") {
			t.Fatalf("%s: result = %+v, want invalid_arguments", args, res)
		}
	}

	res := invokeFile(t, r, ws, "write_file", `{"path":"b.txt"}`)
	if !res.IsError || !strings.Contains(res.Content, "invalid_arguments") {
		t.Fatalf("missing content result = %+v", res)
	}
}

func hasEntry(p listPayload, path, typ string) bool {
	for _, e := range p.Entries {
		if e.Path == path && e.Type == typ {
			return true
		}
	}
	return false
}

func TestFileToolsSpecs(t *testing.T) {
	r := newFileRegistry(t, FileToolOptions{})
	specs := r.Specs(nil)
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	got := strings.Join(names, ",")
	if got != "list_dir,read_file,write_file" {
		t.Fatalf("spec names = %q", got)
	}
	for _, s := range specs {
		if len(s.Parameters) == 0 {
			t.Fatalf("%s has empty parameters", s.Name)
		}
	}
}
