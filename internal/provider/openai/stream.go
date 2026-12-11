package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

// ChatStream performs a streaming completion. Deltas are yielded as they
// arrive. If the stream fails before the first text/tool delta the request may
// be retried; once output has started it is never replayed (DESIGN §9.4).
func (c *Client) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (resp provider.ChatResponse, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if yield == nil {
		yield = func(provider.StreamEvent) error { return nil }
	}
	ctx, span := tracing.Start(ctx, "provider.chat_stream")
	start := time.Now()
	var chunks int64
	var firstByte time.Duration
	upstream := yield
	yield = func(ev provider.StreamEvent) error {
		if firstByte == 0 {
			firstByte = time.Since(start)
		}
		chunks++
		return upstream(ev)
	}
	tracing.Event(ctx, tracing.LevelInfo, "provider.request",
		tracing.Str("provider", "openai"),
		tracing.Str("model", req.Model),
		tracing.Bool("stream", true),
		tracing.Int("messages", int64(len(req.Messages))),
	)
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "provider.error",
				tracing.Str("provider", "openai"),
				tracing.Str("model", req.Model),
				tracing.Str("kind", providerKind(err)),
				tracing.Int("chunks", chunks),
				tracing.Dur("dur", time.Since(start)),
				tracing.Err(err),
			)
		} else {
			tracing.Event(ctx, tracing.LevelInfo, "provider.response",
				tracing.Str("provider", "openai"),
				tracing.Str("model", req.Model),
				tracing.Str("finish", string(resp.FinishReason)),
				tracing.Str("request", resp.ProviderRequestID),
				tracing.Int("in_tokens", int64(resp.Usage.PromptTokens)),
				tracing.Int("out_tokens", int64(resp.Usage.CompletionTokens)),
				tracing.Int("chunks", chunks),
				tracing.Dur("ttfb", firstByte),
				tracing.Dur("dur", time.Since(start)),
			)
		}
		tracing.End(ctx, span)
	}()
	wire, err := buildRequest(req, true, c.Capabilities().StrictJSONSchema)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return provider.ChatResponse{}, err
	}

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return provider.ChatResponse{}, err
		}
		resp, canRetry, err := c.doStream(ctx, body, req, yield)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return provider.ChatResponse{}, ctx.Err()
		}
		if !canRetry || attempt >= c.maxRetries {
			return provider.ChatResponse{}, err
		}
		delay := c.retryDelay(attempt, retryAfter(err))
		tracing.Event(ctx, tracing.LevelWarn, "provider.retry",
			tracing.Str("kind", providerKind(err)),
			tracing.Int("attempt", int64(attempt+1)),
			tracing.Dur("delay", delay),
		)
		if err := c.sleep(ctx, delay); err != nil {
			return provider.ChatResponse{}, err
		}
	}
}

func (c *Client) doStream(ctx context.Context, body []byte, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, bool, error) {
	httpReq, err := c.newRequest(ctx, body, true)
	if err != nil {
		return provider.ChatResponse{}, false, err
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return provider.ChatResponse{}, true, c.transportError(ctx, err)
	}
	defer resp.Body.Close()

	requestID := requestIDFromHeader(resp.Header)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		perr := c.statusError(resp.StatusCode, requestID, resp.Header.Get("Retry-After"), raw)
		return provider.ChatResponse{}, retryable(perr), perr
	}

	started := false
	var yieldErr error
	emit := func(ev provider.StreamEvent) error {
		switch ev.Type {
		case provider.StreamTextDelta, provider.StreamToolCallDelta:
			started = true
		}
		if err := yield(ev); err != nil {
			yieldErr = err
			return err
		}
		return nil
	}

	out, err := c.consumeSSE(ctx, resp.Body, requestID, req, emit)
	if err != nil {
		if yieldErr != nil {
			return provider.ChatResponse{}, false, yieldErr
		}
		if ctx.Err() != nil {
			return provider.ChatResponse{}, false, ctx.Err()
		}
		return provider.ChatResponse{}, !started, err
	}
	return out, false, nil
}

type streamToolAgg struct {
	id   string
	name string
	args strings.Builder
}

