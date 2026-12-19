// Package provider defines the model-call abstraction and normalized wire types.
package provider

import (
	"context"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// Provider is the LLM adapter contract.
type Provider interface {
	Name() string
	Capabilities() Capabilities

	// Chat is a non-streaming call. ChatStream emits deltas through yield and
	// returns the final aggregated response.
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
	ChatStream(ctx context.Context, req ChatRequest, yield func(StreamEvent) error) (ChatResponse, error)
}

// Capabilities describes what an adapter supports.
type Capabilities struct {
	Streaming         bool
	ToolCalls         bool
	ParallelToolCalls bool
	StrictJSONSchema  bool
	UsageInStream     bool
	MaxContextTokens  int
}

// ChatRequest is a normalized model request.
type ChatRequest struct {
	Model             string
	Messages          []domain.Message
	Tools             []domain.ToolSpec
	ToolChoice        string // "auto" | "none" | "required"
	Temperature       *float64
	MaxOutputTokens   int
	StopSequences     []string
	ParallelToolCalls *bool
	Metadata          map[string]string
}

// ChatResponse is a normalized model response.
type ChatResponse struct {
	Message           domain.Message
	ToolCalls         []domain.ToolCall
	FinishReason      domain.FinishReason
	Usage             domain.Usage
	ProviderRequestID string
}

// StreamEventType is the kind of a streaming delta.
type StreamEventType string

const (
	StreamTextDelta     StreamEventType = "text_delta"
	StreamToolCallDelta StreamEventType = "tool_call_delta"
	StreamUsage         StreamEventType = "usage"
	StreamDone          StreamEventType = "done"
)

// StreamEvent is one streaming delta.
type StreamEvent struct {
	Type          StreamEventType
	TextDelta     string
	ToolCallDelta *ToolCallDelta
	Usage         *domain.Usage
}

// ToolCallDelta is one fragment of a streamed tool call. Fragments are
// assembled by Index.
type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// ErrorKind is the normalized provider failure class.
type ErrorKind string

const (
	ErrAuth        ErrorKind = "auth"
	ErrRateLimit   ErrorKind = "rate_limit"
	ErrServer      ErrorKind = "server"
	ErrTimeout     ErrorKind = "timeout"
	ErrBadRequest  ErrorKind = "bad_request"
	ErrContext     ErrorKind = "context_length"
	ErrUnavailable ErrorKind = "unavailable"
)

// Error is a normalized provider error. Message must already be redacted.
type Error struct {
	Kind       ErrorKind
	StatusCode int
	RetryAfter time.Duration
	RequestID  string
	Message    string
	Err        error
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Kind)
}

// Unwrap exposes the underlying error.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
