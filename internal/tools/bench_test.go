package tools

// Tool core-path microbenchmarks (P30).
//
// They cover the pieces of a tool call that run on every model step: registry
// lookup, advertised spec cloning, JSON-schema validation and the full
// Registry.Invoke path for the built-in file tools (argument validation,
// workspace confinement, file I/O, result redaction/limit handling).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func benchRegistry(b *testing.B) *Registry {
	b.Helper()
	r := NewRegistry(NewJSONSchemaValidator())
	if err := RegisterFileTools(r, FileToolOptions{}); err != nil {
		b.Fatalf("register file tools: %v", err)
	}
	return r
}

// BenchmarkRegistryLookup measures the read-locked map lookup performed before
// every tool call.
func BenchmarkRegistryLookup(b *testing.B) {
	r := benchRegistry(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := r.Lookup("read_file"); !ok {
			b.Fatal("read_file not registered")
		}
	}
}

// BenchmarkRegistrySpecs measures the advertised-tool path used to build each
// provider request.
func BenchmarkRegistrySpecs(b *testing.B) {
	r := benchRegistry(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if specs := r.Specs(nil); len(specs) != 3 {
			b.Fatalf("specs = %d, want 3", len(specs))
		}
	}
}

// BenchmarkSchemaValidateReadFile measures argument validation against the
// compiled read_file schema.
func BenchmarkSchemaValidateReadFile(b *testing.B) {
	compiled, err := NewJSONSchemaValidator().Compile(json.RawMessage(readFileSchema))
	if err != nil {
		b.Fatalf("compile read_file schema: %v", err)
	}
	args := json.RawMessage(`{"path":"notes.txt","offset":0,"max_bytes":4096}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := compiled.Validate(args); err != nil {
			b.Fatalf("validate: %v", err)
		}
	}
}

// BenchmarkReadFileInvoke measures the full Invoke path for read_file against
// a 4 KiB file that stays in the page cache.
func BenchmarkReadFileInvoke(b *testing.B) {
	r := benchRegistry(b)
	ws := b.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"),
		[]byte(strings.Repeat("x", 4096)), 0o644); err != nil {
		b.Fatalf("seed file: %v", err)
	}
	ctx := context.Background()
	call := Call{
		ID:        "call_bench",
		SessionID: "ses_bench",
		TurnID:    "turn_bench",
		Name:      "read_file",
		Arguments: json.RawMessage(`{"path":"notes.txt"}`),
		Workspace: ws,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := r.Invoke(ctx, call, InvokeOptions{})
		if res.IsError {
			b.Fatalf("read_file failed: %s", res.Content)
		}
	}
}

// BenchmarkWriteFileInvoke measures the full Invoke path for write_file,
// including the atomic temp-file + fsync + rename sequence. It deliberately
// runs in a fresh temp workspace so each iteration overwrites the same file.
func BenchmarkWriteFileInvoke(b *testing.B) {
	r := benchRegistry(b)
	ws := b.TempDir()
	content := strings.Repeat("bench", 256) // 1 KiB
	args, err := json.Marshal(map[string]any{
		"path":    "bench/out.txt",
		"content": content,
	})
	if err != nil {
		b.Fatalf("marshal args: %v", err)
	}
	ctx := context.Background()
	call := Call{
		ID:        "call_bench",
		SessionID: "ses_bench",
		TurnID:    "turn_bench",
		Name:      "write_file",
		Arguments: args,
		Workspace: ws,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := r.Invoke(ctx, call, InvokeOptions{})
		if res.IsError {
			b.Fatalf("write_file failed: %s", res.Content)
		}
	}
}
