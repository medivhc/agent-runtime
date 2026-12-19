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

// markdownFiles returns the root release docs (README.md, RELEASE.md,
// RELEASE_NOTES.md) plus every Markdown file under docs/ and examples/. Code
// under .git and generated output are deliberately excluded.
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
	files = append(files,
		filepath.Join(root, "README.md"),
		filepath.Join(root, "RELEASE.md"),
		filepath.Join(root, "RELEASE_NOTES.md"),
	)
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

// TestSoakDocsMatchEntrypoints keeps the two black-box soak entry points
// documented in bench/soak/README.md, scripts/README.md and the GA/acceptance
// docs in lock-step with the Go flags and shell environment variables they
// expose. The two P48 soak branches merged with overlapping tooling, so a
// renamed flag or wrapper variable must not silently drift out of the runbook.
func TestSoakDocsMatchEntrypoints(t *testing.T) {
	root := repoRoot(t)
	flagRE := regexp.MustCompile(`flag\.[A-Za-z0-9]+Var\([^,]+,\s*"([^"]+)"`)
	parseFlags := func(rel string) map[string]bool {
		src := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		flags := make(map[string]bool)
		for _, m := range flagRE.FindAllStringSubmatch(src, -1) {
			flags[m[1]] = true
		}
		if len(flags) == 0 {
			t.Fatalf("parsed zero flags from %s", rel)
		}
		return flags
	}

	soakReadme := readFile(t, filepath.Join(root, "bench", "soak", "README.md"))
	standalone := parseFlags("bench/soak/main.go")
	for name := range standalone {
		if !strings.Contains(soakReadme, "`-"+name+"`") {
			t.Errorf("bench/soak/README.md does not document standalone flag -%s", name)
		}
	}
	docFlagRE := regexp.MustCompile("`-([a-z][a-z0-9-]*)`")
	for _, m := range docFlagRE.FindAllStringSubmatch(soakReadme, -1) {
		if !standalone[m[1]] {
			t.Errorf("bench/soak/README.md documents unknown standalone flag -%s", m[1])
		}
	}

	regression := parseFlags("bench/regression/main.go")
	wrapper := readFile(t, filepath.Join(root, "bench", "soak", "run.sh"))
	shellFlagRE := regexp.MustCompile(`(?m)^\s+-([a-z][a-z0-9-]*)(?:=|\s)`)
	for _, m := range shellFlagRE.FindAllStringSubmatch(wrapper, -1) {
		if !regression[m[1]] {
			t.Errorf("bench/soak/run.sh passes unknown bench/regression flag -%s", m[1])
		}
	}
	wrapperEnvRE := regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*):-`)
	wrapperEnvCount := 0
	for _, m := range wrapperEnvRE.FindAllStringSubmatch(wrapper, -1) {
		wrapperEnvCount++
		if !strings.Contains(soakReadme, "`"+m[1]+"`") {
			t.Errorf("bench/soak/README.md does not document run.sh variable %s", m[1])
		}
	}
	if wrapperEnvCount == 0 {
		t.Fatal("parsed zero environment variables from bench/soak/run.sh")
	}

	script := readFile(t, filepath.Join(root, "scripts", "soak-smoke.sh"))
	envRE := regexp.MustCompile(`SOAK_[A-Z0-9_]+`)
	scriptEnv := make(map[string]bool)
	for _, name := range envRE.FindAllString(script, -1) {
		scriptEnv[name] = true
	}
	if len(scriptEnv) == 0 {
		t.Fatal("parsed zero SOAK_* variables from scripts/soak-smoke.sh")
	}
	scriptsReadme := readFile(t, filepath.Join(root, "scripts", "README.md"))
	for name := range scriptEnv {
		if !strings.Contains(scriptsReadme, "`"+name+"`") {
			t.Errorf("scripts/README.md does not document soak-smoke.sh variable %s", name)
		}
	}

	// The GA checklist and evidence docs must name both supported entry points
	// and point the default path at the wrapper script.
	for _, rel := range []string{
		"bench/soak/README.md",
		"scripts/README.md",
		"docs/ga-checklist.md",
		"docs/product-acceptance.md",
		"docs/benchmarks.md",
	} {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range []string{"scripts/soak-smoke.sh", "bench/soak/run.sh"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not mention soak entry point %s", rel, want)
			}
		}
	}
}

// TestBenchmarkDocsMatchFlagsAndEnv keeps the benchmark runbooks in lock-step
// with the flags and wrapper environment variables they document. The
// regression and idempotency harnesses accumulated several P8-P49 options, and
// a renamed flag or environment variable must not silently invalidate a
// copy-paste command in bench/regression/README.md, bench/idempotency/README.md
// or scripts/README.md.
func TestBenchmarkDocsMatchFlagsAndEnv(t *testing.T) {
	root := repoRoot(t)
	flagRE := regexp.MustCompile(`flag\.[A-Za-z0-9]+Var\([^,]+,\s*"([^"]+)"`)
	parseFlags := func(rel string) map[string]bool {
		src := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		flags := make(map[string]bool)
		for _, m := range flagRE.FindAllStringSubmatch(src, -1) {
			flags[m[1]] = true
		}
		if len(flags) == 0 {
			t.Fatalf("parsed zero flags from %s", rel)
		}
		return flags
	}

	regressionFlags := parseFlags("bench/regression/main.go")
	regressionReadme := readFile(t, filepath.Join(root, "bench", "regression", "README.md"))
	for name := range regressionFlags {
		if !strings.Contains(regressionReadme, "`-"+name+"`") {
			t.Errorf("bench/regression/README.md does not document flag -%s", name)
		}
	}
	docFlagRE := regexp.MustCompile("`-([a-z][a-z0-9-]*)`")
	for _, m := range docFlagRE.FindAllStringSubmatch(regressionReadme, -1) {
		if !regressionFlags[m[1]] {
			t.Errorf("bench/regression/README.md documents unknown flag -%s", m[1])
		}
	}

	envRE := regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*):-`)
	for _, tc := range []struct{ script, doc string }{
		{"bench/regression/run.sh", "bench/regression/README.md"},
		{"bench/regression/refresh.sh", "bench/regression/README.md"},
		{"bench/idempotency/run.sh", "bench/idempotency/README.md"},
		{"scripts/quickstart.sh", "scripts/README.md"},
		{"scripts/release-gate.sh", "scripts/README.md"},
		{"scripts/release.sh", "scripts/README.md"},
		{"scripts/soak-smoke.sh", "scripts/README.md"},
		{"scripts/process-stop-smoke.sh", "scripts/README.md"},
	} {
		script := readFile(t, filepath.Join(root, filepath.FromSlash(tc.script)))
		doc := readFile(t, filepath.Join(root, filepath.FromSlash(tc.doc)))
		seen := make(map[string]bool)
		for _, m := range envRE.FindAllStringSubmatch(script, -1) {
			name := m[1]
			if name == "TMPDIR" || seen[name] {
				continue
			}
			seen[name] = true
			if !strings.Contains(doc, name) {
				t.Errorf("%s does not document %s env variable %s", tc.doc, tc.script, name)
			}
		}
		if len(seen) == 0 {
			t.Errorf("parsed zero environment variables from %s", tc.script)
		}
	}

	// Every standalone script under scripts/ must have a README section.
	entries, err := os.ReadDir(filepath.Join(root, "scripts"))
	if err != nil {
		t.Fatalf("read scripts dir: %v", err)
	}
	scriptsDoc := readFile(t, filepath.Join(root, "scripts", "README.md"))
	scriptCount := 0
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "README.md" {
			continue
		}
		scriptCount++
		if !strings.Contains(scriptsDoc, "## "+entry.Name()) {
			t.Errorf("scripts/README.md has no section for scripts/%s", entry.Name())
		}
	}
	if scriptCount == 0 {
		t.Fatal("found zero scripts to cross-check")
	}

	for _, rel := range []string{"bench/regression/README.md", "bench/soak/README.md", "docs/benchmarks.md"} {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, field := range []string{"load_avg_start", "load_avg_end"} {
			if !strings.Contains(body, field) {
				t.Errorf("%s does not document benchmark metadata field %s", rel, field)
			}
		}
	}
}

// TestStandardInterfacesDocsAndAcceptance keeps the I2 public endpoints
// (/healthz, /version, /api/trace/tail, /metrics) wired into the acceptance
// client, soak harness and runbook docs. P50 added the endpoints at runtime;
// P51 makes the black-box acceptance/soak/reporting surfaces exercise them.
func TestStandardInterfacesDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	apiSrc := readFile(t, filepath.Join(root, "internal", "api", "api.go"))
	for _, route := range []string{"GET /healthz", "GET /version", "GET /api/trace/tail", "GET /metrics"} {
		if !strings.Contains(apiSrc, `"`+route+`"`) {
			t.Errorf("internal/api/api.go does not register %q", route)
		}
	}
	for _, rel := range []string{"docs/API.md", "docs/observability.md"} {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, route := range []string{"/healthz", "/version", "/api/trace/tail", "/metrics"} {
			if !strings.Contains(body, route) {
				t.Errorf("%s does not document public standard endpoint %s", rel, route)
			}
		}
	}

	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"standard.healthz", "standard.version", "standard.metrics", "standard.trace_tail",
		"standard.methods", "standard.metrics_aliases", "standard.trace_validation",
		"checkStandardHeaders", "checkNDJSONTail",
		`"/healthz"`, `"/version"`, `"/metrics?format=json"`, `"/api/trace/tail?lines=5"`,
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go does not exercise standard interface marker %s", want)
		}
	}
	for _, rel := range []string{"examples/acceptance/README.md", "docs/product-acceptance.md", "docs/ga-checklist.md"} {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range []string{
			"I2", "standard.healthz", "standard.methods",
			"standard.metrics_aliases", "standard.trace_validation", "/healthz",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not mention standard interface evidence %q", rel, want)
			}
		}
	}

	soak := readFile(t, filepath.Join(root, "bench", "soak", "main.go"))
	for _, want := range []string{"verifyStandardEndpoints", "standard_endpoints", "LoadAvgStart", "LoadAvgEnd"} {
		if !strings.Contains(soak, want) {
			t.Errorf("bench/soak/main.go does not contain %s", want)
		}
	}
	for _, rel := range []string{"bench/soak/README.md", "scripts/README.md"} {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range []string{"standard_endpoints", "/healthz", "/version", "/metrics?format=json", "/api/trace/tail"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document soak standard endpoint marker %s", rel, want)
			}
		}
	}
}

// TestStandardInterfacesHardeningDocs keeps the P51 hardening contracts
// (uncached/nosniff public responses, unified 405, bounded/valid trace tail
// and consistent summary latency) documented alongside the endpoints.
func TestStandardInterfacesHardeningDocs(t *testing.T) {
	root := repoRoot(t)
	checks := map[string][]string{
		"docs/API.md": {
			"Cache-Control: no-store", "X-Content-Type-Options: nosniff",
			"405 method_not_allowed", "Allow: GET", "1 MiB",
		},
		"docs/observability.md": {
			"Cache-Control: no-store", "X-Content-Type-Options: nosniff",
			"四舍五入到 3 位小数", "1 MiB",
		},
		"docs/tracing.md": {
			"Cache-Control: no-store", "X-Content-Type-Options: nosniff",
			"1 MiB", "400 invalid_request",
		},
		"README.md": {
			"1 MiB", "X-Content-Type-Options: nosniff",
		},
		"examples/acceptance/README.md": {
			"Cache-Control: no-store", "X-Content-Type-Options: nosniff",
			"405 method_not_allowed", "Allow: GET", "NDJSON",
		},
		"bench/soak/README.md": {
			"Cache-Control: no-store", "X-Content-Type-Options: nosniff",
			"405 method_not_allowed", "Allow: GET", "valid NDJSON",
		},
		"docs/product-acceptance.md": {
			"standard.methods", "standard.metrics_aliases",
			"standard.trace_validation", "Cache-Control: no-store",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document hardening contract %q", rel, want)
			}
		}
	}
}

// TestCredentialProxyDocsAndAcceptance keeps the P53 credential-proxy black-box
// acceptance mode (fake nexus vault + protected HTTP target + mock scenario)
// wired into the acceptance client, run script and runbook docs.
func TestCredentialProxyDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"credential.inject", "credential.scope_denied", "credential.lease_denied",
		"credential.private_target_denied", "credential.audit", "credential.secret_safe",
		"cred.lease.issued", "cred.lease.revoked", "cred.lease.denied", "cred.use",
		"credentialSecret", "targetStats",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go does not exercise credential marker %s", want)
		}
	}
	run := readFile(t, filepath.Join(root, "examples", "acceptance", "run.sh"))
	for _, want := range []string{
		"ACCEPTANCE_CREDENTIALS", "mock-cred", "credential",
		"/v1/allowed", "credential secret leaked",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("examples/acceptance/run.sh does not wire credential marker %s", want)
		}
	}
	mockCred := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-cred", "main.go"))
	for _, want := range []string{
		"/nexus.v1.VaultService/GetSecret", "Connect-Protocol-Version",
		"X-Nexus-Loopback-Token", "control-token", "daemon.json", "/v1/allowed",
		"/v1/forbidden", "/__stats",
	} {
		if !strings.Contains(mockCred, want) {
			t.Errorf("examples/acceptance/mock-cred/main.go does not implement marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{"credential", "http_request", "call_cred_allowed", "call_cred_forbidden"} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go does not provide credential scenario marker %s", want)
		}
	}
	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"ACCEPTANCE_CREDENTIALS", "credential.inject", "credential.scope_denied",
			"credential.lease_denied", "credential.private_target_denied",
			"credential.audit", "credential.secret_safe", "30 项",
		},
		"docs/product-acceptance.md": {
			"ACCEPTANCE_CREDENTIALS", "credential.inject", "credential.scope_denied",
			"credential.lease_denied", "credential.private_target_denied",
			"credential.audit", "credential.secret_safe", "25/25",
		},
		"docs/ga-checklist.md": {
			"ACCEPTANCE_CREDENTIALS", "30 项",
		},
		"docs/benchmarks.md": {
			"ACCEPTANCE_CREDENTIALS", "credential.inject", "25/25",
		},
		"CHANGELOG.md": {
			"P53", "ACCEPTANCE_CREDENTIALS", "25/25",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document credential acceptance marker %q", rel, want)
			}
		}
	}
}

// TestDataRetentionGCDocsAndAcceptance keeps the P53 offline data-retention/gc
// command wired into the black-box acceptance matrix (gc-check helper + run.sh)
// and the runbook/acceptance/benchmark docs in lock-step with the CLI flags.
func TestDataRetentionGCDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	gcSrc := readFile(t, filepath.Join(root, "cmd", "agent-runtime", "gc.go"))
	flagRE := regexp.MustCompile(`fs\.(?:String|Duration|Bool)\("([^"]+)"`)
	flags := flagRE.FindAllStringSubmatch(gcSrc, -1)
	if len(flags) == 0 {
		t.Fatal("parsed zero flags from cmd/agent-runtime/gc.go")
	}
	configDoc := readFile(t, filepath.Join(root, "docs", "config.md"))
	for _, m := range flags {
		if !strings.Contains(configDoc, "--"+m[1]) {
			t.Errorf("docs/config.md does not document gc flag --%s", m[1])
		}
	}
	for _, want := range []string{"session.delete", "gc.run", "audit_events_retained", "credential_leases_retained"} {
		if !strings.Contains(gcSrc, want) {
			t.Errorf("cmd/agent-runtime/gc.go missing retention marker %s", want)
		}
	}

	gcCheck := readFile(t, filepath.Join(root, "examples", "acceptance", "gc-check", "main.go"))
	for _, want := range []string{
		"gc.dry_run", "gc.session_purge", "gc.idempotency",
		"gc.compliance_retention", "gc.audit_chain",
		"session.delete", "gc.run", "audit_events", "credential_leases",
		"p54-gc-expired-complete", "p54-gc-expired-pending", "ses_gc_protected",
		"--session-retention", "--dry-run", "--json", "logger.Verify",
	} {
		if !strings.Contains(gcCheck, want) {
			t.Errorf("examples/acceptance/gc-check/main.go missing marker %s", want)
		}
	}
	run := readFile(t, filepath.Join(root, "examples", "acceptance", "run.sh"))
	for _, want := range []string{
		"gc-check", "stop serve before offline gc", "kill -TERM", "-defer-summary",
		"offline data retention + gc acceptance",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("examples/acceptance/run.sh missing gc-phase marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{"defer-summary", "Data retention / gc", `json:"gc"`} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing gc report marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain",
			"24 项", "27 项", "30 项", "session.delete", "gc.run",
		},
		"docs/product-acceptance.md": {
			"P54", "gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain",
			"24/24", "27/27", "30/30", "credential_leases",
		},
		"docs/ga-checklist.md": {
			"数据保留", "gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain", "24 项", "27 项", "30 项",
		},
		"docs/recovery.md": {
			"gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain", "3.3",
		},
		"docs/benchmarks.md": {
			"P54", "gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain",
			"24/24", "27/27", "30/30", "§25",
		},
		"CHANGELOG.md": {
			"P54", "gc.dry_run", "gc.session_purge", "gc.idempotency",
			"gc.compliance_retention", "gc.audit_chain", "24/24", "30/30",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document data-retention/gc marker %q", rel, want)
			}
		}
	}
}

