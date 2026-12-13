package api_test

// P38 contract coverage: a machine-readable snapshot of the public HTTP API
// surface.
//
// The snapshot records, for every route: the success status/content type, the
// JSON schema observed on the wire (object fields, array item shape, nullable
// markers and RFC3339 timestamps), the exact Allow header for unsupported
// methods, and the SSE handshake/event schemas. A second section records the
// shared error envelope for representative status/code pairs.
//
// The committed golden file is internal/api/testdata/api-surface.golden.json.
// On drift the test writes a leaf-level report to
// out/contract-surface/api-surface-report.{json,md} and fails, so a CI run
// fails while still leaving an actionable diff. Intentional changes are
// accepted with:
//
//	UPDATE_API_SURFACE=1 go test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1
//
// The snapshot contains shapes, not values: IDs, timestamps and free-form text
// are represented by their JSON type (with RFC3339 timestamps tagged as
// date-time), so deterministic mock runs produce a stable file.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tools"
)

const (
	p38SurfaceVersion = 1
	p38GoldenRelPath  = "internal/api/testdata/api-surface.golden.json"
	p38ReportRelDir   = "out/contract-surface"
)

type surfaceSnapshot struct {
	Version int                      `json:"version"`
	Routes  map[string]*surfaceRoute `json:"routes"`
	Errors  map[string]*surfaceError `json:"errors"`
}

type surfaceRoute struct {
	Method      string                    `json:"method"`
	Path        string                    `json:"path"`
	Status      int                       `json:"status"`
	ContentType string                    `json:"content_type"`
	Allow       []string                  `json:"allow,omitempty"`
	Schema      *surfaceSchema            `json:"schema,omitempty"`
	SSEHeaders  map[string]string         `json:"sse_headers,omitempty"`
	SSEEvents   map[string]*surfaceSchema `json:"sse_events,omitempty"`
}

type surfaceError struct {
	Method      string         `json:"method"`
	Path        string         `json:"path"`
	Status      int            `json:"status"`
	ContentType string         `json:"content_type"`
	Code        string         `json:"code"`
	Retryable   bool           `json:"retryable"`
	Schema      *surfaceSchema `json:"schema"`
}

// surfaceSchema is intentionally a small subset of JSON Schema. It captures
// the parts that matter for wire compatibility: container/leaf type, object
// fields, array item shape, nullability and the RFC3339 format tag.
type surfaceSchema struct {
	Type     string                    `json:"type"`
	Nullable bool                      `json:"nullable,omitempty"`
	Format   string                    `json:"format,omitempty"`
	Fields   map[string]*surfaceSchema `json:"fields,omitempty"`
	Items    *surfaceSchema            `json:"items,omitempty"`
}

type surfaceAccumulator struct {
	routes map[string]*surfaceRoute
	errors map[string]*surfaceError
}

func newSurfaceAccumulator() *surfaceAccumulator {
	return &surfaceAccumulator{
		routes: make(map[string]*surfaceRoute),
		errors: make(map[string]*surfaceError),
	}
}

func (a *surfaceAccumulator) route(method, path string) *surfaceRoute {
	key := method + " " + path
	if a.routes[key] == nil {
		a.routes[key] = &surfaceRoute{Method: method, Path: path}
	}
	return a.routes[key]
}

func (a *surfaceAccumulator) addJSON(t *testing.T, method, path string, status int, hdr http.Header, body []byte) {
	t.Helper()
	schema, err := schemaFromJSON(body)
	if err != nil {
		t.Fatalf("%s %s: decode response schema: %v; body=%s", method, path, err, truncate(body))
	}
	r := a.route(method, path)
	if r.Status == 0 {
		r.Status = status
	} else if r.Status != status {
		t.Fatalf("%s %s: inconsistent success status %d vs %d", method, path, r.Status, status)
	}
	if r.ContentType == "" {
		r.ContentType = hdr.Get("Content-Type")
	}
	r.Schema = mergeSurfaceSchema(r.Schema, schema)
}

