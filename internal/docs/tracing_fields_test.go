package docs

// P34 observability audit: P33's TestTracingEventsDocumented keeps event names
// in sync with docs/tracing.md. This test closes the next gap: the fields an
// event emits are part of the operator-facing contract too, so every statically
// emitted tracing.Str/Int/Bool/Dur/Err key must appear in that event's catalog
// row. Dynamic `fields...` slices are resolved from the []tracing.Field literals
// and append calls in the same function.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	tracingEventNamePattern = regexp.MustCompile("`([a-z]+\\.[a-z_.]+)`")
	tracingFieldPattern     = regexp.MustCompile("`([a-z][a-z_]*)`")
)

func TestTracingFieldsDocumented(t *testing.T) {
	root := repoRoot(t)
	doc := readFile(t, filepath.Join(root, "docs", "tracing.md"))
	catalog := tracingFieldCatalog(t, doc)

	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				fn, ok := n.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					return true
				}
				dynamicKeys := tracingFieldLiteralKeys(fn.Body)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || len(call.Args) < 3 {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Event" {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "tracing" {
						return true
					}
					lit, ok := call.Args[2].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					name, err := strconv.Unquote(lit.Value)
					if err != nil {
						return true
					}
					keys, dynamic := tracingFieldKeys(call.Args[3:])
					if dynamic {
						for key := range dynamicKeys {
							keys[key] = true
						}
					}
					fields, ok := catalog[name]
					if !ok {
						t.Errorf("%s: trace event %q has no docs/tracing.md row", fset.Position(call.Pos()), name)
						return true
					}
					sorted := make([]string, 0, len(keys))
					for key := range keys {
						sorted = append(sorted, key)
					}
					sort.Strings(sorted)
					for _, key := range sorted {
						if !fields[key] {
							t.Errorf("%s: event %q emits field %q that is missing from docs/tracing.md",
								fset.Position(call.Pos()), name, key)
						}
					}
					return true
				})
				return false
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}

// tracingFieldCatalog parses the event tables in docs/tracing.md. A row may
// list several names (for example `session.create` / `session.create.failed`)
// and a row may say "same as `tool.result`", which is resolved in a second pass.
func tracingFieldCatalog(t *testing.T, doc string) map[string]map[string]bool {
	t.Helper()

	type row struct {
		names  []string
		fields map[string]bool
		ref    string
	}
	var rows []row
	for _, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := strings.Split(trimmed, "|")
		if len(cells) < 4 {
			continue
		}
		var names []string
		for _, m := range tracingEventNamePattern.FindAllStringSubmatch(cells[1], -1) {
			names = append(names, m[1])
		}
		if len(names) == 0 {
			continue
		}
		fields := make(map[string]bool)
		for _, m := range tracingFieldPattern.FindAllStringSubmatch(cells[2], -1) {
			fields[m[1]] = true
		}
		ref := ""
		if strings.Contains(cells[2], "same as") {
			if m := tracingEventNamePattern.FindStringSubmatch(cells[2]); m != nil {
				ref = m[1]
			} else {
				t.Fatalf("docs/tracing.md row %q uses same-as without a target event", trimmed)
			}
		}
		rows = append(rows, row{names: names, fields: fields, ref: ref})
	}

	direct := make(map[string]map[string]bool)
	for _, r := range rows {
		if r.ref != "" {
			continue
		}
		for _, name := range r.names {
			direct[name] = r.fields
		}
	}

	out := make(map[string]map[string]bool)
	for _, r := range rows {
		fields := r.fields
		if r.ref != "" {
			target, ok := direct[r.ref]
			if !ok {
				t.Fatalf("docs/tracing.md same-as target %q has no row", r.ref)
			}
			fields = target
		}
		for _, name := range r.names {
			out[name] = fields
		}
	}
	return out
}

// tracingFieldKeys extracts the field names from the variadic arguments of a
// tracing.Event call. The second result reports a `fields...` slice argument,
// whose keys are collected from the enclosing function.
func tracingFieldKeys(args []ast.Expr) (map[string]bool, bool) {
	keys := make(map[string]bool)
	dynamic := false
	for _, arg := range args {
		if _, ok := arg.(*ast.Ellipsis); ok {
			dynamic = true
			continue
		}
		if key, ok := tracingKeyFromExpr(arg); ok {
			keys[key] = true
		}
	}
	return keys, dynamic
}

// tracingFieldLiteralKeys collects the keys from []tracing.Field literals and
// append(fields, tracing.Str(...)) calls inside a function body.
func tracingFieldLiteralKeys(body *ast.BlockStmt) map[string]bool {
	keys := make(map[string]bool)
	add := func(expr ast.Expr) {
		if key, ok := tracingKeyFromExpr(expr); ok {
			keys[key] = true
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if tracingFieldSlice(node.Type) {
				for _, elt := range node.Elts {
					add(elt)
				}
			}
		case *ast.CallExpr:
			id, ok := node.Fun.(*ast.Ident)
			if !ok || id.Name != "append" || len(node.Args) < 2 {
				return true
			}
			for _, arg := range node.Args[1:] {
				add(arg)
			}
		}
		return true
	})
	return keys
}

func tracingFieldSlice(expr ast.Expr) bool {
	arr, ok := expr.(*ast.ArrayType)
	if !ok {
		return false
	}
	sel, ok := arr.Elt.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Field" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "tracing"
}

func tracingKeyFromExpr(expr ast.Expr) (string, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "tracing" {
		return "", false
	}
	if sel.Sel.Name == "Err" {
		return "error", true
	}
	switch sel.Sel.Name {
	case "Str", "Int", "Bool", "Dur":
	default:
		return "", false
	}
	if len(call.Args) == 0 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	key, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return key, true
}