// TestMCPDocsAndAcceptance keeps the P54 stdio MCP adapter wired into the
// black-box acceptance matrix (mock-mcp fixture + ACCEPTANCE_MCP mode + mock
// provider scenario) and the runbook/acceptance/benchmark docs in lock-step.
func TestMCPDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	mockMCP := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-mcp", "main.go"))
	for _, want := range []string{
		"initialize", "tools/list", "tools/call", "notifications/initialized",
		`"ping"`, `"fail"`, "isError", "pong:", "remote boom", "2024-11-05",
	} {
		if !strings.Contains(mockMCP, want) {
			t.Errorf("examples/acceptance/mock-mcp/main.go missing marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{
		"mcp_acceptance_ping", "mcp_acceptance_fail", "call_mcp_ping",
		"call_mcp_fail", "mcpToolCall", "MCP 工具",
	} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go missing MCP scenario marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"mcp.tool_call", "mcp.error", "mcp.audit",
		"mcp_acceptance_ping", "mcp_acceptance_fail", "pong:hello-mcp", "remote boom",
		"MCP adapter", `json:"mcp"`, `"mcp"`,
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing MCP marker %s", want)
		}
	}
	gcCheck := readFile(t, filepath.Join(root, "examples", "acceptance", "gc-check", "main.go"))
	for _, want := range []string{`json:"mcp"`, "MCP adapter"} {
		if !strings.Contains(gcCheck, want) {
			t.Errorf("examples/acceptance/gc-check/main.go does not preserve MCP report marker %s", want)
		}
	}
	run := readFile(t, filepath.Join(root, "examples", "acceptance", "run.sh"))
	for _, want := range []string{
		"ACCEPTANCE_MCP", "mock-mcp", "mcp_servers",
		`\"acceptance\"`, "-mcp",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("examples/acceptance/run.sh missing MCP marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"ACCEPTANCE_MCP", "mcp.tool_call", "mcp.error", "mcp.audit",
			"mock-mcp", "mcp_servers", "27 项", "pong:hello-mcp", "remote boom",
		},
		"docs/product-acceptance.md": {
			"P55", "ACCEPTANCE_MCP", "mcp.tool_call", "mcp.error", "mcp.audit",
			"27/27", "mock-mcp", "MCP adapter",
		},
		"docs/ga-checklist.md": {
			"ACCEPTANCE_MCP", "mcp.tool_call", "mcp.error", "mcp.audit", "27 项",
		},
		"docs/benchmarks.md": {
			"P55", "ACCEPTANCE_MCP", "mcp.tool_call", "mcp.error", "mcp.audit",
			"27/27", "§26", "mock-mcp",
		},
		"CHANGELOG.md": {
			"P55", "ACCEPTANCE_MCP", "mcp.tool_call", "mcp.error", "mcp.audit",
			"27/27", "mock-mcp",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document MCP acceptance marker %q", rel, want)
			}
		}
	}
}

