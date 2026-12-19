// Package tracing wires the fleet-wide tracekit library into agent-runtime.
//
// It is a thin, nil-safe facade: before Init (or when tracing is disabled)
// every helper is a no-op, so call sites need no guard clauses. Init installs
// the process-wide tracer and a process root span; events are copied into
// tracekit's ring buffer and drained by a background goroutine into NDJSON
// segments, never blocking the caller.
package tracing

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"medivhc/tracekit"
)

// Defaults for the runtime trace sink. Segment files are written to Dir as
// tracekit-<start>-<seq>.ndjson.
const (
	DefaultDir      = "./out"
	DefaultCapacity = 65536
)

// RootSpanName names the process root span created by Init. Every top-level
// span and every event emitted without a context span is attached to it, so
// process.*, session.*, engine.* and API work share one trace id per process.
const RootSpanName = "agent-runtime"

// Config controls the process tracer. Use FromEnv to build it from
// AGENT_TRACE* environment variables.
type Config struct {
	Enabled       bool
	Dir           string
	MinLevel      Level
	Capacity      int
	SegmentBytes  int64
	FlushInterval time.Duration
}

// DefaultConfig returns the built-in trace configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:  true,
		Dir:      DefaultDir,
		MinLevel: LevelInfo,
		Capacity: DefaultCapacity,
	}
}

// FromEnv overlays environment variables on DefaultConfig:
//
//	AGENT_TRACE=off|false|0      disable tracing
//	AGENT_TRACE_DIR=<dir>        NDJSON segment directory (default ./out)
//	AGENT_TRACE_LEVEL=<level>    trace|debug|info|warn|error|fatal
//	AGENT_TRACE_CAPACITY=<n>     ring capacity (rounded up to a power of two)
func FromEnv() Config {
	cfg := DefaultConfig()
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGENT_TRACE"))) {
	case "off", "false", "0", "no":
		cfg.Enabled = false
	}
	if dir := strings.TrimSpace(os.Getenv("AGENT_TRACE_DIR")); dir != "" {
		cfg.Dir = dir
	}
	if lvl := strings.TrimSpace(os.Getenv("AGENT_TRACE_LEVEL")); lvl != "" {
		if parsed, ok := tracekit.ParseLevel(strings.ToLower(lvl)); ok {
			cfg.MinLevel = parsed
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENT_TRACE_CAPACITY")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.Capacity = n
		}
	}
	return cfg
}

// active tracks whether this package installed a tracer. tracekit keeps its
// default pointer after Close, so the guards below use this flag rather than
// Default() != nil.
var active atomic.Bool

// rootSpan is the process root span installed by Init while tracing is active.
// It is stored as a pointer because Span is a value type; nil means inactive.
var rootSpan atomic.Pointer[Span]

// spanContextKey stores the facade's span in context.Context. The facade owns
// span propagation so top-level spans can be parented to the process root even
// when the caller's context carries no trace span, without dropping the
// caller's request values or cancellation.
type spanContextKey struct{}

func contextWithSpan(ctx context.Context, span Span) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, spanContextKey{}, span)
}

func spanFromContext(ctx context.Context) (Span, bool) {
	if ctx == nil {
		return Span{}, false
	}
	if span, ok := ctx.Value(spanContextKey{}).(Span); ok && !span.IsZero() {
		return span, true
	}
	if span, ok := tracekit.SpanFromContext(ctx); ok && !span.IsZero() {
		return span, true
	}
	return Span{}, false
}

func processRoot() (Span, bool) {
	if !active.Load() {
		return Span{}, false
	}
	root := rootSpan.Load()
	if root == nil || root.IsZero() {
		return Span{}, false
	}
	return *root, true
}

// Init installs the process tracer and its root span. A disabled config closes
// any previous tracer and leaves the helpers as no-ops. Non-empty Dir enables
// NDJSON persistence.
func Init(cfg Config) error {
	// Close a previous tracer so re-initialization cannot leak its background
	// writer. Close is nil-safe.
	active.Store(false)
	rootSpan.Store(nil)
	_ = tracekit.Close()
	if !cfg.Enabled {
		return nil
	}
	dir := strings.TrimSpace(cfg.Dir)
	if dir == "" {
		dir = DefaultDir
	}
	capacity := cfg.Capacity
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	if _, err := tracekit.Init(tracekit.Config{
		Capacity:      capacity,
		Dir:           dir,
		SegmentBytes:  cfg.SegmentBytes,
		FlushInterval: cfg.FlushInterval,
		MinLevel:      cfg.MinLevel,
	}); err != nil {
		return fmt.Errorf("tracing: init %s: %w", dir, err)
	}
	t := tracekit.Default()
	if t == nil {
		_ = tracekit.Close()
		return fmt.Errorf("tracing: init %s: tracer unavailable", dir)
	}
	root := t.StartSpan(tracekit.Span{}, RootSpanName)
	rootSpan.Store(&root)
	active.Store(true)
	return nil
}

