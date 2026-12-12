package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFileToolsHandlePlatformPaths exercises workspace paths containing spaces
// and non-ASCII characters, which are common on Windows ("C:\Users\张三\My
// Documents") and Android/Termux homes.
func TestFileToolsHandlePlatformPaths(t *testing.T) {
	base := filepath.Join(t.TempDir(), "agent workspace", "子目录")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	r := newFileRegistry(t, FileToolOptions{})

	res := invokeFile(t, r, base, "write_file", `{"path":"sub dir/说明.txt","content":"hello 平台"}`)
	if res.IsError {
		t.Fatalf("write_file: %+v", res)
	}
	res = invokeFile(t, r, base, "read_file", `{"path":"sub dir/说明.txt"}`)
	if res.IsError {
		t.Fatalf("read_file: %+v", res)
	}
	if res.Content != "hello 平台" {
		t.Fatalf("content = %q", res.Content)
	}
	res = invokeFile(t, r, base, "list_dir", `{"max_depth":2}`)
	if res.IsError {
		t.Fatalf("list_dir: %+v", res)
	}
}