// TestMCPResourcesDocsAndAcceptance keeps the P55 stdio MCP resources capability
// wired into the black-box acceptance matrix (fixture resources methods +
// helper tools + client checks) and the acceptance/benchmark docs in lock-step.
func TestMCPResourcesDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	mockMCP := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-mcp", "main.go"))
	for _, want := range []string{
		`"resources"`, "resources/list", "resources/templates/list", "resources/read",
		"acceptance://greeting", "acceptance://{name}", "acceptance://greeting/blob",
		"hello resource", "AAECAw==", "unknown resource",
	} {
		if !strings.Contains(mockMCP, want) {
			t.Errorf("examples/acceptance/mock-mcp/main.go missing resources marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{
		"mcp_acceptance_list_resources", "mcp_acceptance_read_resource",
		"call_mcp_list_resources", "call_mcp_read_resource", "acceptance://greeting",
		"resources/list 与 read_resource",
	} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go missing MCP resources scenario marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"mcp.resources_list", "mcp.resource_read",
		"mcp_acceptance_list_resources", "mcp_acceptance_read_resource",
		"acceptance://greeting", "acceptance://{name}", "hello resource",
		"[binary resource", "AAECAw==", "4 MCP tools",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing MCP resources marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"P56", "29 项", "mcp.resources_list", "mcp.resource_read",
			"acceptance://greeting", "acceptance://{name}", "hello resource",
			"AAECAw==", "resources/list",
		},
		"docs/product-acceptance.md": {
			"P56", "mcp.resources_list", "mcp.resource_read", "29/29",
			"acceptance://greeting", "AAECAw==", "binary resource",
		},
		"docs/ga-checklist.md": {
			"mcp.resources_list", "mcp.resource_read", "29 项",
			"mcp_<server>_list_resources", "mcp_<server>_read_resource",
		},
		"docs/benchmarks.md": {
			"P56", "mcp.resources_list", "mcp.resource_read", "29/29",
			"§27", "acceptance://greeting", "AAECAw==",
		},
		"CHANGELOG.md": {
			"P56", "mcp.resources_list", "mcp.resource_read", "29/29",
			"acceptance://greeting", "AAECAw==",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document MCP resources acceptance marker %q", rel, want)
			}
		}
	}
}