// Enabled reports whether a process tracer is installed.
func Enabled() bool { return active.Load() }

// Flush drains the ring and flushes the current NDJSON segment. It is a no-op
// when no tracer is installed (including after Close), so callers may always
// defer it.
func Flush() error {
	if !active.Load() {
		return nil
	}
	return tracekit.Flush()
}

// Close stops the writer and flushes pending events. It is idempotent.
func Close() error {
	if !active.Load() {
		return nil
	}
	if root, ok := processRoot(); ok {
		End(context.Background(), root)
	}
	active.Store(false)
	rootSpan.Store(nil)
	return tracekit.Close()
}

// Span is an alias for tracekit.Span, so call sites do not need to import the
// underlying library.
type Span = tracekit.Span

// Field is an alias for tracekit.Field.
type Field = tracekit.Field

// Level is an alias for tracekit.Level.
type Level = tracekit.Level

// Levels mirror tracekit's severity scale.
const (
	LevelTrace = tracekit.LevelTrace
	LevelDebug = tracekit.LevelDebug
	LevelInfo  = tracekit.LevelInfo
	LevelWarn  = tracekit.LevelWarn
	LevelError = tracekit.LevelError
	LevelFatal = tracekit.LevelFatal
)

// Str builds a string field.
func Str(key, value string) Field { return tracekit.Str(key, value) }

// Int builds an integer field.
func Int(key string, value int64) Field { return tracekit.Int(key, value) }

// Bool builds a boolean field.
func Bool(key string, value bool) Field { return tracekit.Bool(key, value) }

// Dur builds a duration field, encoded as integer nanoseconds.
func Dur(key string, value time.Duration) Field { return tracekit.Dur(key, value) }

// Err builds a bounded "error" field. Error strings can be long and tracekit
// keeps only 256 bytes of KV payload per event, so truncate aggressively.
func Err(err error) Field {
	if err == nil {
		return tracekit.Str("error", "")
	}
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160]
	}
	return tracekit.Str("error", msg)
}

// Start begins a child span. When ctx carries no span, the new span is a child
// of the process root span so its trace id matches process.start/process.stop
// and all other top-level work in the process. It returns a context carrying
// the new span plus the span itself.
func Start(ctx context.Context, name string) (context.Context, Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !active.Load() {
		return ctx, Span{}
	}
	t := tracekit.Default()
	if t == nil {
		return ctx, Span{}
	}
	parent, _ := spanFromContext(ctx)
	if parent.IsZero() {
		if root, ok := processRoot(); ok {
			parent = root
		}
	}
	span := t.NewSpan(parent)
	t.EmitSpan(span, LevelInfo, "span.start", Str("name", name))
	return contextWithSpan(ctx, span), span
}

// End emits span.end with the elapsed duration and any extra fields.
func End(ctx context.Context, span Span, fields ...Field) {
	if span.IsZero() || !active.Load() {
		return
	}
	t := tracekit.Default()
	if t == nil {
		return
	}
	kv := make([]Field, 0, len(fields)+1)
	kv = append(kv, tracekit.Dur("dur", time.Duration(time.Now().UnixNano()-span.StartNS)))
	kv = append(kv, fields...)
	t.EmitSpan(span, LevelInfo, "span.end", kv...)
}

// Event emits an event attached to the span carried by ctx. When ctx has no
// span, the event is attached to the process root span instead of starting a
// throwaway trace, matching tracekitx's EmitRoot fallback.
func Event(ctx context.Context, level Level, name string, fields ...Field) {
	if !active.Load() {
		return
	}
	t := tracekit.Default()
	if t == nil {
		return
	}
	if span, ok := spanFromContext(ctx); ok {
		t.EmitSpan(span, level, name, fields...)
		return
	}
	if root, ok := processRoot(); ok {
		t.EmitSpan(root, level, name, fields...)
		return
	}
	span := t.NewSpan(Span{})
	t.EmitSpan(span, level, name, fields...)
}

// TraceID returns the hex trace id carried by ctx, or "" when none is present.
func TraceID(ctx context.Context) string {
	span, ok := spanFromContext(ctx)
	if !ok {
		return ""
	}
	return fmt.Sprintf("0x%x", span.TraceID)
}

// SpanTraceID returns the hex trace id of a span.
func SpanTraceID(span Span) string {
	if span.IsZero() {
		return ""
	}
	return fmt.Sprintf("0x%x", span.TraceID)
}
