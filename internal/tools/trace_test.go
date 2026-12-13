package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

type traceEvent struct {
	Level string         `json:"level"`
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func readTraceFile(t *testing.T, dir string) []traceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []traceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev traceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode: %v (%q)", err, line)
			}
			out = append(out, ev)
		}
		_ = f.Close()
	}
	return out
}

func traceEventByName(events []traceEvent, name string) (traceEvent, bool) {
	for _, ev := range events {
		if ev.Event == name {
			return ev, true
		}
	}
	return traceEvent{}, false
}

func TestInvokeEmitsTraceEvents(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	var handlerTrace string
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("echo", `{"type":"object"}`),
		call: func(ctx context.Context, call Call) (Result, error) {
			handlerTrace = tracing.TraceID(ctx)
			return Result{Content: "ok"}, nil
		},
	})
	mustRegister(t, r, fakeTool{
		spec: domainSpec("deny", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, &DeniedError{Reason: "outside workspace"}
		},
	})

	ctx, span := tracing.Start(context.Background(), "test.parent")
	defer tracing.End(ctx, span)
	wantTrace := tracing.SpanTraceID(span)

	res := r.Invoke(ctx, Call{ID: "call_ok", Name: "echo", Arguments: json.RawMessage(`{}`)}, InvokeOptions{})
	if res.IsError {
		t.Fatalf("echo: %+v", res)
	}
	res = r.Invoke(ctx, Call{ID: "call_denied", Name: "deny", Arguments: json.RawMessage(`{}`)}, InvokeOptions{})
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("deny: %+v", res)
	}

	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readTraceFile(t, dir)

	if handlerTrace == "" || handlerTrace != wantTrace {
		t.Fatalf("tool handler trace = %q, want %q", handlerTrace, wantTrace)
	}

	for _, name := range []string{"tool.call", "tool.result", "tool.denied"} {
		ev, ok := traceEventByName(events, name)
		if !ok {
			t.Fatalf("missing event %q in %+v", name, events)
		}
		if ev.Trace != wantTrace {
			t.Fatalf("%s trace = %q, want %q", name, ev.Trace, wantTrace)
		}
	}

	result, _ := traceEventByName(events, "tool.result")
	if result.KV["tool"] != "echo" || result.KV["outcome"] != OutcomeOK {
		t.Fatalf("tool.result kv = %+v", result.KV)
	}
	denied, _ := traceEventByName(events, "tool.denied")
	if denied.KV["outcome"] != OutcomeDenied || denied.KV["call"] != "call_denied" {
		t.Fatalf("tool.denied kv = %+v", denied.KV)
	}
}

func TestInvokeFailureOutcomesEmitTrace(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("fail", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, errors.New("execution failed")
		},
	})
	mustRegister(t, r, fakeTool{
		spec: domainSpec("cancel", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{
				Content: "cancelled",
				IsError: true,
				Meta:    map[string]string{MetaOutcome: OutcomeCancelled, MetaErrorCode: "cancelled"},
			}, nil
		},
	})

	ctx, span := tracing.Start(context.Background(), "test.tool.failures")
	wantTrace := tracing.SpanTraceID(span)
	res := r.Invoke(ctx, Call{ID: "call_fail", Name: "fail", Arguments: json.RawMessage(`{}`)}, InvokeOptions{})
	if ResultOutcome(res) != OutcomeError {
		t.Fatalf("fail outcome = %q, want %q", ResultOutcome(res), OutcomeError)
	}
	res = r.Invoke(ctx, Call{ID: "call_cancel", Name: "cancel", Arguments: json.RawMessage(`{}`)}, InvokeOptions{})
	if ResultOutcome(res) != OutcomeCancelled {
		t.Fatalf("cancel outcome = %q, want %q", ResultOutcome(res), OutcomeCancelled)
	}
	tracing.End(ctx, span)
	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readTraceFile(t, dir)

	for _, name := range []string{"tool.call", "tool.error", "tool.cancelled"} {
		ev, ok := traceEventByName(events, name)
		if !ok {
			t.Fatalf("missing event %q in %+v", name, events)
		}
		if ev.Trace != wantTrace {
			t.Fatalf("%s trace = %q, want %q", name, ev.Trace, wantTrace)
		}
	}
	if got, _ := traceEventByName(events, "tool.error"); got.KV["outcome"] != OutcomeError || got.Level != "error" {
		t.Fatalf("tool.error = %+v", got)
	}
	if got, _ := traceEventByName(events, "tool.cancelled"); got.KV["outcome"] != OutcomeCancelled || got.Level != "warn" {
		t.Fatalf("tool.cancelled = %+v", got)
	}
}