// TestMCPPromptsDocsAndAcceptance keeps the P56 stdio MCP prompts capability
// wired into the black-box acceptance matrix (fixture prompts methods +
// helper tools + client checks/audit) and the acceptance/benchmark docs in
// lock-step.
func TestMCPPromptsDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	mockMCP := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-mcp", "main.go"))
	for _, want := range []string{
		`"prompts"`, "prompts/list", "prompts/get", `"review"`, `"media"`,
		`"path"`, `"tone"`, "Please review", "I will review.",
		"image/png", "iVBORw0KGgo=", "acceptance://greeting/blob", "AAECAw==",
		"unknown prompt",
	} {
		if !strings.Contains(mockMCP, want) {
			t.Errorf("examples/acceptance/mock-mcp/main.go missing prompts marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{
		"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
		"call_mcp_list_prompts", "call_mcp_get_prompt_review",
		"call_mcp_get_prompt_media", "prompts/list 与 get_prompt",
	} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go missing MCP prompts scenario marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"mcp.prompts_list", "mcp.prompt_get",
		"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
		"call_mcp_list_prompts", "call_mcp_get_prompt_review",
		"call_mcp_get_prompt_media", "Acceptance review prompt",
		"Acceptance media prompt", "Please review hello.txt (brief)",
		"[image image/png, base64 length 12]",
		"[binary resource acceptance://greeting/blob (application/octet-stream), base64 length 8]",
		"6 MCP tools",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing MCP prompts marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"P57", "31 项", "mcp.prompts_list", "mcp.prompt_get",
			"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
			"Please review hello.txt (brief)", "image/png",
			"iVBORw0KGgo=", "AAECAw==", "review", "media",
		},
		"docs/product-acceptance.md": {
			"P57", "mcp.prompts_list", "mcp.prompt_get", "31/31",
			"prompts/list", "prompts/get", "mcp_acceptance_list_prompts",
			"mcp_acceptance_get_prompt", "image/png", "iVBORw0KGgo=", "AAECAw==",
		},
		"docs/ga-checklist.md": {
			"mcp.prompts_list", "mcp.prompt_get", "31 项",
			"mcp_<server>_list_prompts", "mcp_<server>_get_prompt", "29 项",
		},
		"docs/benchmarks.md": {
			"P57", "mcp.prompts_list", "mcp.prompt_get", "31/31",
			"§28", "prompts/list", "prompts/get", "image/png",
		},
		"CHANGELOG.md": {
			"P57", "mcp.prompts_list", "mcp.prompt_get", "31/31",
			"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
			"prompts/list", "prompts/get", "iVBORw0KGgo=", "AAECAw==",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document MCP prompts acceptance marker %q", rel, want)
			}
		}
	}
}