func (a *surfaceAccumulator) addError(t *testing.T, name, method, path string, status int, hdr http.Header, body []byte) {
	t.Helper()
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("%s %s: decode error envelope: %v; body=%s", method, path, err, truncate(body))
	}
	schema, err := schemaFromJSON(body)
	if err != nil {
		t.Fatalf("%s %s: decode error schema: %v; body=%s", method, path, err, truncate(body))
	}
	a.errors[name] = &surfaceError{
		Method:      method,
		Path:        path,
		Status:      status,
		ContentType: hdr.Get("Content-Type"),
		Code:        envelope.Error.Code,
		Retryable:   envelope.Error.Retryable,
		Schema:      schema,
	}
}

func (a *surfaceAccumulator) addSSEHandshake(path string, hdr http.Header) {
	r := a.route(http.MethodGet, path)
	r.Status = http.StatusOK
	r.ContentType = hdr.Get("Content-Type")
	r.SSEHeaders = map[string]string{}
	for _, name := range []string{"Cache-Control", "Connection", "X-Accel-Buffering"} {
		if v := hdr.Get(name); v != "" {
			r.SSEHeaders[name] = v
		}
	}
}

func (a *surfaceAccumulator) addSSEEvent(t *testing.T, path, event string, data map[string]any) {
	t.Helper()
	r := a.route(http.MethodGet, path)
	if r.SSEEvents == nil {
		r.SSEEvents = make(map[string]*surfaceSchema)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal SSE %s data: %v", event, err)
	}
	schema, err := schemaFromJSON(raw)
	if err != nil {
		t.Fatalf("decode SSE %s schema: %v", event, err)
	}
	r.SSEEvents[event] = mergeSurfaceSchema(r.SSEEvents[event], schema)
}

func (a *surfaceAccumulator) snapshot() *surfaceSnapshot {
	return &surfaceSnapshot{
		Version: p38SurfaceVersion,
		Routes:  a.routes,
		Errors:  a.errors,
	}
}

func schemaFromJSON(body []byte) (*surfaceSchema, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return schemaOfValue(v), nil
}

func schemaOfValue(v any) *surfaceSchema {
	switch x := v.(type) {
	case nil:
		return &surfaceSchema{Type: "null"}
	case bool:
		return &surfaceSchema{Type: "boolean"}
	case string:
		s := &surfaceSchema{Type: "string"}
		if _, err := time.Parse(time.RFC3339Nano, x); err == nil {
			s.Format = "date-time"
		}
		return s
	case float64:
		// JSON does not distinguish ints from floats on the wire. Keep the
		// snapshot stable by using one numeric type.
		return &surfaceSchema{Type: "number"}
	case []any:
		s := &surfaceSchema{Type: "array"}
		for _, item := range x {
			s.Items = mergeSurfaceSchema(s.Items, schemaOfValue(item))
		}
		return s
	case map[string]any:
		s := &surfaceSchema{Type: "object", Fields: make(map[string]*surfaceSchema, len(x))}
		for k, child := range x {
			s.Fields[k] = schemaOfValue(child)
		}
		return s
	default:
		return &surfaceSchema{Type: fmt.Sprintf("%T", v)}
	}
}

func mergeSurfaceSchema(a, b *surfaceSchema) *surfaceSchema {
	if a == nil {
		return cloneSurfaceSchema(b)
	}
	if b == nil {
		return cloneSurfaceSchema(a)
	}
	if a.Type == "null" && b.Type != "null" {
		out := cloneSurfaceSchema(b)
		out.Nullable = true
		return out
	}
	if b.Type == "null" && a.Type != "null" {
		out := cloneSurfaceSchema(a)
		out.Nullable = true
		return out
	}
	if a.Type != b.Type {
		return &surfaceSchema{Type: "any", Nullable: a.Nullable || b.Nullable}
	}
	out := cloneSurfaceSchema(a)
	out.Nullable = a.Nullable || b.Nullable
	if a.Format != b.Format {
		out.Format = ""
	}
	switch a.Type {
	case "object":
		if out.Fields == nil {
			out.Fields = make(map[string]*surfaceSchema)
		}
		for k, child := range b.Fields {
			out.Fields[k] = mergeSurfaceSchema(out.Fields[k], child)
		}
	case "array":
		out.Items = mergeSurfaceSchema(a.Items, b.Items)
	}
	return out
}

