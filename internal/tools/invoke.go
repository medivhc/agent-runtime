package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// Default limits from DESIGN §4.4.
const (
	DefaultMaxArgBytes    = 64 << 10 // 64 KiB
	DefaultMaxResultBytes = 64 << 10 // 64 KiB
)

// Result outcome values mirror the audit outcome enum (DESIGN §4.7).
const (
	MetaOutcome      = "outcome"
	MetaErrorCode    = "error_code"
	OutcomeOK        = "ok"
	OutcomeDenied    = "denied"
	OutcomeError     = "error"
	OutcomeCancelled = "cancelled"
)

// InvokeOptions bounds one tool call. Zero values select the defaults.
type InvokeOptions struct {
	MaxArgBytes    int
	MaxResultBytes int
	Timeout        time.Duration
	Redactor       Redactor
}

// DeniedError marks a policy refusal (path escape, command not allowed, ...).
// It is distinct from an execution failure so callers can audit `denied`.
type DeniedError struct {
	Reason string
}

// Error implements error.
func (e *DeniedError) Error() string {
	if e == nil {
		return ErrDenied.Error()
	}
	if e.Reason == "" {
		return ErrDenied.Error()
	}
	return ErrDenied.Error() + ": " + e.Reason
}

// Unwrap allows errors.Is(err, ErrDenied).
func (e *DeniedError) Unwrap() error { return ErrDenied }

// ResultOutcome returns the normalized outcome of a tool result.
func ResultOutcome(res Result) string {
	if res.Meta != nil {
		if v := res.Meta[MetaOutcome]; v != "" {
			return v
		}
	}
	if res.IsError {
		return OutcomeError
	}
	return OutcomeOK
}

// Invoke validates arguments against the registered schema, executes the tool
// and normalizes every failure into a model-recoverable Result. It never
// panics: panics are recovered and returned as error results.
//
// Each call is traced as one span with a tool.result/tool.error/tool.denied
// event carrying the outcome and duration. The span is propagated through the
// context passed to Tool.Call, so nested tool work inherits the trace id.
func (r *Registry) Invoke(ctx context.Context, call Call, opts InvokeOptions) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := tracing.Start(ctx, "tool.invoke")
	start := time.Now()
	tracing.Event(ctx, tracing.LevelInfo, "tool.call",
		tracing.Str("tool", call.Name),
		tracing.Str("call", call.ID),
	)

	res := r.invoke(ctx, call, opts)
	outcome := ResultOutcome(res)
	level := tracing.LevelInfo
	event := "tool.result"
	switch outcome {
	case OutcomeDenied:
		level, event = tracing.LevelWarn, "tool.denied"
	case OutcomeError:
		level, event = tracing.LevelError, "tool.error"
	case OutcomeCancelled:
		level, event = tracing.LevelWarn, "tool.cancelled"
	}
	fields := []tracing.Field{
		tracing.Str("tool", call.Name),
		tracing.Str("call", call.ID),
		tracing.Str("outcome", outcome),
		tracing.Bool("is_error", res.IsError),
		tracing.Bool("truncated", res.Truncated),
		tracing.Int("arg_bytes", int64(len(call.Arguments))),
		tracing.Int("result_bytes", int64(len(res.Content))),
		tracing.Dur("dur", time.Since(start)),
	}
	if code := res.Meta["error_code"]; code != "" {
		fields = append(fields, tracing.Str("code", code))
	}
	tracing.Event(ctx, level, event, fields...)
	if kind, bytes, limit, limited := toolLimit(res, call, opts); limited {
		tracing.Event(ctx, tracing.LevelWarn, "tool.limit",
			tracing.Str("tool", call.Name),
			tracing.Str("call", call.ID),
			tracing.Str("kind", kind),
			tracing.Int("bytes", bytes),
			tracing.Int("limit", limit),
		)
	}
	tracing.End(ctx, span, fields...)
	return res
}

// resolveInvokeLimits applies the DESIGN defaults to the zero-value limits.
// Invoke and ToolLimit share it so the reported limit always equals the
// enforced one.
func resolveInvokeLimits(opts InvokeOptions) (maxArgs, maxResult int) {
	maxArgs = opts.MaxArgBytes
	if maxArgs <= 0 {
		maxArgs = DefaultMaxArgBytes
	}
	maxResult = opts.MaxResultBytes
	if maxResult <= 0 {
		maxResult = DefaultMaxResultBytes
	}
	return maxArgs, maxResult
}

// toolLimit reports whether one invocation hit an argument or result limit and,
// if so, the limit kind plus the original size and the effective limit.
func toolLimit(res Result, call Call, opts InvokeOptions) (kind string, bytes, limit int64, limited bool) {
	maxArgs, maxResult := resolveInvokeLimits(opts)
	switch {
	case res.Meta["error_code"] == "arguments_too_large":
		return "arguments", int64(len(call.Arguments)), int64(maxArgs), true
	case res.Truncated:
		size := int64(len(res.Content))
		if parsed, err := strconv.ParseInt(res.Meta["size"], 10, 64); err == nil {
			size = parsed
		}
		return "result", size, int64(maxResult), true
	default:
		return "", 0, 0, false
	}
}