// TestMCPListChangedDocsAndAcceptance keeps the P57 stdio MCP list_changed
// catalog refresh wired into the black-box acceptance matrix (fixture
// notification + catalog swap, mock scenario, client checks/audit) and the
// acceptance/benchmark docs in lock-step.
func TestMCPListChangedDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	mockMCP := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-mcp", "main.go"))
	for _, want := range []string{
		"notifications/tools/list_changed", `"mutate"`, `"fresh"`,
		"catalog mutated", "fresh ok", "catalogVersion", "toolsListServed",
		"toolsListDone", "catalog already mutated",
	} {
		if !strings.Contains(mockMCP, want) {
			t.Errorf("examples/acceptance/mock-mcp/main.go missing list_changed marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{
		"mcp_acceptance_mutate", "mcp_acceptance_fresh", "call_mcp_mutate",
		"call_mcp_fresh", "call_mcp_mutate_again", "call_mcp_list_resources_after",
		"notifications/tools/list_changed",
	} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go missing MCP list_changed scenario marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"mcp.list_changed", "mcp.catalog_replace",
		"call_mcp_mutate", "call_mcp_fresh", "call_mcp_mutate_again",
		"call_mcp_list_resources_after", "catalog mutated", "fresh ok",
		"unknown_tool", "not registered", "8 MCP tools",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing MCP list_changed marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"P58", "33 项", "mcp.list_changed", "mcp.catalog_replace",
			"mcp_acceptance_mutate", "mcp_acceptance_fresh",
			"notifications/tools/list_changed", "catalog mutated", "fresh ok",
			"unknown_tool", "31 项", "29 项",
		},
		"docs/product-acceptance.md": {
			"P58", "mcp.list_changed", "mcp.catalog_replace", "33/33",
			"notifications/tools/list_changed", "mcp_acceptance_mutate",
			"mcp_acceptance_fresh", "catalog mutated", "fresh ok", "unknown_tool",
		},
		"docs/ga-checklist.md": {
			"mcp.list_changed", "mcp.catalog_replace", "33 项",
			"notifications/tools/list_changed", "P57 prompts 阶段为 31 项",
		},
		"docs/benchmarks.md": {
			"P58", "mcp.list_changed", "mcp.catalog_replace", "33/33",
			"§29", "notifications/tools/list_changed", "mcp_acceptance_fresh",
			"unknown_tool",
		},
		"CHANGELOG.md": {
			"P58", "mcp.list_changed", "mcp.catalog_replace", "33/33",
			"notifications/tools/list_changed", "mcp_acceptance_mutate",
			"mcp_acceptance_fresh", "unknown_tool", "fresh ok",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document MCP list_changed acceptance marker %q", rel, want)
			}
		}
	}
}