func cloneSurfaceSchema(s *surfaceSchema) *surfaceSchema {
	if s == nil {
		return nil
	}
	out := &surfaceSchema{Type: s.Type, Nullable: s.Nullable, Format: s.Format}
	if s.Fields != nil {
		out.Fields = make(map[string]*surfaceSchema, len(s.Fields))
		for k, child := range s.Fields {
			out.Fields[k] = cloneSurfaceSchema(child)
		}
	}
	out.Items = cloneSurfaceSchema(s.Items)
	return out
}

func TestP38ContractAPISurfaceSnapshot(t *testing.T) {
	snapshot := collectAPISurface(t)
	got, err := canonicalSurfaceJSON(snapshot)
	if err != nil {
		t.Fatalf("marshal surface snapshot: %v", err)
	}

	root := p38RepoRoot(t)
	goldenPath := filepath.Join(root, p38GoldenRelPath)
	if os.Getenv("UPDATE_API_SURFACE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("write golden snapshot: %v", err)
		}
		t.Logf("updated API surface snapshot: %s", goldenPath)
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read API surface golden %s: %v\nrun UPDATE_API_SURFACE=1 go test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1", goldenPath, err)
	}
	if bytes.Equal(want, got) {
		return
	}

	report := buildSurfaceDiff(want, got)
	reportDir := filepath.Join(root, p38ReportRelDir)
	if err := writeSurfaceReport(reportDir, p38GoldenRelPath, report); err != nil {
		t.Fatalf("write API surface diff report: %v", err)
	}
	t.Fatalf("public API surface drifted from %s\n%s\nreport: %s\naccept an intentional change with UPDATE_API_SURFACE=1 go test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1",
		p38GoldenRelPath, report.Summary(), reportDir)
}

type surfaceDiff struct {
	Golden  string          `json:"golden"`
	OK      bool            `json:"ok"`
	Added   []surfaceLeaf   `json:"added,omitempty"`
	Removed []surfaceLeaf   `json:"removed,omitempty"`
	Changed []surfaceChange `json:"changed,omitempty"`
}

type surfaceLeaf struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

type surfaceChange struct {
	Path string `json:"path"`
	Old  any    `json:"old"`
	New  any    `json:"new"`
}

func (d *surfaceDiff) Summary() string {
	if len(d.Added) == 0 && len(d.Removed) == 0 && len(d.Changed) == 0 {
		return "API surface changed but no leaf differences were found (formatting/ordering only)."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "API surface diff: %d added, %d removed, %d changed", len(d.Added), len(d.Removed), len(d.Changed))
	appendLeaves := func(prefix string, leaves []surfaceLeaf, limit int) {
		for i, leaf := range leaves {
			if i >= limit {
				fmt.Fprintf(&b, "\n  %s ... (%d more)", prefix, len(leaves)-limit)
				return
			}
			fmt.Fprintf(&b, "\n  %s %s = %v", prefix, leaf.Path, leaf.Value)
		}
	}
	appendLeaves("+", d.Added, 20)
	for i, change := range d.Changed {
		if i >= 20 {
			fmt.Fprintf(&b, "\n  ~ ... (%d more)", len(d.Changed)-20)
			break
		}
		fmt.Fprintf(&b, "\n  ~ %s: %v -> %v", change.Path, change.Old, change.New)
	}
	appendLeaves("-", d.Removed, 20)
	return b.String()
}