// TestInvokeMetricAndLimitEvents pins the metric/log fields added in P35:
// every result carries argument/result byte counts, and a call that hits an
// argument or result limit emits a dedicated warn-level tool.limit event.
func TestInvokeMetricAndLimitEvents(t *testing.T) {
	dir := t.TempDir()
	if err := tracing.Init(tracing.Config{Enabled: true, Dir: dir, MinLevel: tracing.LevelTrace, Capacity: 256}); err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	t.Cleanup(func() { _ = tracing.Close() })

	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("echo", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: "ok"}, nil
		},
	})
	mustRegister(t, r, fakeTool{
		spec: domainSpec("dumpy", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: strings.Repeat("a", 40)}, nil
		},
	})

	ctx := context.Background()
	args := json.RawMessage(`{"x":"abc"}`)
	if res := r.Invoke(ctx, Call{ID: "call_ok", Name: "echo", Arguments: args}, InvokeOptions{}); res.IsError {
		t.Fatalf("echo result = %+v", res)
	}
	if res := r.Invoke(ctx, Call{ID: "call_big", Name: "dumpy", Arguments: json.RawMessage(`{}`)}, InvokeOptions{MaxResultBytes: 10}); !res.Truncated {
		t.Fatalf("dumpy result = %+v, want truncated", res)
	}
	if res := r.Invoke(ctx, Call{ID: "call_args", Name: "echo", Arguments: args}, InvokeOptions{MaxArgBytes: 5}); res.Meta["error_code"] != "arguments_too_large" {
		t.Fatalf("oversized args result = %+v", res)
	}

	if err := tracing.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	events := readTraceFile(t, dir)

	var okResult, truncResult *traceEvent
	var resultLimit, argLimit *traceEvent
	for i := range events {
		ev := &events[i]
		switch ev.Event {
		case "tool.result":
			if ev.KV["call"] == "call_ok" {
				okResult = ev
			}
			if ev.KV["call"] == "call_big" {
				truncResult = ev
			}
		case "tool.limit":
			if ev.KV["call"] == "call_big" {
				resultLimit = ev
			}
			if ev.KV["call"] == "call_args" {
				argLimit = ev
			}
		}
	}

	if okResult == nil {
		t.Fatalf("missing tool.result for call_ok in %+v", events)
	}
	if got, _ := okResult.KV["arg_bytes"].(float64); got != float64(len(args)) {
		t.Fatalf("arg_bytes = %#v, want %d", okResult.KV["arg_bytes"], len(args))
	}
	if got, _ := okResult.KV["result_bytes"].(float64); got != 2 {
		t.Fatalf("result_bytes = %#v, want 2", okResult.KV["result_bytes"])
	}

	if truncResult == nil {
		t.Fatalf("missing tool.result for call_big in %+v", events)
	}
	if truncResult.KV["truncated"] != true {
		t.Fatalf("truncated = %#v, want true", truncResult.KV["truncated"])
	}

	if resultLimit == nil {
		t.Fatalf("missing result tool.limit in %+v", events)
	}
	if resultLimit.Level != "warn" || resultLimit.KV["kind"] != "result" {
		t.Fatalf("result tool.limit = %+v", resultLimit)
	}
	if got, _ := resultLimit.KV["bytes"].(float64); got != 40 {
		t.Fatalf("result limit bytes = %#v, want 40", resultLimit.KV["bytes"])
	}
	if got, _ := resultLimit.KV["limit"].(float64); got != 10 {
		t.Fatalf("result limit = %#v, want 10", resultLimit.KV["limit"])
	}

	if argLimit == nil {
		t.Fatalf("missing argument tool.limit in %+v", events)
	}
	if argLimit.Level != "warn" || argLimit.KV["kind"] != "arguments" {
		t.Fatalf("argument tool.limit = %+v", argLimit)
	}
	if got, _ := argLimit.KV["bytes"].(float64); got != float64(len(args)) {
		t.Fatalf("argument limit bytes = %#v, want %d", argLimit.KV["bytes"], len(args))
	}
	if got, _ := argLimit.KV["limit"].(float64); got != 5 {
		t.Fatalf("argument limit = %#v, want 5", argLimit.KV["limit"])
	}
}
