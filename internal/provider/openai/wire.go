package openai

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
)

// Request wire types. They intentionally contain only the fields this adapter
// sends; the response side tolerates unknown fields by relying on encoding/json
// ignoring them.

type chatRequest struct {
	Model             string            `json:"model"`
	Messages          []wireMessage     `json:"messages"`
	Tools             []wireTool        `json:"tools,omitempty"`
	ToolChoice        string            `json:"tool_choice,omitempty"`
	Temperature       *float64          `json:"temperature,omitempty"`
	MaxTokens         int               `json:"max_tokens,omitempty"`
	Stop              []string          `json:"stop,omitempty"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls,omitempty"`
	Stream            bool              `json:"stream,omitempty"`
	StreamOptions     *streamOptions    `json:"stream_options,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content,omitempty"`
	Name       string         `json:"name,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

type wireToolCall struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function wireToolCallFunction `json:"function"`
}

type wireToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Response wire types.

type chatResponseWire struct {
	ID      string           `json:"id"`
	Model   string           `json:"model"`
	Choices []chatChoiceWire `json:"choices"`
	Usage   *usageWire       `json:"usage"`
}

type chatChoiceWire struct {
	Index        int             `json:"index"`
	Message      chatMessageWire `json:"message"`
	Delta        chatDeltaWire   `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
}

type chatMessageWire struct {
	Role      string          `json:"role"`
	Content   flexibleContent `json:"content"`
	ToolCalls []toolCallWire  `json:"tool_calls"`
}

type chatDeltaWire struct {
	Role      string          `json:"role"`
	Content   flexibleContent `json:"content"`
	ToolCalls []toolDeltaWire `json:"tool_calls"`
}

type toolCallWire struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionWire `json:"function"`
}

type toolDeltaWire struct {
	Index    int          `json:"index"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionWire `json:"function"`
}

type functionWire struct {
	Name      string            `json:"name"`
	Arguments flexibleArguments `json:"arguments"`
}

type streamChunkWire struct {
	ID      string           `json:"id"`
	Choices []chatChoiceWire `json:"choices"`
	Usage   *usageWire       `json:"usage"`
}

type usageWire struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	// Common compatible-provider aliases.
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	CacheReadInputTokens int `json:"cache_read_input_tokens"`
}

func (u *usageWire) toDomain() domain.Usage {
	if u == nil {
		return domain.Usage{}
	}
	cached := u.PromptTokensDetails.CachedTokens
	if u.PromptCacheHitTokens > cached {
		cached = u.PromptCacheHitTokens
	}
	if u.CacheReadInputTokens > cached {
		cached = u.CacheReadInputTokens
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return domain.Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		CachedTokens:     cached,
		ReasoningTokens:  u.CompletionTokensDetails.ReasoningTokens,
		TotalTokens:      total,
	}
}

func (u *usageWire) usable() bool {
	return u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0)
}

// usageUsable reports whether a normalized usage carries real token counts.
func usageUsable(u domain.Usage) bool {
	return u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0
}

// flexibleContent accepts either a string or an array of content parts. Some
// compatible providers return multimodal/part arrays even for plain text.
type flexibleContent struct {
	Text    string
	Present bool
}

func (c *flexibleContent) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		c.Text = s
		c.Present = true
		return nil
	}
	if b[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(b, &parts); err != nil {
			return err
		}
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				sb.WriteString(p.Text)
			}
		}
		c.Text = sb.String()
		c.Present = true
		return nil
	}
	// Unknown scalar shape: ignore rather than rejecting the whole response.
	return nil
}

// flexibleArguments accepts both the OpenAI string form and the object form
// emitted by some compatible servers.
type flexibleArguments []byte

func (a *flexibleArguments) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		*a = nil
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*a = []byte(s)
		return nil
	}
	// Object/scalar form: compact so arguments are stable regardless of the
	// provider's whitespace.
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return err
	}
	*a = append((*a)[:0], buf.Bytes()...)
	return nil
}

func (a flexibleArguments) raw() json.RawMessage {
	if len(a) == 0 {
		return nil
	}
	return json.RawMessage(a)
}

func buildRequest(req provider.ChatRequest, stream bool, strictTools bool) (chatRequest, error) {
	out := chatRequest{
		Model:             req.Model,
		ToolChoice:        req.ToolChoice,
		Temperature:       req.Temperature,
		MaxTokens:         req.MaxOutputTokens,
		Stop:              append([]string(nil), req.StopSequences...),
		ParallelToolCalls: req.ParallelToolCalls,
		Stream:            stream,
		Metadata:          req.Metadata,
	}
	if stream {
		out.StreamOptions = &streamOptions{IncludeUsage: true}
	}

	for _, m := range req.Messages {
		wm := wireMessage{
			Role:       string(m.Role),
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
		}
		content := m.Content
		wm.Content = &content
		for _, tc := range m.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, wireToolCall{
				ID:   tc.ID,
				Type: "function",
				Function: wireToolCallFunction{
					Name:      tc.Name,
					Arguments: string(tc.Arguments),
				},
			})
		}
		out.Messages = append(out.Messages, wm)
	}

	for _, t := range req.Tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object"}`)
		}
		fn := wireFunction{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		}
		if strictTools && t.Strict {
			strict := true
			fn.Strict = &strict
		}
		out.Tools = append(out.Tools, wireTool{Type: "function", Function: fn})
	}
	return out, nil
}