func buildSurfaceDiff(want, got []byte) *surfaceDiff {
	d := &surfaceDiff{Golden: p38GoldenRelPath}
	oldLeaves := flattenSurfaceJSON(want)
	newLeaves := flattenSurfaceJSON(got)
	for path, oldValue := range oldLeaves {
		newValue, ok := newLeaves[path]
		if !ok {
			d.Removed = append(d.Removed, surfaceLeaf{Path: path, Value: oldValue})
			continue
		}
		if !reflect.DeepEqual(oldValue, newValue) {
			d.Changed = append(d.Changed, surfaceChange{Path: path, Old: oldValue, New: newValue})
		}
	}
	for path, newValue := range newLeaves {
		if _, ok := oldLeaves[path]; !ok {
			d.Added = append(d.Added, surfaceLeaf{Path: path, Value: newValue})
		}
	}
	sort.Slice(d.Added, func(i, j int) bool { return d.Added[i].Path < d.Added[j].Path })
	sort.Slice(d.Removed, func(i, j int) bool { return d.Removed[i].Path < d.Removed[j].Path })
	sort.Slice(d.Changed, func(i, j int) bool { return d.Changed[i].Path < d.Changed[j].Path })
	d.OK = len(d.Added) == 0 && len(d.Removed) == 0 && len(d.Changed) == 0
	return d
}

func flattenSurfaceJSON(raw []byte) map[string]any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return map[string]any{"<invalid-json>": err.Error()}
	}
	out := make(map[string]any)
	flattenSurfaceValue("$", v, out)
	return out
}

func flattenSurfaceValue(prefix string, v any, out map[string]any) {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			out[prefix] = map[string]any{}
			return
		}
		for k, child := range x {
			flattenSurfaceValue(prefix+"."+k, child, out)
		}
	case []any:
		if len(x) == 0 {
			out[prefix] = []any{}
			return
		}
		for i, child := range x {
			flattenSurfaceValue(fmt.Sprintf("%s[%d]", prefix, i), child, out)
		}
	default:
		out[prefix] = x
	}
}

func writeSurfaceReport(dir, golden string, d *surfaceDiff) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	d.Golden = golden
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(dir, "api-surface-report.json"), raw, 0o644); err != nil {
		return err
	}

	var md strings.Builder
	fmt.Fprintf(&md, "# API surface drift\n\n")
	fmt.Fprintf(&md, "Golden: `%s`\n\n", golden)
	fmt.Fprintf(&md, "- Added: %d\n- Removed: %d\n- Changed: %d\n\n", len(d.Added), len(d.Removed), len(d.Changed))
	if len(d.Added) > 0 {
		md.WriteString("## Added\n\n| Path | Value |\n|---|---|\n")
		for _, leaf := range d.Added {
			fmt.Fprintf(&md, "| `%s` | `%v` |\n", leaf.Path, leaf.Value)
		}
		md.WriteString("\n")
	}
	if len(d.Removed) > 0 {
		md.WriteString("## Removed\n\n| Path | Value |\n|---|---|\n")
		for _, leaf := range d.Removed {
			fmt.Fprintf(&md, "| `%s` | `%v` |\n", leaf.Path, leaf.Value)
		}
		md.WriteString("\n")
	}
	if len(d.Changed) > 0 {
		md.WriteString("## Changed\n\n| Path | Old | New |\n|---|---|---|\n")
		for _, c := range d.Changed {
			fmt.Fprintf(&md, "| `%s` | `%v` | `%v` |\n", c.Path, c.Old, c.New)
		}
		md.WriteString("\n")
	}
	return os.WriteFile(filepath.Join(dir, "api-surface-report.md"), []byte(md.String()), 0o644)
}

