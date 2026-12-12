package docs

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/config"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// markdownFiles returns README.md plus every Markdown file under docs/ and
// examples/. Code under .git and generated output are deliberately excluded.
func markdownFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	appendRoot := func(dir string) {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if strings.HasSuffix(strings.ToLower(path), ".md") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	files = append(files, filepath.Join(root, "README.md"))
	appendRoot(filepath.Join(root, "docs"))
	appendRoot(filepath.Join(root, "examples"))
	sort.Strings(files)
	return files
}

var codeFenceRE = regexp.MustCompile("(?ms)^```[^\\n]*\\n.*?^```[ \\t]*$")

func TestMarkdownLinksResolve(t *testing.T) {
	root := repoRoot(t)
	linkRE := regexp.MustCompile(`\]\(([^)\s]+)`)
	for _, file := range markdownFiles(t, root) {
		body := codeFenceRE.ReplaceAllString(readFile(t, file), "")
		for _, match := range linkRE.FindAllStringSubmatch(body, -1) {
			target := strings.Trim(match[1], "<>")
			if target == "" || strings.HasPrefix(target, "#") ||
				strings.HasPrefix(target, "//") ||
				strings.HasPrefix(target, "http://") ||
				strings.HasPrefix(target, "https://") ||
				strings.HasPrefix(target, "mailto:") ||
				strings.HasPrefix(target, "tel:") {
				continue
			}
			if i := strings.IndexAny(target, "#?"); i >= 0 {
				target = target[:i]
			}
			if target == "" {
				continue
			}
			if decoded, err := url.PathUnescape(target); err == nil {
				target = decoded
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(file), target))
			if _, err := os.Stat(resolved); err != nil {
				t.Errorf("%s: broken link %q -> %s: %v",
					filepath.ToSlash(strings.TrimPrefix(file, root+string(filepath.Separator))),
					match[1], filepath.ToSlash(resolved), err)
			}
		}
	}
}

// apiRoutes parses internal/api/api.go and returns the registered
// "METHOD /path" pairs. The parser intentionally reads source (not a duplicated
// list) so adding or removing a route without updating docs fails this test.
func apiRoutes(t *testing.T, root string) map[string]bool {
	t.Helper()
	path := filepath.Join(root, "internal", "api", "api.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	routes := make(map[string]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "routeMethods" || len(call.Args) != 2 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			t.Fatalf("routeMethods path is not a string literal at %s", fset.Position(call.Pos()))
		}
		routePath, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("unquote route path: %v", err)
		}
		comp, ok := call.Args[1].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("routeMethods handlers are not a composite literal at %s", fset.Position(call.Pos()))
		}
		for _, elt := range comp.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.SelectorExpr)
			if !ok {
				t.Fatalf("route method key is not http.Method* at %s", fset.Position(kv.Pos()))
			}
			method := strings.ToUpper(strings.TrimPrefix(key.Sel.Name, "Method"))
			routes[method+" "+routePath] = true
		}
		return true
	})
	if len(routes) == 0 {
		t.Fatal("parsed zero routes from internal/api/api.go")
	}
	if len(routes) != 13 {
		t.Fatalf("registered routes = %d, want 13; update docs/API.md and this check together", len(routes))
	}
	return routes
}

