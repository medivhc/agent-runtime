package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/domain"
)

type fakeTool struct {
	spec domain.ToolSpec
	call func(context.Context, Call) (Result, error)
}

func (f fakeTool) Spec() domain.ToolSpec { return f.spec }

func (f fakeTool) Call(ctx context.Context, call Call) (Result, error) {
	if f.call != nil {
		return f.call(ctx, call)
	}
	return Result{Content: "ok"}, nil
}

func objectTool(name, schema string) fakeTool {
	return fakeTool{
		spec: domainSpec(name, schema),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: "ok"}, nil
		},
	}
}

func domainSpec(name, schema string) domain.ToolSpec {
	return domain.ToolSpec{
		Name:        name,
		Description: "test tool",
		Parameters:  json.RawMessage(schema),
	}
}

func newTestRegistry(t *testing.T) *Registry {
	t.Helper()
	return NewRegistry(NewJSONSchemaValidator())
}

func TestRegisterValidatesToolName(t *testing.T) {
	bad := []string{"", "has space", "bad/name", "a.b", "日本", strings.Repeat("a", 65)}
	for _, name := range bad {
		r := newTestRegistry(t)
		err := r.Register(objectTool(name, `{"type":"object"}`))
		if !errors.Is(err, ErrInvalidToolName) {
			t.Fatalf("Register(%q) error = %v, want ErrInvalidToolName", name, err)
		}
	}

	good := []string{"a", "A1_-", "read_file", strings.Repeat("a", 64)}
	for _, name := range good {
		r := newTestRegistry(t)
		if err := r.Register(objectTool(name, `{"type":"object"}`)); err != nil {
			t.Fatalf("Register(%q): %v", name, err)
		}
		if _, ok := r.Lookup(name); !ok {
			t.Fatalf("Lookup(%q) missing", name)
		}
	}
}

func TestRegisterRejectsDuplicatesAndNil(t *testing.T) {
	r := newTestRegistry(t)
	tool := objectTool("read_file", `{"type":"object"}`)
	if err := r.Register(tool); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := r.Register(tool); !errors.Is(err, ErrDuplicateTool) {
		t.Fatalf("duplicate error = %v, want ErrDuplicateTool", err)
	}
	if err := r.Register(nil); !errors.Is(err, ErrInvalidToolName) {
		t.Fatalf("nil tool error = %v, want ErrInvalidToolName", err)
	}
}

func TestRegisterRequiresValidator(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Register(objectTool("x", `{"type":"object"}`)); !errors.Is(err, ErrNilSchema) {
		t.Fatalf("error = %v, want ErrNilSchema", err)
	}
}

func TestRegisterRejectsInvalidSchema(t *testing.T) {
	r := newTestRegistry(t)
	err := r.Register(objectTool("x", `{"type": 123}`))
	if err == nil {
		t.Fatal("expected schema compile error")
	}
	if _, ok := r.Lookup("x"); ok {
		t.Fatal("tool must not be registered when schema compile fails")
	}
}

func TestSpecsOrderingAndFiltering(t *testing.T) {
	r := newTestRegistry(t)
	for _, name := range []string{"b", "a", "c"} {
		if err := r.Register(objectTool(name, `{"type":"object"}`)); err != nil {
			t.Fatalf("Register(%s): %v", name, err)
		}
	}

	all := r.Specs(nil)
	if len(all) != 3 || all[0].Name != "a" || all[1].Name != "b" || all[2].Name != "c" {
		t.Fatalf("Specs(nil) = %+v", all)
	}

	allowed := r.Specs([]string{"c", "missing", "a", "c"})
	if len(allowed) != 2 || allowed[0].Name != "c" || allowed[1].Name != "a" {
		t.Fatalf("Specs(allowed) = %+v", allowed)
	}
}

