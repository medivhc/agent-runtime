package tracing

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type wireEvent struct {
	Level  string         `json:"level"`
	Trace  string         `json:"trace"`
	Span   string         `json:"span"`
	Parent string         `json:"parent"`
	Event  string         `json:"event"`
	KV     map[string]any `json:"kv"`
}

func readWireEvents(t *testing.T, dir string) []wireEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []wireEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev wireEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode %s: %v (%q)", name, err, line)
			}
			out = append(out, ev)
		}
		if err := sc.Err(); err != nil {
			_ = f.Close()
			t.Fatalf("scan %s: %v", name, err)
		}
		_ = f.Close()
	}
	return out
}

func findEvent(events []wireEvent, name string) (wireEvent, bool) {
	for _, ev := range events {
		if ev.Event == name {
			return ev, true
		}
	}
	return wireEvent{}, false
}

func initTestTracer(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := Init(Config{Enabled: true, Dir: dir, MinLevel: LevelTrace, Capacity: 256}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Close() })
	return dir
}

func TestInitWritesNDJSONWithTraceContext(t *testing.T) {
	dir := initTestTracer(t)
	ctx := context.Background()

	ctx, root := Start(ctx, "root.work")
	Event(ctx, LevelInfo, "root.event", Str("k", "v"), Int("n", 7), Bool("ok", true))

	childCtx, child := Start(ctx, "child.work")
	Event(childCtx, LevelInfo, "child.event", Str("step", "inner"))
	End(childCtx, child, Str("status", "done"))
	End(ctx, root, Str("status", "done"))

	if err := Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	events := readWireEvents(t, dir)
	if len(events) < 6 {
		t.Fatalf("events = %d, want at least 6: %+v", len(events), events)
	}

	rootStart, ok := findEvent(events, "span.start")
	if !ok {
		t.Fatal("missing span.start")
	}
	if rootStart.Trace == "" || rootStart.Trace == "0" {
		t.Fatalf("span.start has no trace id: %+v", rootStart)
	}

	for _, ev := range events {
		if ev.Trace != rootStart.Trace {
			t.Fatalf("event %q trace = %q, want %q", ev.Event, ev.Trace, rootStart.Trace)
		}
		if ev.Span == "" || ev.Span == "0" {
			t.Fatalf("event %q has no span id: %+v", ev.Event, ev)
		}
	}

	rootEvent, ok := findEvent(events, "root.event")
	if !ok {
		t.Fatal("missing root.event")
	}
	if rootEvent.KV["k"] != "v" {
		t.Fatalf("root.event kv = %+v", rootEvent.KV)
	}
	if n, _ := rootEvent.KV["n"].(float64); n != 7 {
		t.Fatalf("root.event n = %#v", rootEvent.KV["n"])
	}
	if ok, _ := rootEvent.KV["ok"].(bool); !ok {
		t.Fatalf("root.event ok = %#v", rootEvent.KV["ok"])
	}

	childStart, ok := findEvent(events, "child.event")
	if !ok {
		t.Fatal("missing child.event")
	}
	if childStart.Parent == "" || childStart.Parent == "0" {
		t.Fatalf("child.event has no parent span: %+v", childStart)
	}
	if childStart.KV["step"] != "inner" {
		t.Fatalf("child.event kv = %+v", childStart.KV)
	}

	childEnd, ok := findEvent(events, "span.end")
	if !ok {
		t.Fatal("missing span.end")
	}
	if _, ok := childEnd.KV["dur"]; !ok {
		t.Fatalf("span.end missing dur: %+v", childEnd.KV)
	}
}