func (r *Registry) invoke(ctx context.Context, call Call, opts InvokeOptions) Result {
	maxArgs, maxResult := resolveInvokeLimits(opts)

	tool, schema, ok := r.lookupWithSchema(call.Name)
	if !ok {
		return r.finish(errorResult("unknown_tool", fmt.Sprintf("tool %q is not registered", call.Name), OutcomeError, nil), call, opts, maxResult)
	}

	if len(call.Arguments) > maxArgs {
		return r.finish(errorResult(
			"arguments_too_large",
			fmt.Sprintf("arguments are %d bytes; limit is %d bytes", len(call.Arguments), maxArgs),
			OutcomeError,
			map[string]string{"bytes": strconv.Itoa(len(call.Arguments)), "limit": strconv.Itoa(maxArgs)},
		), call, opts, maxResult)
	}

	args := bytes.TrimSpace(call.Arguments)
	if len(args) == 0 {
		args = []byte(`{}`)
	}
	if !json.Valid(args) {
		return r.finish(errorResult("invalid_arguments_json", "arguments are not valid JSON", OutcomeError, nil), call, opts, maxResult)
	}
	if schema != nil {
		if err := schema.Validate(args); err != nil {
			return r.finish(errorResult("invalid_arguments", err.Error(), OutcomeError, nil), call, opts, maxResult)
		}
	}
	call.Arguments = json.RawMessage(args)

	execCtx := ctx
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		execCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	res, err := callTool(execCtx, tool, call)
	if err != nil {
		outcome := OutcomeError
		code := "tool_error"
		meta := map[string]string{}
		var panicErr *PanicError
		switch {
		case errors.Is(err, ErrDenied):
			outcome = OutcomeDenied
			code = "denied"
		case errors.As(err, &panicErr):
			code = "tool_panic"
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			outcome = OutcomeCancelled
			code = "cancelled"
		case errors.Is(err, context.DeadlineExceeded):
			code = "timeout"
			meta["timeout"] = "true"
		}
		return r.finish(errorResult(code, err.Error(), outcome, meta), call, opts, maxResult)
	}

	return r.finish(res, call, opts, maxResult)
}

func (r *Registry) lookupWithSchema(name string) (Tool, CompiledSchema, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	if !ok {
		return nil, nil, false
	}
	return t, r.schemas[name], true
}

func callTool(ctx context.Context, tool Tool, call Call) (res Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			res = Result{}
			err = &PanicError{Value: p}
		}
	}()
	return tool.Call(ctx, call)
}

// PanicError reports a recovered tool panic.
type PanicError struct {
	Value any
}

// Error implements error.
func (e *PanicError) Error() string { return fmt.Sprintf("tool panic: %v", e.Value) }

// finish redacts, classifies and truncates a result before it reaches the
// model. The redacted full output, when it exceeds the limit, is stored under
// <workspace>/.agent/artifacts/<call-id>.
func (r *Registry) finish(res Result, call Call, opts InvokeOptions, maxResult int) Result {
	if res.Meta == nil {
		res.Meta = map[string]string{}
	}

	red := opts.Redactor
	if red == nil {
		red = BasicRedactor{}
	}
	res.Content = string(red.Redact([]byte(res.Content)))
	if len(res.Structured) > 0 {
		res.Structured = red.Redact(res.Structured)
	}
	for k, v := range res.Meta {
		res.Meta[k] = string(red.Redact([]byte(v)))
	}

	if _, ok := res.Meta[MetaOutcome]; !ok {
		if res.IsError {
			res.Meta[MetaOutcome] = OutcomeError
		} else {
			res.Meta[MetaOutcome] = OutcomeOK
		}
	}

	if len(res.Content) > maxResult {
		res = r.truncateResult(res, call, maxResult)
		// Artifact metadata is added after the first redaction pass; scrub it
		// too so an OS error can never carry a secret-shaped value.
		for k, v := range res.Meta {
			res.Meta[k] = string(red.Redact([]byte(v)))
		}
	}
	return res
}

func (r *Registry) truncateResult(res Result, call Call, maxResult int) Result {
	original := res.Content
	size := len(original)
	sum := sha256.Sum256([]byte(original))
	hexSum := hex.EncodeToString(sum[:])

	res.Truncated = true
	res.Meta["truncated"] = "true"
	res.Meta["size"] = strconv.Itoa(size)
	res.Meta["sha256"] = hexSum

	artifactRel, err := writeArtifact(call.Workspace, call.ID, []byte(original))
	var markers []string
	if err != nil {
		res.Meta["artifact_error"] = err.Error()
		markers = []string{
			fmt.Sprintf("\n\n[result truncated: %d bytes total; sha256=%s]", size, hexSum),
			fmt.Sprintf("\n\n[result truncated; sha256=%s]", hexSum),
		}
	} else {
		res.Meta["artifact_path"] = artifactRel
		res.Structured, _ = json.Marshal(map[string]any{
			"truncated":     true,
			"artifact_path": artifactRel,
			"size":          size,
			"sha256":        hexSum,
		})
		markers = []string{
			fmt.Sprintf("\n\n[result truncated: %d bytes total; artifact %s; sha256=%s]", size, artifactRel, hexSum),
			fmt.Sprintf("\n\n[truncated: %d bytes; artifact %s]", size, artifactRel),
			fmt.Sprintf("\n\n[truncated; artifact %s]", artifactRel),
			fmt.Sprintf("\n[artifact %s]", artifactRel),
		}
	}

	marker := ""
	for _, m := range markers {
		if len(m) < maxResult {
			marker = m
			break
		}
	}
	keep := maxResult - len(marker)
	if keep < 0 {
		keep = 0
	}
	res.Content = truncateUTF8(original, keep) + marker
	return res
}

func errorResult(code, message, outcome string, meta map[string]string) Result {
	if meta == nil {
		meta = map[string]string{}
	}
	message = truncateUTF8(message, 4000)
	meta["error_code"] = code
	meta[MetaOutcome] = outcome
	payload, _ := json.Marshal(map[string]string{"error": code, "message": message})
	return Result{Content: string(payload), IsError: true, Meta: meta}
}

func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xc0) == 0x80 {
		n--
	}
	return s[:n]
}