func responseFromWire(w chatResponseWire) provider.ChatResponse {
	choice := pickChoice(w.Choices)
	var (
		content string
		calls   []domain.ToolCall
	)
	if choice != nil {
		content = choice.Message.Content.Text
		for _, tc := range choice.Message.ToolCalls {
			calls = append(calls, domain.ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments.raw(),
			})
		}
	}
	finish := ""
	if choice != nil && choice.FinishReason != nil {
		finish = *choice.FinishReason
	}
	fr := normalizeFinishReason(finish)
	if finish == "" && len(calls) > 0 {
		fr = domain.FinishToolCalls
	}
	usage := domain.Usage{}
	if w.Usage.usable() {
		usage = w.Usage.toDomain()
	}
	return provider.ChatResponse{
		Message: domain.Message{
			Role:      domain.RoleAssistant,
			Content:   content,
			ToolCalls: calls,
		},
		ToolCalls:         calls,
		FinishReason:      fr,
		Usage:             usage,
		ProviderRequestID: w.ID,
	}
}

func pickChoice(choices []chatChoiceWire) *chatChoiceWire {
	for i := range choices {
		if choices[i].Index == 0 {
			return &choices[i]
		}
	}
	if len(choices) > 0 {
		return &choices[0]
	}
	return nil
}

func normalizeFinishReason(s string) domain.FinishReason {
	switch s {
	case "stop":
		return domain.FinishStop
	case "length":
		return domain.FinishLength
	case "tool_calls", "function_call":
		return domain.FinishToolCalls
	case "content_filter":
		return domain.FinishContentFilter
	default:
		// Empty and unknown values are treated as a normal stop; the
		// presence of tool calls can still upgrade this to tool_calls.
		return domain.FinishStop
	}
}

// estimateUsage derives token counts from text when the provider omits usage.
// The heuristic is chars/4, per DESIGN §4.3.
func estimateUsage(messages []domain.Message, content string, calls []domain.ToolCall) domain.Usage {
	promptChars := 0
	for _, m := range messages {
		promptChars += utf8.RuneCountInString(m.Content)
		promptChars += utf8.RuneCountInString(m.Name)
		for _, tc := range m.ToolCalls {
			promptChars += utf8.RuneCountInString(tc.Name)
			promptChars += len(tc.Arguments)
		}
	}
	completionChars := utf8.RuneCountInString(content)
	for _, tc := range calls {
		completionChars += utf8.RuneCountInString(tc.Name)
		completionChars += len(tc.Arguments)
	}
	prompt := (promptChars + 3) / 4
	completion := (completionChars + 3) / 4
	// A successful API call consumes at least one token on each side, so never
	// report a zero estimate.
	if prompt == 0 {
		prompt = 1
	}
	if completion == 0 {
		completion = 1
	}
	return domain.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      prompt + completion,
		Estimated:        true,
	}
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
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