func TestEventWithoutSpanGetsTraceID(t *testing.T) {
	dir := initTestTracer(t)
	Event(context.Background(), LevelInfo, "standalone.event", Str("k", "v"))
	Event(nil, LevelInfo, "standalone.event.two")
	if err := Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readWireEvents(t, dir)
	ev, ok := findEvent(events, "standalone.event")
	if !ok {
		t.Fatal("missing standalone.event")
	}
	if ev.Trace == "" || ev.Trace == "0" || ev.Span == "" || ev.Span == "0" {
		t.Fatalf("standalone event has no ids: %+v", ev)
	}
	// Events without a context span fall back to the process root span rather
	// than creating a throwaway trace per event, so they share one trace id.
	second, ok := findEvent(events, "standalone.event.two")
	if !ok {
		t.Fatal("missing standalone.event.two")
	}
	if second.Trace != ev.Trace || second.Span != ev.Span {
		t.Fatalf("unscoped events differ: first=%+v second=%+v", ev, second)
	}
	rootStart, ok := findEvent(events, "span.start")
	if !ok {
		t.Fatal("missing process root span.start")
	}
	if ev.Span != rootStart.Span || ev.Trace != rootStart.Trace {
		t.Fatalf("unscoped event %+v is not on process root %+v", ev, rootStart)
	}
}

// TestProcessRootSharesTraceAcrossTopLevelWork covers issue #7 acceptance:
// process events, top-level spans (engine/session/API roots) and unscoped
// events must share one trace id per process. Nested work keeps parent links.
func TestProcessRootSharesTraceAcrossTopLevelWork(t *testing.T) {
	dir := initTestTracer(t)
	Event(context.Background(), LevelInfo, "process.start")

	ctxA, spanA := Start(context.Background(), "work.a")
	Event(ctxA, LevelInfo, "work.a.event")
	ctxAChild, spanAChild := Start(ctxA, "work.a.child")
	Event(ctxAChild, LevelInfo, "work.a.child.event")
	End(ctxAChild, spanAChild)
	End(ctxA, spanA)

	// A second top-level unit with its own request context values still joins
	// the process root trace and preserves the caller's context values.
	type ctxKey struct{}
	reqCtx := context.WithValue(context.Background(), ctxKey{}, "req-value")
	ctxB, spanB := Start(reqCtx, "work.b")
	if got := ctxB.Value(ctxKey{}); got != "req-value" {
		t.Fatalf("Start dropped caller context value: %v", got)
	}
	Event(ctxB, LevelInfo, "work.b.event")
	End(ctxB, spanB)

	Event(context.Background(), LevelInfo, "process.stop")
	if err := Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readWireEvents(t, dir)

	rootStart, ok := findEvent(events, "span.start")
	if !ok {
		t.Fatal("missing process root span.start")
	}
	if rootStart.KV["name"] != RootSpanName {
		t.Fatalf("first span.start name = %v, want %q", rootStart.KV["name"], RootSpanName)
	}
	rootTrace := rootStart.Trace
	if rootTrace == "" || rootTrace == "0" {
		t.Fatalf("process root trace id is empty: %+v", rootStart)
	}

	for _, name := range []string{
		"process.start", "process.stop",
		"work.a.event", "work.a.child.event", "work.b.event",
	} {
		ev, ok := findEvent(events, name)
		if !ok {
			t.Fatalf("missing event %q", name)
		}
		if ev.Trace != rootTrace {
			t.Fatalf("event %q trace = %q, want process root %q", name, ev.Trace, rootTrace)
		}
	}
	if got := SpanTraceID(spanA); got != rootTrace {
		t.Fatalf("work.a span trace = %q, want %q", got, rootTrace)
	}
	if got := SpanTraceID(spanB); got != rootTrace {
		t.Fatalf("work.b span trace = %q, want %q", got, rootTrace)
	}
	if got := TraceID(ctxAChild); got != rootTrace {
		t.Fatalf("child context trace = %q, want %q", got, rootTrace)
	}

	// Top-level spans are children of the process root; nested spans point to
	// their immediate parent.
	wireSpan := func(name string) wireEvent {
		t.Helper()
		for _, ev := range events {
			if ev.Event == "span.start" && ev.KV["name"] == name {
				return ev
			}
		}
		t.Fatalf("missing span.start name=%q in %+v", name, events)
		return wireEvent{}
	}
	a := wireSpan("work.a")
	b := wireSpan("work.b")
	child := wireSpan("work.a.child")
	if a.Parent != rootStart.Span || b.Parent != rootStart.Span {
		t.Fatalf("top-level parents = %q/%q, want root span %q", a.Parent, b.Parent, rootStart.Span)
	}
	if child.Parent != a.Span {
		t.Fatalf("child parent = %q, want work.a span %q", child.Parent, a.Span)
	}
}