func canonicalSurfaceJSON(s *surfaceSnapshot) ([]byte, error) {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func p38RepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func collectAPISurface(t *testing.T) *surfaceSnapshot {
	t.Helper()

	workspace := t.TempDir()
	registry := toolsRegistryForSurface(t)
	env := newStreamContractEnvWithTools(t, &scriptedToolProvider{}, registry)
	acc := newSurfaceAccumulator()

	// Health and version.
	status, hdr, body := env.request(http.MethodGet, "/v1/healthz", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/healthz", status, hdr, body)
	status, hdr, body = env.request(http.MethodGet, "/v1/version", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/version", status, hdr, body)

	// A session with every optional create field populated.
	status, hdr, body = env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"title":         "p38 surface",
		"provider":      "openai",
		"model":         "gpt-surface",
		"system_prompt": "surface snapshot",
		"workspace":     workspace,
		"metadata":      map[string]any{"source": "p38"},
	}, nil)
	acc.addJSON(t, http.MethodPost, "/v1/sessions", status, hdr, body)
	base := decodeSessionID(t, body)

	// Idle sessions used only by cancel/complete.
	cancelSess := env.createSession(t)
	completeSess := env.createSession(t)

	// List with and without a cursor; the merge makes next_after optional.
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions?limit=2", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions", status, hdr, body)
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions", status, hdr, body)

	// Subscribe before submitting so the capture includes the queued event.
	stream, sseResp := openSurfaceSSE(t, env, base)
	acc.addSSEHandshake("/v1/sessions/{id}/events", sseResp.Header)

	status, hdr, body = env.requestJSON(http.MethodPost, "/v1/sessions/"+base+"/turns",
		map[string]any{"input": "surface turn"}, nil)
	acc.addJSON(t, http.MethodPost, "/v1/sessions/{id}/turns", status, hdr, body)
	turnID := decodeTurnID(t, body)

	for {
		msg := stream.next(t)
		acc.addSSEEvent(t, "/v1/sessions/{id}/events", msg.Event, msg.Data)
		if msg.Event == "turn.finished" {
			if id, _ := msg.Data["turn_id"].(string); id == turnID {
				break
			}
		}
	}
	env.waitTurnStatus(t, base, turnID, "completed", 10*time.Second)

	// Persisted views after a completed tool loop.
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/"+base+"/turns", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions/{id}/turns", status, hdr, body)
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/"+base+"/messages", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions/{id}/messages", status, hdr, body)
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/"+base+"/audit", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions/{id}/audit", status, hdr, body)
	status, hdr, body = env.request(http.MethodGet, "/v1/audit/verify", nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/audit/verify", status, hdr, body)

	// Detail before complete has usage but no completed_at.
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/"+base, nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions/{id}", status, hdr, body)

	// Cancel an idle session (zero cancelled turns) and complete another.
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions/"+cancelSess.ID+"/cancel", nil, nil)
	acc.addJSON(t, http.MethodPost, "/v1/sessions/{id}/cancel", status, hdr, body)
	status, hdr, body = env.request(http.MethodPost, "/v1/sessions/"+completeSess.ID+"/complete", nil, nil)
	acc.addJSON(t, http.MethodPost, "/v1/sessions/{id}/complete", status, hdr, body)

	// Detail after complete adds completed_at to the same route schema.
	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/"+completeSess.ID, nil, nil)
	acc.addJSON(t, http.MethodGet, "/v1/sessions/{id}", status, hdr, body)

	collectSurfaceErrors(t, env, acc, base)
	collectSurfaceMethodMatrix(t, env, acc, base)
	return acc.snapshot()
}