// TestReleaseRunbookConsistent keeps RELEASE.md in lock-step with VERSION, the
// Makefile and the release docs it points at. A stale version string, a renamed
// make target, or an empty FAQ/troubleshooting section fails CI instead of
// surfacing during a release.
func TestReleaseRunbookConsistent(t *testing.T) {
	root := repoRoot(t)
	version := strings.TrimSpace(readFile(t, filepath.Join(root, "VERSION")))
	body := readFile(t, filepath.Join(root, "RELEASE.md"))

	if !strings.Contains(body, version) {
		t.Errorf("RELEASE.md does not mention VERSION %q", version)
	}
	for _, want := range []string{"VERSION", "CHANGELOG.md", "RELEASE_NOTES.md"} {
		if !strings.Contains(body, want) {
			t.Errorf("RELEASE.md does not reference %s", want)
		}
	}
	for _, rel := range []string{
		"docs/release.md",
		"docs/release-gate.md",
		"docs/upgrade.md",
		"docs/faq.md",
		"docs/troubleshooting.md",
	} {
		if !strings.Contains(body, rel) {
			t.Errorf("RELEASE.md does not link to %s", rel)
		}
	}

	// Every `make <target>` used in the runbook must be a real Makefile target,
	// so renaming a target cannot silently break the documented release flow.
	makefile := readFile(t, filepath.Join(root, "Makefile"))
	targetRE := regexp.MustCompile(`(?m)^([a-zA-Z0-9_-]+):`)
	targets := make(map[string]bool)
	for _, m := range targetRE.FindAllStringSubmatch(makefile, -1) {
		targets[m[1]] = true
	}
	if len(targets) == 0 {
		t.Fatal("parsed zero Makefile targets")
	}
	makeRE := regexp.MustCompile(`\bmake ([a-z][a-z0-9-]*)`)
	used := 0
	for _, m := range makeRE.FindAllStringSubmatch(body, -1) {
		used++
		if !targets[m[1]] {
			t.Errorf("RELEASE.md uses `make %s`, but Makefile has no such target", m[1])
		}
	}
	if used == 0 {
		t.Fatal("RELEASE.md mentions no make targets; the runbook must be executable")
	}

	// The dispatch that introduced this doc set requires at least 8 FAQ entries
	// and a multi-section troubleshooting manual.
	faq := readFile(t, filepath.Join(root, "docs", "faq.md"))
	if n := len(regexp.MustCompile(`(?m)^## Q[0-9]+\.`).FindAllString(faq, -1)); n < 8 {
		t.Errorf("docs/faq.md has %d numbered Q&A entries, want >= 8", n)
	}
	trouble := readFile(t, filepath.Join(root, "docs", "troubleshooting.md"))
	if n := len(regexp.MustCompile(`(?m)^## [0-9]+\.`).FindAllString(trouble, -1)); n < 5 {
		t.Errorf("docs/troubleshooting.md has %d numbered sections, want >= 5", n)
	}
}