func (c *Client) consumeSSE(ctx context.Context, r io.Reader, requestID string, req provider.ChatRequest, emit func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	br := bufio.NewReaderSize(r, 256*1024)
	var data strings.Builder
	var text strings.Builder
	calls := make(map[int]*streamToolAgg)
	var (
		finish       string
		usage        domain.Usage
		usagePresent bool
		responseID   string
		done         bool
	)

	dispatch := func(payload string) error {
		if payload == "[DONE]" {
			done = true
			return nil
		}
		var chunk streamChunkWire
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return &provider.Error{
				Kind:      provider.ErrUnavailable,
				RequestID: requestID,
				Message:   "openai: invalid SSE payload",
				Err:       err,
			}
		}
		return c.applyStreamChunk(&chunk, &responseID, &text, calls, &finish, &usage, &usagePresent, emit)
	}

	for !done {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if data.Len() > 0 {
					if derr := dispatch(data.String()); derr != nil {
						return provider.ChatResponse{}, derr
					}
					data.Reset()
					if done {
						break
					}
				}
			case strings.HasPrefix(line, "data:"):
				v := strings.TrimPrefix(line, "data:")
				v = strings.TrimPrefix(v, " ")
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.WriteString(v)
			default:
				// event:, id:, retry:, comments and unknown fields.
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if data.Len() > 0 && !done {
					if derr := dispatch(data.String()); derr != nil {
						return provider.ChatResponse{}, derr
					}
					data.Reset()
				}
				break
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return provider.ChatResponse{}, ctxErr
			}
			return provider.ChatResponse{}, &provider.Error{
				Kind:      provider.ErrUnavailable,
				RequestID: requestID,
				Message:   "openai: stream read failed",
				Err:       err,
			}
		}
	}

	if !done && finish == "" {
		return provider.ChatResponse{}, &provider.Error{
			Kind:      provider.ErrUnavailable,
			RequestID: requestID,
			Message:   "openai: stream ended before completion",
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return provider.ChatResponse{}, ctxErr
	}

	indexes := make([]int, 0, len(calls))
	for idx := range calls {
		indexes = append(indexes, idx)
	}
	sort.Ints(indexes)
	toolCalls := make([]domain.ToolCall, 0, len(indexes))
	for _, idx := range indexes {
		agg := calls[idx]
		var args json.RawMessage
		if s := strings.TrimSpace(agg.args.String()); s != "" {
			args = json.RawMessage(s)
		}
		toolCalls = append(toolCalls, domain.ToolCall{ID: agg.id, Name: agg.name, Arguments: args})
	}

	fr := normalizeFinishReason(finish)
	if finish == "" && len(toolCalls) > 0 {
		fr = domain.FinishToolCalls
	}

	if !usagePresent || !usageUsable(usage) {
		usage = estimateUsage(req.Messages, text.String(), toolCalls)
	}

	msg := domain.Message{Role: domain.RoleAssistant, Content: text.String(), ToolCalls: toolCalls}
	if err := emit(provider.StreamEvent{Type: provider.StreamDone}); err != nil {
		return provider.ChatResponse{}, err
	}
	if responseID == "" {
		responseID = requestID
	}
	return provider.ChatResponse{
		Message:           msg,
		ToolCalls:         toolCalls,
		FinishReason:      fr,
		Usage:             usage,
		ProviderRequestID: responseID,
	}, nil
}

func (c *Client) applyStreamChunk(
	chunk *streamChunkWire,
	responseID *string,
	text *strings.Builder,
	calls map[int]*streamToolAgg,
	finish *string,
	usage *domain.Usage,
	usagePresent *bool,
	emit func(provider.StreamEvent) error,
) error {
	if chunk.ID != "" && *responseID == "" {
		*responseID = chunk.ID
	}
	if chunk.Usage.usable() {
		*usage = chunk.Usage.toDomain()
		*usagePresent = true
		u := *usage
		if err := emit(provider.StreamEvent{Type: provider.StreamUsage, Usage: &u}); err != nil {
			return err
		}
	}

	for i := range chunk.Choices {
		choice := &chunk.Choices[i]
		if choice.Index != 0 {
			continue
		}
		if choice.Delta.Content.Present && choice.Delta.Content.Text != "" {
			text.WriteString(choice.Delta.Content.Text)
			if err := emit(provider.StreamEvent{
				Type:      provider.StreamTextDelta,
				TextDelta: choice.Delta.Content.Text,
			}); err != nil {
				return err
			}
		}
		for _, tc := range choice.Delta.ToolCalls {
			agg := calls[tc.Index]
			if agg == nil {
				agg = &streamToolAgg{}
				calls[tc.Index] = agg
			}
			agg.id = appendFragment(agg.id, tc.ID)
			agg.name = appendFragment(agg.name, tc.Function.Name)
			agg.args.WriteString(string(tc.Function.Arguments))

			delta := provider.ToolCallDelta{
				Index:     tc.Index,
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: string(tc.Function.Arguments),
			}
			if err := emit(provider.StreamEvent{Type: provider.StreamToolCallDelta, ToolCallDelta: &delta}); err != nil {
				return err
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			*finish = *choice.FinishReason
		}
	}
	return nil
}

// appendFragment concatenates streaming identity fragments while avoiding
// duplication when a provider repeats the full id/name in later chunks.
func appendFragment(dst, frag string) string {
	if frag == "" {
		return dst
	}
	if dst == "" {
		return frag
	}
	if strings.HasSuffix(dst, frag) {
		return dst
	}
	return dst + frag
}
