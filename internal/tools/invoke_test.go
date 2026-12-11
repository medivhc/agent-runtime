package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func mustRegister(t *testing.T, r *Registry, tool Tool) {
	t.Helper()
	if err := r.Register(tool); err != nil {
		t.Fatalf("Register(%s): %v", tool.Spec().Name, err)
	}
}

func TestInvokeUnknownTool(t *testing.T) {
	r := newTestRegistry(t)
	res := r.Invoke(context.Background(), Call{Name: "missing"}, InvokeOptions{})
	if !res.IsError || ResultOutcome(res) != OutcomeError {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Content, "unknown_tool") {
		t.Fatalf("content = %q", res.Content)
	}
}

func TestInvokeArgumentLimits(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, objectTool("echo", `{"type":"object"}`))

	res := r.Invoke(context.Background(), Call{
		Name:      "echo",
		Arguments: json.RawMessage(`{"x":"` + strings.Repeat("a", 100) + `"}`),
	}, InvokeOptions{MaxArgBytes: 20})
	if !res.IsError || !strings.Contains(res.Content, "arguments_too_large") {
		t.Fatalf("oversized args result = %+v", res)
	}

	res = r.Invoke(context.Background(), Call{Name: "echo", Arguments: json.RawMessage(`{"x":`)}, InvokeOptions{})
	if !res.IsError || !strings.Contains(res.Content, "invalid_arguments_json") {
		t.Fatalf("invalid json result = %+v", res)
	}
}

func TestInvokeSchemaValidation(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, objectTool("needs_path", `{
		"type":"object","properties":{"path":{"type":"string"}},
		"required":["path"],"additionalProperties":false
	}`))

	res := r.Invoke(context.Background(), Call{Name: "needs_path", Arguments: json.RawMessage(`{}`)}, InvokeOptions{})
	if !res.IsError || !strings.Contains(res.Content, "invalid_arguments") {
		t.Fatalf("schema result = %+v", res)
	}

	res = r.Invoke(context.Background(), Call{Name: "needs_path", Arguments: json.RawMessage(`{"path":"a"}`)}, InvokeOptions{})
	if res.IsError || res.Content != "ok" || ResultOutcome(res) != OutcomeOK {
		t.Fatalf("valid result = %+v", res)
	}
}

func TestInvokeEmptyArgumentsForNoArgTool(t *testing.T) {
	r := newTestRegistry(t)
	var seen json.RawMessage
	mustRegister(t, r, fakeTool{
		spec: domainSpec("ping", `{"type":"object"}`),
		call: func(_ context.Context, call Call) (Result, error) {
			seen = append(json.RawMessage(nil), call.Arguments...)
			return Result{Content: "pong"}, nil
		},
	})

	res := r.Invoke(context.Background(), Call{Name: "ping"}, InvokeOptions{})
	if res.IsError || res.Content != "pong" {
		t.Fatalf("result = %+v", res)
	}
	if string(seen) != "{}" {
		t.Fatalf("normalized arguments = %q, want {}", seen)
	}
}

func TestInvokeRecoversPanic(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("boom", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			panic("kaboom")
		},
	})

	res := r.Invoke(context.Background(), Call{Name: "boom"}, InvokeOptions{})
	if !res.IsError || !strings.Contains(res.Content, "tool_panic") || !strings.Contains(res.Content, "kaboom") {
		t.Fatalf("panic result = %+v", res)
	}
	// The registry must remain usable after a panic.
	if _, ok := r.Lookup("boom"); !ok {
		t.Fatal("tool lost after panic")
	}
}

func TestInvokeToolErrorAndDenial(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("fails", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, errors.New("disk on fire")
		},
	})
	mustRegister(t, r, fakeTool{
		spec: domainSpec("denied", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, &DeniedError{Reason: "outside workspace"}
		},
	})

	res := r.Invoke(context.Background(), Call{Name: "fails"}, InvokeOptions{})
	if !res.IsError || !strings.Contains(res.Content, "disk on fire") || ResultOutcome(res) != OutcomeError {
		t.Fatalf("error result = %+v", res)
	}

	res = r.Invoke(context.Background(), Call{Name: "denied"}, InvokeOptions{})
	if !res.IsError || res.Meta["error_code"] != "denied" || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("denied result = %+v", res)
	}
}

func TestInvokeTimeout(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("slow", `{"type":"object"}`),
		call: func(ctx context.Context, call Call) (Result, error) {
			<-ctx.Done()
			return Result{}, ctx.Err()
		},
	})

	start := time.Now()
	res := r.Invoke(context.Background(), Call{Name: "slow"}, InvokeOptions{Timeout: 20 * time.Millisecond})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
	if !res.IsError || res.Meta["timeout"] != "true" || res.Meta["error_code"] != "timeout" {
		t.Fatalf("timeout result = %+v", res)
	}
}

func TestInvokeCanceledContext(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("cancelled", `{"type":"object"}`),
		call: func(ctx context.Context, call Call) (Result, error) {
			return Result{}, ctx.Err()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := r.Invoke(ctx, Call{Name: "cancelled"}, InvokeOptions{})
	if !res.IsError || ResultOutcome(res) != OutcomeCancelled || res.Meta["error_code"] != "cancelled" {
		t.Fatalf("cancelled result = %+v", res)
	}
}

type replaceRedactor struct {
	old, new string
}

func (r replaceRedactor) Redact(in []byte) []byte {
	return []byte(strings.ReplaceAll(string(in), r.old, r.new))
}

func TestInvokeRedactsResults(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("leaky", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{Content: "token=secret123", Meta: map[string]string{"note": "token=secret123"}}, nil
		},
	})

	res := r.Invoke(context.Background(), Call{Name: "leaky"}, InvokeOptions{})
	if strings.Contains(res.Content, "secret123") {
		t.Fatalf("default redactor leaked content: %q", res.Content)
	}
	if strings.Contains(res.Meta["note"], "secret123") {
		t.Fatalf("default redactor leaked meta: %q", res.Meta["note"])
	}

	res = r.Invoke(context.Background(), Call{Name: "leaky"}, InvokeOptions{Redactor: replaceRedactor{old: "secret", new: "[x]"}})
	if strings.Contains(res.Content, "secret") || !strings.Contains(res.Content, "token=[x]123") {
		t.Fatalf("custom redactor content = %q", res.Content)
	}
}

func TestInvokeRedactsErrors(t *testing.T) {
	r := newTestRegistry(t)
	mustRegister(t, r, fakeTool{
		spec: domainSpec("bad", `{"type":"object"}`),
		call: func(context.Context, Call) (Result, error) {
			return Result{}, errors.New("auth failed for sk-abcdef123456")
		},
	})
	res := r.Invoke(context.Background(), Call{Name: "bad"}, InvokeOptions{})
	if strings.Contains(res.Content, "sk-abcdef123456") {
		t.Fatalf("error leaked secret: %q", res.Content)
	}
}
