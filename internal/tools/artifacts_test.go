package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInvokeTruncatesToArtifact(t *testing.T) {
	ws := t.TempDir()
	full := strings.Repeat("A", 1000) + "END"

	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("big", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: full}, nil
		},
	})

	res := r.Invoke(context.Background(), Call{
		ID:        "call_artifact1",
		Name:      "big",
		Arguments: json.RawMessage(`{}`),
		Workspace: ws,
	}, InvokeOptions{MaxResultBytes: 100})

	if !res.Truncated || res.Meta["truncated"] != "true" {
		t.Fatalf("result not marked truncated: %+v", res)
	}
	if len(res.Content) > 100 {
		t.Fatalf("content length = %d, want <= 100", len(res.Content))
	}
	wantRel := ".agent/artifacts/call_artifact1"
	if res.Meta["artifact_path"] != wantRel {
		t.Fatalf("artifact_path = %q, want %q", res.Meta["artifact_path"], wantRel)
	}
	if !strings.Contains(res.Content, wantRel) {
		t.Fatalf("content lacks artifact path: %q", res.Content)
	}

	data, err := os.ReadFile(filepath.Join(ws, ".agent", "artifacts", "call_artifact1"))
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != full {
		t.Fatalf("artifact content mismatch: %d vs %d bytes", len(data), len(full))
	}
	sum := sha256.Sum256([]byte(full))
	if res.Meta["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 = %q", res.Meta["sha256"])
	}
	if res.Meta["size"] != "1003" {
		t.Fatalf("size = %q, want 1003", res.Meta["size"])
	}

	info, err := os.Stat(filepath.Join(ws, ".agent", "artifacts", "call_artifact1"))
	if err != nil {
		t.Fatalf("stat artifact: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("artifact perm = %o, want 600", perm)
		}
	}

	var structured map[string]any
	if err := json.Unmarshal(res.Structured, &structured); err != nil {
		t.Fatalf("structured: %v", err)
	}
	if structured["artifact_path"] != wantRel {
		t.Fatalf("structured = %+v", structured)
	}
}

func TestInvokeTruncationWithoutWorkspace(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("big", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: strings.Repeat("x", 500)}, nil
		},
	})

	res := r.Invoke(context.Background(), Call{ID: "call_none", Name: "big"}, InvokeOptions{MaxResultBytes: 64})
	if !res.Truncated {
		t.Fatalf("result not truncated: %+v", res)
	}
	if res.Meta["artifact_error"] == "" {
		t.Fatalf("expected artifact_error, got %+v", res.Meta)
	}
	if res.Meta["artifact_path"] != "" {
		t.Fatalf("unexpected artifact path: %q", res.Meta["artifact_path"])
	}
	if len(res.Content) > 64 {
		t.Fatalf("content length = %d, want <= 64", len(res.Content))
	}
}

func TestArtifactNameSanitizesCallID(t *testing.T) {
	ws := t.TempDir()
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("big", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: strings.Repeat("y", 400)}, nil
		},
	})

	res := r.Invoke(context.Background(), Call{
		ID:        "../../escape",
		Name:      "big",
		Workspace: ws,
	}, InvokeOptions{MaxResultBytes: 64})
	rel := res.Meta["artifact_path"]
	if rel == "" || strings.Contains(rel, "..") {
		t.Fatalf("unsafe artifact path = %q", rel)
	}
	if !strings.HasPrefix(rel, ".agent/artifacts/") {
		t.Fatalf("artifact path = %q", rel)
	}
	if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("artifact missing: %v", err)
	}
}