func TestAPIDocCoversRoutes(t *testing.T) {
	root := repoRoot(t)
	routes := apiRoutes(t, root)
	body := readFile(t, filepath.Join(root, "docs", "API.md"))
	normalized := strings.Join(strings.Fields(body), " ")

	for route := range routes {
		if !strings.Contains(normalized, route) {
			t.Errorf("docs/API.md does not document route %q", route)
		}
	}

	// The reverse direction: every route-looking mention in the contract docs
	// must exist in the router. Placeholder paths such as /v1/sessions/<id> are
	// skipped by requiring the captured path to end with a concrete segment.
	mentionRE := regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE)\s+(/v1/[A-Za-z0-9_./{}%-]+)`)
	idRE := regexp.MustCompile(`\b(?:ses|turn|msg|call)_[A-Za-z0-9.]+`)
	for _, rel := range []string{"docs/API.md", "docs/quickstart.md", "README.md"} {
		text := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, match := range mentionRE.FindAllStringSubmatch(text, -1) {
			path := idRE.ReplaceAllString(match[2], "{id}")
			route := match[1] + " " + strings.TrimRight(path, ".,;:)")
			if strings.HasSuffix(route, "/") || strings.Contains(route, "<") {
				continue
			}
			if !routes[route] {
				t.Errorf("%s mentions non-existent route %q", rel, route)
			}
		}
	}
}

func TestConfigDocCoversKeysAndEnv(t *testing.T) {
	root := repoRoot(t)
	src := readFile(t, filepath.Join(root, "internal", "config", "config.go"))
	doc := readFile(t, filepath.Join(root, "docs", "config.md"))

	keyRE := regexp.MustCompile(`json:"([a-z0-9_]+)"`)
	keys := make(map[string]bool)
	for _, match := range keyRE.FindAllStringSubmatch(src, -1) {
		keys[match[1]] = true
	}
	if len(keys) == 0 {
		t.Fatal("parsed zero JSON config keys")
	}
	for key := range keys {
		if !strings.Contains(doc, "`"+key+"`") && !strings.Contains(doc, key) {
			t.Errorf("docs/config.md does not document JSON key %q", key)
		}
	}

	envRE := regexp.MustCompile(`"(AGENT_RUNTIME_[A-Z0-9_]+)"`)
	envs := make(map[string]bool)
	for _, match := range envRE.FindAllStringSubmatch(src, -1) {
		envs[match[1]] = true
	}
	if len(envs) == 0 {
		t.Fatal("parsed zero AGENT_RUNTIME_* environment variables")
	}
	for env := range envs {
		if !strings.Contains(doc, env) {
			t.Errorf("docs/config.md does not document environment variable %s", env)
		}
	}
}

func TestDocumentedErrorCodesMatchCode(t *testing.T) {
	root := repoRoot(t)
	// Every place that emits an error envelope lives in one of these files. The
	// documented table must cover all of them, otherwise clients will see codes
	// the reference never explains.
	sources := []string{"api.go", "handlers.go", "idempotency.go", "sse.go"}
	codes := make(map[string]bool)
	for _, name := range sources {
		path := filepath.Join(root, "internal", "api", name)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "writeError" || len(call.Args) != 5 {
				return true
			}
			lit, ok := call.Args[2].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Fatalf("writeError code is not a string literal at %s", fset.Position(call.Pos()))
			}
			code, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquote error code: %v", err)
			}
			codes[code] = true
			return true
		})
	}
	if len(codes) == 0 {
		t.Fatal("parsed zero writeError codes")
	}
	doc := readFile(t, filepath.Join(root, "docs", "API.md"))
	for code := range codes {
		if !strings.Contains(doc, "`"+code+"`") {
			t.Errorf("docs/API.md does not document error code %q", code)
		}
	}
}

func TestFencedJSONExamplesAreValid(t *testing.T) {
	root := repoRoot(t)
	files := []string{
		"README.md",
		"docs/API.md",
		"docs/quickstart.md",
		"docs/config.md",
		"docs/e2e.md",
		"docs/recovery.md",
		"docs/sandbox.md",
		"examples/demo/README.md",
	}
	blockRE := regexp.MustCompile("(?ms)^```json[^\\n]*\\n(.*?)^```[ \\t]*$")
	checked := 0
	for _, rel := range files {
		text := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for i, match := range blockRE.FindAllStringSubmatch(text, -1) {
			block := strings.TrimSpace(match[1])
			if block == "" {
				continue
			}
			if !json.Valid([]byte(block)) {
				t.Errorf("%s: JSON block %d is not valid JSON:\n%s", rel, i+1, block)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("found no fenced JSON examples to validate")
	}
}

// TestShippedConfigExampleLoads ensures the copy-paste example at the repo root
// stays loadable by the real strict config loader, so it cannot drift from the
// struct tags or validation rules.
func TestShippedConfigExampleLoads(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, "config.example.json")
	if _, err := config.Load(path); err != nil {
		t.Fatalf("config.example.json does not load: %v", err)
	}
}

func TestNoTOMLConfigReferences(t *testing.T) {
	root := repoRoot(t)
	for _, file := range markdownFiles(t, root) {
		body := readFile(t, file)
		if strings.Contains(body, "```toml") || strings.Contains(body, "config.toml") {
			t.Errorf("%s references TOML configuration; the runtime only reads JSON",
				filepath.ToSlash(strings.TrimPrefix(file, root+string(filepath.Separator))))
		}
	}
}