func TestSpecsReturnsClonedParameters(t *testing.T) {
	r := newTestRegistry(t)
	if err := r.Register(objectTool("a", `{"type":"object"}`)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	got := r.Specs(nil)
	got[0].Parameters[0] = 'X'
	again := r.Specs(nil)
	if string(again[0].Parameters) == string(got[0].Parameters) {
		t.Fatal("Specs leaked internal schema bytes")
	}
}

func TestReplaceAtomicallySwapsTools(t *testing.T) {
	r := newTestRegistry(t)
	for _, name := range []string{"a", "b"} {
		if err := r.Register(objectTool(name, `{"type":"object"}`)); err != nil {
			t.Fatalf("Register(%s): %v", name, err)
		}
	}
	replacement := fakeTool{
		spec: domain.ToolSpec{Name: "a", Description: "replacement", Parameters: json.RawMessage(`{"type":"object"}`)},
	}
	if err := r.Replace([]string{"a", "missing"}, []Tool{replacement, objectTool("c", `{"type":"object"}`)}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if _, ok := r.Lookup("a"); !ok {
		t.Fatal("a missing after replacement")
	}
	if _, ok := r.Lookup("c"); !ok {
		t.Fatal("c missing after replacement")
	}
	if _, ok := r.Lookup("b"); !ok {
		t.Fatal("unmanaged b was removed")
	}
	specs := r.Specs([]string{"a"})
	if len(specs) != 1 || specs[0].Description != "replacement" {
		t.Fatalf("replaced spec = %+v", specs)
	}
	if err := r.Replace([]string{"b"}, nil); err != nil {
		t.Fatalf("Remove b: %v", err)
	}
	if _, ok := r.Lookup("b"); ok {
		t.Fatal("b still registered after remove")
	}
}

func TestReplaceFailureLeavesRegistryUnchanged(t *testing.T) {
	cases := []struct {
		name    string
		remove  []string
		add     []Tool
		wantErr error
	}{
		{
			name:    "collision with unremoved tool",
			remove:  []string{"b"},
			add:     []Tool{objectTool("b", `{"type":"object"}`), objectTool("c", `{"type":"object"}`), objectTool("a", `{"type":"object"}`)},
			wantErr: ErrDuplicateTool,
		},
		{
			name:    "duplicate additions",
			remove:  []string{"a"},
			add:     []Tool{objectTool("x", `{"type":"object"}`), objectTool("x", `{"type":"object"}`)},
			wantErr: ErrDuplicateTool,
		},
		{
			name:   "invalid schema after valid addition",
			remove: []string{"a"},
			add:    []Tool{objectTool("y", `{"type":"object"}`), objectTool("z", `{"type": 123}`)},
		},
		{
			name:    "invalid name",
			remove:  []string{"a"},
			add:     []Tool{objectTool("bad name", `{"type":"object"}`)},
			wantErr: ErrInvalidToolName,
		},
		{
			name:    "nil tool",
			remove:  []string{"a"},
			add:     []Tool{nil},
			wantErr: ErrInvalidToolName,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRegistry(t)
			for _, name := range []string{"a", "b"} {
				if err := r.Register(objectTool(name, `{"type":"object"}`)); err != nil {
					t.Fatalf("Register(%s): %v", name, err)
				}
			}
			err := r.Replace(tc.remove, tc.add)
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Replace error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && err == nil {
				t.Fatal("Replace succeeded, want schema compile error")
			}
			for _, name := range []string{"a", "b"} {
				if _, ok := r.Lookup(name); !ok {
					t.Fatalf("existing tool %s changed after failed Replace", name)
				}
			}
			for _, name := range []string{"c", "x", "y", "z"} {
				if _, ok := r.Lookup(name); ok {
					t.Fatalf("new tool %s leaked after failed Replace", name)
				}
			}
		})
	}
}

func TestReplaceRequiresValidatorOnlyWhenAdding(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Replace(nil, []Tool{objectTool("x", `{"type":"object"}`)}); !errors.Is(err, ErrNilSchema) {
		t.Fatalf("Replace with nil validator error = %v, want ErrNilSchema", err)
	}
	if err := r.Replace([]string{"missing"}, nil); err != nil {
		t.Fatalf("Replace remove-only with nil validator: %v", err)
	}
}