// TestTracekitVersionConsistent keeps the pinned tracekit version in lock-step
// across go.mod, the release gate script and user-facing docs. A dependency
// bump that forgets one of these places should fail CI rather than surface as a
// stale release instruction.
func TestTracekitVersionConsistent(t *testing.T) {
	root := repoRoot(t)
	gomod := readFile(t, filepath.Join(root, "go.mod"))

	requireBlockRE := regexp.MustCompile(`(?m)^\s*medivhc/tracekit\s+(v\S+)`)
	requireInlineRE := regexp.MustCompile(`(?m)^\s*require\s+medivhc/tracekit\s+(v\S+)`)
	replaceRE := regexp.MustCompile(`(?m)^replace\s+medivhc/tracekit\s*=>\s*\S+\s+(v\S+)`)

	requireVersion := ""
	if m := requireBlockRE.FindStringSubmatch(gomod); len(m) == 2 {
		requireVersion = m[1]
	}
	if m := requireInlineRE.FindStringSubmatch(gomod); len(m) == 2 {
		if requireVersion != "" && requireVersion != m[1] {
			t.Fatalf("go.mod has conflicting tracekit require versions %q and %q", requireVersion, m[1])
		}
		requireVersion = m[1]
	}
	if requireVersion == "" {
		t.Fatal("go.mod does not require medivhc/tracekit")
	}
	replaceMatch := replaceRE.FindStringSubmatch(gomod)
	if len(replaceMatch) != 2 {
		t.Fatal("go.mod does not replace medivhc/tracekit with a pinned version")
	}
	if replaceMatch[1] != requireVersion {
		t.Fatalf("go.mod tracekit require %q != replace %q", requireVersion, replaceMatch[1])
	}

	// The release gate must derive the version from go.mod. Hard-coding it is
	// what previously left the gate verifying the pre-upgrade version.
	script := readFile(t, filepath.Join(root, "scripts", "release-gate.sh"))
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`medivhc/tracekit@v\d`),
		regexp.MustCompile(`medivhc/tracekit\s+v\d`),
	} {
		if loc := re.FindString(script); loc != "" {
			t.Errorf("scripts/release-gate.sh hard-codes a tracekit version (%q); read it from go.mod instead", loc)
		}
	}

	for _, rel := range []string{
		"RELEASE.md",
		"docs/PLATFORMS.md",
		"docs/TRACEKIT.md",
		"docs/benchmarks.md",
		"docs/examples.md",
		"docs/p44-tracekit-v05-upgrade.md",
		"docs/quickstart.md",
		"docs/release-gate.md",
		"docs/tracing.md",
		"examples/README.md",
	} {
		body := readFile(t, filepath.Join(root, rel))
		if !strings.Contains(body, requireVersion) {
			t.Errorf("%s does not mention the pinned tracekit version %s", rel, requireVersion)
		}
	}
}

