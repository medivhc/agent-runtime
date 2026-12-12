package provider

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// TestContractError covers the normalized provider error value contract:
// nil receiver, message precedence, kind fallback, Unwrap and errors.As.
func TestContractError(t *testing.T) {
	var nilErr *Error
	if got := nilErr.Error(); got != "<nil>" {
		t.Fatalf("nil Error() = %q, want <nil>", got)
	}
	if err := nilErr.Unwrap(); err != nil {
		t.Fatalf("nil Unwrap() = %v, want nil", err)
	}

	underlying := errors.New("dial tcp: connection refused")
	cases := []struct {
		name string
		err  *Error
		want string
	}{
		{name: "message wins", err: &Error{Kind: ErrAuth, Message: "bad key", Err: underlying}, want: "bad key"},
		{name: "underlying fallback", err: &Error{Kind: ErrUnavailable, Err: underlying}, want: "dial tcp: connection refused"},
		{name: "kind fallback", err: &Error{Kind: ErrServer}, want: "server"},
		{name: "zero kind", err: &Error{}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}

	wrapped := &Error{Kind: ErrRateLimit, Message: "slow down", Err: underlying}
	if !errors.Is(wrapped, underlying) {
		t.Fatal("errors.Is must see the wrapped cause")
	}
	var target *Error
	if !errors.As(error(wrapped), &target) {
		t.Fatal("errors.As must match *provider.Error")
	}
	if target.Kind != ErrRateLimit || target.Message != "slow down" {
		t.Fatalf("target = %+v", target)
	}
}

// TestContractErrorKinds pins the public error-kind vocabulary used by callers
// to decide retry/credential/context behavior.
func TestContractErrorKinds(t *testing.T) {
	want := map[ErrorKind]string{
		ErrAuth:        "auth",
		ErrRateLimit:   "rate_limit",
		ErrServer:      "server",
		ErrTimeout:     "timeout",
		ErrBadRequest:  "bad_request",
		ErrContext:     "context_length",
		ErrUnavailable: "unavailable",
	}
	if len(want) == 0 {
		t.Fatal("empty kind table")
	}
	for kind, suffix := range want {
		if string(kind) != suffix {
			t.Fatalf("kind %q string = %q, want %q", kind, string(kind), suffix)
		}
	}
}

// TestContractStreamEventTypes pins the delta vocabulary and ensures a
// ToolCallDelta can carry index/id/name/arguments independently.
func TestContractStreamEventTypes(t *testing.T) {
	types := []StreamEventType{StreamTextDelta, StreamToolCallDelta, StreamUsage, StreamDone}
	want := []string{"text_delta", "tool_call_delta", "usage", "done"}
	for i := range types {
		if string(types[i]) != want[i] {
			t.Fatalf("type[%d] = %q, want %q", i, types[i], want[i])
		}
	}
	d := ToolCallDelta{Index: 2, ID: "call_2", Name: "read_file", Arguments: `{"path":"a"}`}
	if d.Index != 2 || d.ID != "call_2" || d.Name != "read_file" || d.Arguments != `{"path":"a"}` {
		t.Fatalf("delta round trip = %+v", d)
	}
}

// TestContractCapabilitiesIsValueSemantics ensures Capabilities is a plain
// value callers can compare without hidden state.
func TestContractCapabilitiesIsValueSemantics(t *testing.T) {
	c := Capabilities{Streaming: true, ToolCalls: true, MaxContextTokens: 128000}
	cp := c
	cp.Streaming = false
	if !c.Streaming || cp.Streaming {
		t.Fatal("Capabilities must have value semantics")
	}
}

// TestContractChatRequestZeroValue ensures an empty request is structurally
// valid for adapters (validation belongs to the provider, not the type).
func TestContractChatRequestZeroValue(t *testing.T) {
	var req ChatRequest
	if req.Model != "" || req.Messages != nil || req.Tools != nil {
		t.Fatalf("zero ChatRequest = %+v", req)
	}
	var resp ChatResponse
	if resp.FinishReason != "" || resp.Usage != (domain.Usage{}) {
		t.Fatalf("zero ChatResponse = %+v", resp)
	}
}

// TestContractErrorKeepsDiagnostics pins that wrapping and unwrapping a
// provider error does not lose the retry/credential diagnostics callers use to
// classify a failure: kind, status code, retry hint and request id all survive
// fmt.Errorf("%w") and errors.As.
func TestContractErrorKeepsDiagnostics(t *testing.T) {
	cause := errors.New("upstream reset")
	base := &Error{
		Kind:       ErrRateLimit,
		StatusCode: 429,
		RetryAfter: 3 * time.Second,
		RequestID:  "req_abc",
		Message:    "slow down",
		Err:        cause,
	}
	wrapped := fmt.Errorf("provider call: %w", base)

	var got *Error
	if !errors.As(wrapped, &got) {
		t.Fatalf("errors.As failed for %v", wrapped)
	}
	if got != base {
		t.Fatalf("errors.As returned %p, want %p", got, base)
	}
	if got.Kind != ErrRateLimit || got.StatusCode != 429 ||
		got.RetryAfter != 3*time.Second || got.RequestID != "req_abc" {
		t.Fatalf("diagnostics = %+v", got)
	}
	if !errors.Is(wrapped, cause) {
		t.Fatal("wrapped error must still expose the provider cause")
	}
	if got.Error() != "slow down" {
		t.Fatalf("Error() = %q, want the redacted message", got.Error())
	}
}