func collectSurfaceErrors(t *testing.T, env *contractEnv, acc *surfaceAccumulator, sessionID string) {
	t.Helper()

	status, hdr, body := env.requestAuth(http.MethodGet, "/v1/healthz", nil, nil, "")
	acc.addError(t, "unauthorized", http.MethodGet, "/v1/healthz", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet, "/v1/p38-surface-missing", nil, nil)
	acc.addError(t, "not_found", http.MethodGet, "/v1/p38-surface-missing", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet, "/v1/sessions/ses_p38_missing", nil, nil)
	acc.addError(t, "session_not_found", http.MethodGet, "/v1/sessions/{id}", status, hdr, body)

	status, hdr, body = env.request(http.MethodPost, "/v1/sessions", []byte(`{"bogus":true}`), nil)
	acc.addError(t, "invalid_request", http.MethodPost, "/v1/sessions", status, hdr, body)

	status, hdr, body = env.request(http.MethodGet,
		"/v1/sessions/"+sessionID+"/events", nil,
		map[string]string{"Last-Event-ID": "not-a-number"})
	acc.addError(t, "bad_request", http.MethodGet, "/v1/sessions/{id}/events", status, hdr, body)

	// Two different bodies under one idempotency key produce a conflict.
	key := map[string]string{"Idempotency-Key": "p38-surface-idem"}
	status, hdr, body = env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"provider":  "openai",
		"model":     "gpt-surface",
		"workspace": t.TempDir(),
		"title":     "idem one",
	}, key)
	if status != http.StatusCreated {
		t.Fatalf("idempotency seed create = %d, want 201; body=%s", status, truncate(body))
	}
	status, hdr, body = env.requestJSON(http.MethodPost, "/v1/sessions", map[string]any{
		"provider":  "openai",
		"model":     "gpt-surface",
		"workspace": t.TempDir(),
		"title":     "idem two",
	}, key)
	acc.addError(t, "idempotency_conflict", http.MethodPost, "/v1/sessions", status, hdr, body)
}

func collectSurfaceMethodMatrix(t *testing.T, env *contractEnv, acc *surfaceAccumulator, sessionID string) {
	t.Helper()

	paths := []string{
		"/v1/healthz",
		"/v1/version",
		"/v1/sessions",
		"/v1/sessions/{id}",
		"/v1/sessions/{id}/turns",
		"/v1/sessions/{id}/messages",
		"/v1/sessions/{id}/events",
		"/v1/sessions/{id}/cancel",
		"/v1/sessions/{id}/complete",
		"/v1/sessions/{id}/audit",
		"/v1/audit/verify",
	}
	for _, tmpl := range paths {
		allowed := map[string]bool{}
		for _, r := range acc.routes {
			if r.Path == tmpl {
				allowed[r.Method] = true
			}
		}
		wrong := http.MethodDelete
		if allowed[http.MethodDelete] || len(allowed) == 0 {
			wrong = http.MethodPut
		}
		actual := strings.ReplaceAll(tmpl, "{id}", sessionID)
		status, hdr, body := env.request(wrong, actual, nil, nil)
		if status != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 405; body=%s", wrong, tmpl, status, truncate(body))
		}
		if name := "method_not_allowed"; acc.errors[name] == nil {
			acc.addError(t, name, wrong, tmpl, status, hdr, body)
		}
		allow := splitAllow(hdr.Get("Allow"))
		for _, r := range acc.routes {
			if r.Path == tmpl {
				r.Allow = allow
			}
		}
	}
}

func splitAllow(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func decodeSessionID(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.ID == "" {
		t.Fatalf("decode session id: %v; body=%s", err, truncate(body))
	}
	return v.ID
}

func decodeTurnID(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.TurnID == "" {
		t.Fatalf("decode turn id: %v; body=%s", err, truncate(body))
	}
	return v.TurnID
}

func openSurfaceSSE(t *testing.T, env *contractEnv, sessionID string) (*sseStream, *http.Response) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		env.baseURL+"/v1/sessions/"+sessionID+"/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		t.Fatalf("SSE status = %d, want 200; body=%s", resp.StatusCode, truncate(b))
	}
	stream := &sseStream{msgs: make(chan sseMessage, 64), cancel: cancel, body: resp.Body}
	t.Cleanup(stream.close)
	go stream.read(resp.Body)
	return stream, resp
}

func toolsRegistryForSurface(t *testing.T) *tools.Registry {
	t.Helper()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{}); err != nil {
		t.Fatalf("register file tools: %v", err)
	}
	return registry
}