// TestTracingEventsDocumented keeps the observability catalog in
// docs/tracing.md aligned with the events the runtime actually emits. It walks
// every non-test Go file, extracts the name argument of tracing.Event calls
// (plus the dynamically chosen tool.* outcome) and fails when an emitted event
// has no catalog entry. Operators cannot build dashboards or alerts for an
// event the reference never documents.
func TestTracingEventsDocumented(t *testing.T) {
	root := repoRoot(t)
	doc := readFile(t, filepath.Join(root, "docs", "tracing.md"))
	eventPrefix := regexp.MustCompile(`^(api|engine|session|turn|tool|provider|process)\.`)

	// The catalog is the source of truth for the check direction we care
	// about: every event in code must appear in the doc.
	events := make(map[string]bool)
	add := func(name string) {
		if eventPrefix.MatchString(name) {
			events[name] = true
		}
	}

	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")} {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					sel, ok := node.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Event" {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "tracing" || len(node.Args) < 3 {
						return true
					}
					if lit, ok := node.Args[2].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if name, err := strconv.Unquote(lit.Value); err == nil {
							add(name)
						}
					}
				case *ast.AssignStmt:
					// tool.result/tool.error/tool.denied/tool.cancelled are
					// selected at runtime from a local `event` variable.
					mentionsEvent := false
					for _, lhs := range node.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name == "event" {
							mentionsEvent = true
						}
					}
					if !mentionsEvent {
						return true
					}
					for _, rhs := range node.Rhs {
						if lit, ok := rhs.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if name, err := strconv.Unquote(lit.Value); err == nil {
								add(name)
							}
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	for _, required := range []string{"tool.result", "tool.error", "tool.denied", "tool.cancelled"} {
		if !events[required] {
			t.Fatalf("event extraction missed %q; dynamic outcome detection broke", required)
		}
	}
	if len(events) == 0 {
		t.Fatal("parsed zero trace events")
	}
	for name := range events {
		if !strings.Contains(doc, "`"+name+"`") {
			t.Errorf("docs/tracing.md does not document trace event %q", name)
		}
	}

	// Guard against a doc entry that no longer exists in code. Exclude the
	// synthetic span markers that tracekit emits itself.
	for _, m := range regexp.MustCompile("`([a-z]+\\.[a-z_.]+)`").FindAllStringSubmatch(doc, -1) {
		name := m[1]
		if name == "span.start" || name == "span.end" || name == "detail.trace_id" {
			continue
		}
		if eventPrefix.MatchString(name) && !events[name] {
			t.Errorf("docs/tracing.md documents trace event %q, but no tracing.Event call emits it", name)
		}
	}
}

// TestMCPRootsDocsAndAcceptance keeps the P58 MCP client roots capability wired
// into the black-box acceptance matrix (fixture roots/list request + roots
// tool, mock scenario call after list_changed refresh, client check/audit) and
// the acceptance/benchmark docs in lock-step.
func TestMCPRootsDocsAndAcceptance(t *testing.T) {
	root := repoRoot(t)
	mockMCP := readFile(t, filepath.Join(root, "examples", "acceptance", "mock-mcp", "main.go"))
	for _, want := range []string{
		"roots/list", "rootsAdvertised", "rootsListChanged", "rootsResponse",
		"roots/list timed out", "advertised", "listChanged", `"roots"`,
	} {
		if !strings.Contains(mockMCP, want) {
			t.Errorf("examples/acceptance/mock-mcp/main.go missing roots marker %s", want)
		}
	}
	mockOpenAI := readFile(t, filepath.Join(root, "examples", "demo", "mock-openai", "main.go"))
	for _, want := range []string{
		"mcp_acceptance_roots", "call_mcp_roots", "roots/list",
	} {
		if !strings.Contains(mockOpenAI, want) {
			t.Errorf("examples/demo/mock-openai/main.go missing MCP roots scenario marker %s", want)
		}
	}
	client := readFile(t, filepath.Join(root, "examples", "acceptance", "client", "main.go"))
	for _, want := range []string{
		"mcp.roots_list", "call_mcp_roots", "mcp_acceptance_roots",
		"advertised", "listChanged", "workspace", "9 MCP tools", "8 MCP tools",
	} {
		if !strings.Contains(client, want) {
			t.Errorf("examples/acceptance/client/main.go missing MCP roots marker %s", want)
		}
	}

	checks := map[string][]string{
		"examples/acceptance/README.md": {
			"P59", "34 项", "mcp.roots_list", "mcp_acceptance_roots",
			"roots/list", "workspace", "33 项", "31 项", "29 项",
		},
		"docs/product-acceptance.md": {
			"P59", "mcp.roots_list", "34/34", "roots/list",
			"mcp_acceptance_roots", "listChanged=false", "§31",
		},
		"docs/ga-checklist.md": {
			"mcp.roots_list", "34 项", "roots/list",
			"P58 list_changed 阶段为 33 项",
		},
		"docs/benchmarks.md": {
			"P59", "mcp.roots_list", "34/34", "§31", "roots/list",
			"mcp_acceptance_roots",
		},
		"CHANGELOG.md": {
			"P59", "mcp.roots_list", "34/34", "roots/list",
			"mcp_acceptance_roots", "9 MCP tools",
		},
	}
	for rel, wants := range checks {
		body := readFile(t, filepath.Join(root, filepath.FromSlash(rel)))
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not document MCP roots acceptance marker %q", rel, want)
			}
		}
	}
}
