package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// TestContractResultOutcome pins how a Result maps to the audit outcome enum.
func TestContractResultOutcome(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		want string
	}{
		{name: "default ok", res: Result{}, want: OutcomeOK},
		{name: "is error", res: Result{IsError: true}, want: OutcomeError},
		{name: "explicit meta wins", res: Result{IsError: true, Meta: map[string]string{MetaOutcome: OutcomeCancelled}}, want: OutcomeCancelled},
		{name: "denied meta", res: Result{Meta: map[string]string{MetaOutcome: OutcomeDenied}}, want: OutcomeDenied},
		{name: "empty meta falls back", res: Result{Meta: map[string]string{MetaOutcome: ""}}, want: OutcomeOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResultOutcome(tc.res); got != tc.want {
				t.Fatalf("ResultOutcome(%+v) = %q, want %q", tc.res, got, tc.want)
			}
		})
	}
}

// TestContractDeniedError pins the sentinel matching and message shape.
func TestContractDeniedError(t *testing.T) {
	var nilErr *DeniedError
	if got := nilErr.Error(); got != ErrDenied.Error() {
		t.Fatalf("nil DeniedError() = %q, want %q", got, ErrDenied.Error())
	}
	if !errors.Is(nilErr, ErrDenied) {
		t.Fatal("nil DeniedError must unwrap to ErrDenied")
	}
	if !errors.Is(&DeniedError{}, ErrDenied) {
		t.Fatal("empty DeniedError must unwrap to ErrDenied")
	}
	withReason := &DeniedError{Reason: "outside workspace"}
	if !strings.Contains(withReason.Error(), "outside workspace") || !errors.Is(withReason, ErrDenied) {
		t.Fatalf("reasoned error = %q", withReason.Error())
	}
}

// TestContractPanicError pins the recovered-panic formatting.
func TestContractPanicError(t *testing.T) {
	err := &PanicError{Value: "kaboom"}
	if got := err.Error(); !strings.Contains(got, "tool panic") || !strings.Contains(got, "kaboom") {
		t.Fatalf("PanicError() = %q", got)
	}
}

// TestContractInvokeNilContext ensures a nil context is treated as Background
// and does not panic.
func TestContractInvokeNilContext(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, objectTool("echo", `{"type":"object"}`))
	res := r.Invoke(nil, Call{Name: "echo"}, InvokeOptions{})
	if res.IsError || ResultOutcome(res) != OutcomeOK {
		t.Fatalf("result = %+v", res)
	}
}

// TestContractInvokePreservesExplicitOutcome ensures a tool-provided outcome is
// not overwritten by the IsError default.
func TestContractInvokePreservesExplicitOutcome(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("partial", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: "partial output", IsError: true, Meta: map[string]string{MetaOutcome: OutcomeCancelled}}, nil
		},
	})
	res := r.Invoke(context.Background(), Call{Name: "partial"}, InvokeOptions{})
	if res.Meta[MetaOutcome] != OutcomeCancelled {
		t.Fatalf("outcome = %q, want cancelled", res.Meta[MetaOutcome])
	}
	if ResultOutcome(res) != OutcomeCancelled {
		t.Fatalf("ResultOutcome = %q", ResultOutcome(res))
	}
}

// TestContractInvokeStructuredRedaction ensures Structured payloads pass through
// the same redactor as Content.
func TestContractInvokeStructuredRedaction(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("structured", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{
				Content:    "ok",
				Structured: json.RawMessage(`token=secret123`),
				Meta:       map[string]string{"note": "token=secret123"},
			}, nil
		},
	})
	res := r.Invoke(context.Background(), Call{Name: "structured"}, InvokeOptions{})
	if strings.Contains(string(res.Structured), "secret123") {
		t.Fatalf("structured leaked secret: %s", res.Structured)
	}
	if strings.Contains(res.Meta["note"], "secret123") {
		t.Fatalf("meta leaked secret: %q", res.Meta["note"])
	}
}

// TestContractInvokeResultLimitBoundary pins the exact-limit vs over-limit
// behavior, including the truncation metadata.
func TestContractInvokeResultLimitBoundary(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("dumpy", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: strings.Repeat("a", 40)}, nil
		},
	})

	atLimit := r.Invoke(context.Background(), Call{Name: "dumpy"}, InvokeOptions{MaxResultBytes: 40})
	if atLimit.Truncated || atLimit.Content != strings.Repeat("a", 40) {
		t.Fatalf("exact-limit result = truncated=%v len=%d", atLimit.Truncated, len(atLimit.Content))
	}

	over := r.Invoke(context.Background(), Call{Name: "dumpy"}, InvokeOptions{MaxResultBytes: 10})
	if !over.Truncated {
		t.Fatal("over-limit result must be truncated")
	}
	if len(over.Content) > 10 {
		t.Fatalf("truncated content len = %d, want <= 10", len(over.Content))
	}
	if over.Meta["truncated"] != "true" || over.Meta["size"] != "40" || over.Meta["sha256"] == "" {
		t.Fatalf("truncation meta = %+v", over.Meta)
	}
}