func TestInitResetsRootSpanAcrossReinit(t *testing.T) {
	dir := initTestTracer(t)
	Event(context.Background(), LevelInfo, "first.event")
	if err := Flush(); err != nil {
		t.Fatalf("Flush first: %v", err)
	}
	first := readWireEvents(t, dir)
	if len(first) == 0 {
		t.Fatal("no events from first tracer")
	}
	firstRoot, ok := findEvent(first, "span.start")
	if !ok {
		t.Fatal("missing first process root span.start")
	}

	if err := Init(Config{Enabled: false, Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init disabled: %v", err)
	}
	if _, span := Start(context.Background(), "disabled.work"); !span.IsZero() {
		t.Fatalf("Start while disabled returned span %+v", span)
	}
	dir2 := t.TempDir()
	if err := Init(Config{Enabled: true, Dir: dir2, MinLevel: LevelTrace, Capacity: 64}); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	ctx, span := Start(context.Background(), "second.work")
	if span.IsZero() {
		t.Fatal("Start after re-Init returned zero span")
	}
	Event(ctx, LevelInfo, "second.event")
	End(ctx, span)
	if err := Flush(); err != nil {
		t.Fatalf("Flush second: %v", err)
	}
	second := readWireEvents(t, dir2)
	root2, ok := findEvent(second, "span.start")
	if !ok {
		t.Fatal("missing second process root span.start")
	}
	if root2.Trace == "" || root2.Trace == firstRoot.Trace {
		t.Fatalf("second root trace = %q, want fresh trace distinct from %q", root2.Trace, firstRoot.Trace)
	}
}

func TestFromEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg := FromEnv()
		if !cfg.Enabled || cfg.Dir != DefaultDir || cfg.MinLevel != LevelInfo || cfg.Capacity != DefaultCapacity {
			t.Fatalf("FromEnv() = %+v", cfg)
		}
	})

	t.Run("overrides", func(t *testing.T) {
		t.Setenv("AGENT_TRACE_DIR", "/tmp/trace-test")
		t.Setenv("AGENT_TRACE_LEVEL", "warn")
		t.Setenv("AGENT_TRACE_CAPACITY", "1024")
		cfg := FromEnv()
		if cfg.Dir != "/tmp/trace-test" || cfg.MinLevel != LevelWarn || cfg.Capacity != 1024 {
			t.Fatalf("FromEnv() = %+v", cfg)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		for _, v := range []string{"off", "false", "0", "no", "OFF"} {
			t.Setenv("AGENT_TRACE", v)
			if FromEnv().Enabled {
				t.Fatalf("AGENT_TRACE=%q left tracing enabled", v)
			}
		}
	})
}

func TestDisabledIsNoop(t *testing.T) {
	if err := Init(Config{Enabled: false, Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if Enabled() {
		t.Fatal("Enabled() = true for disabled config")
	}
	ctx, span := Start(context.Background(), "noop")
	if !span.IsZero() {
		t.Fatalf("span = %+v, want zero", span)
	}
	Event(ctx, LevelInfo, "noop.event")
	End(ctx, span)
	if err := Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if Enabled() {
		t.Fatal("Enabled() = true after Close")
	}
}

func TestTraceIDHelpers(t *testing.T) {
	initTestTracer(t)
	if TraceID(context.Background()) != "" {
		t.Fatal("TraceID without span should be empty")
	}
	ctx, span := Start(context.Background(), "ids")
	if got := TraceID(ctx); got == "" || got != SpanTraceID(span) {
		t.Fatalf("TraceID=%q SpanTraceID=%q", got, SpanTraceID(span))
	}
	End(ctx, span)
}