// TestContractInvokeErrorResultShape pins the model-facing error JSON.
func TestContractInvokeErrorResultShape(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("fails", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, errors.New("disk on fire")
		},
	})
	res := r.Invoke(context.Background(), Call{Name: "fails"}, InvokeOptions{})
	if !res.IsError || res.Meta["error_code"] != "tool_error" || res.Meta[MetaOutcome] != OutcomeError {
		t.Fatalf("result = %+v", res)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(res.Content), &payload); err != nil {
		t.Fatalf("error content is not JSON: %q (%v)", res.Content, err)
	}
	if payload["error"] != "tool_error" || !strings.Contains(payload["message"], "disk on fire") {
		t.Fatalf("payload = %+v", payload)
	}
}

// TestContractInvokeDeadlineExceededWithoutTimeoutOption ensures a caller-owned
// deadline is classified as timeout, not generic error.
func TestContractInvokeDeadlineExceededWithoutTimeoutOption(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("blocked", `{"type":"object"}`),
		call: func(ctx context.Context, _ Call) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	res := r.Invoke(ctx, Call{Name: "blocked"}, InvokeOptions{})
	if res.Meta["error_code"] != "timeout" || res.Meta["timeout"] != "true" {
		t.Fatalf("deadline result = %+v", res)
	}
}

// TestContractRegisterEmptyParametersDefaults ensures a nil schema becomes a
// permissive object schema in the advertised spec.
func TestContractRegisterEmptyParametersDefaults(t *testing.T) {
	r := newTestRegistry(t)
	tool := fakeTool{spec: domain.ToolSpec{Name: "noargs", Description: "no args"}}
	if err := r.Register(tool); err != nil {
		t.Fatalf("Register: %v", err)
	}
	specs := r.Specs(nil)
	if len(specs) != 1 {
		t.Fatalf("specs = %+v", specs)
	}
	if string(specs[0].Parameters) != `{"type":"object"}` {
		t.Fatalf("parameters = %s, want permissive object", specs[0].Parameters)
	}
	if res := r.Invoke(context.Background(), Call{Name: "noargs"}, InvokeOptions{}); res.IsError {
		t.Fatalf("invoke without arguments = %+v", res)
	}
}

// TestContractTruncateUTF8 ensures multibyte runes are never split.
func TestContractTruncateUTF8(t *testing.T) {
	// "河" is 3 bytes; cutting at 4 must yield one full rune, not 3+1.
	if got := truncateUTF8("河流", 4); got != "河" {
		t.Fatalf("truncateUTF8 = %q (%d bytes), want 河", got, len(got))
	}
	if got := truncateUTF8("abc", 0); got != "" {
		t.Fatalf("zero limit = %q", got)
	}
	if got := truncateUTF8("abc", 10); got != "abc" {
		t.Fatalf("under limit = %q", got)
	}
}

// TestContractInvokeTimeoutOption pins the registry-enforced timeout path:
// InvokeOptions.Timeout bounds the tool execution, returns promptly and maps
// the deadline to a model-recoverable timeout result.
func TestContractInvokeTimeoutOption(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("slow", `{"type":"object"}`),
		call: func(ctx context.Context, _ Call) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		},
	})

	start := time.Now()
	res := r.Invoke(context.Background(), Call{Name: "slow"}, InvokeOptions{Timeout: 25 * time.Millisecond})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout option not enforced, elapsed = %v", elapsed)
	}
	if !res.IsError || ResultOutcome(res) != OutcomeError {
		t.Fatalf("result = %+v", res)
	}
	if res.Meta["error_code"] != "timeout" || res.Meta["timeout"] != "true" {
		t.Fatalf("timeout meta = %+v", res.Meta)
	}
}

// TestContractInvokePanicRecovered pins that a panicking tool cannot escape
// Invoke: the panic is recovered and surfaced as a tool_panic error result.
func TestContractInvokePanicRecovered(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("explode", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			panic("kaboom")
		},
	})

	res := r.Invoke(context.Background(), Call{Name: "explode"}, InvokeOptions{})
	if !res.IsError || ResultOutcome(res) != OutcomeError {
		t.Fatalf("result = %+v", res)
	}
	if res.Meta["error_code"] != "tool_panic" {
		t.Fatalf("error_code = %q, want tool_panic", res.Meta["error_code"])
	}
	if !strings.Contains(res.Content, "kaboom") {
		t.Fatalf("content = %q, want panic value", res.Content)
	}
}

// TestContractInvokeUnknownTool pins the registry-miss contract: an unknown
// tool is an error result, never a panic or a silent success.
func TestContractInvokeUnknownTool(t *testing.T) {
	r := newTestRegistry(t)
	res := r.Invoke(context.Background(), Call{Name: "missing"}, InvokeOptions{})
	if !res.IsError || ResultOutcome(res) != OutcomeError {
		t.Fatalf("result = %+v", res)
	}
	if res.Meta["error_code"] != "unknown_tool" {
		t.Fatalf("error_code = %q, want unknown_tool", res.Meta["error_code"])
	}
}
