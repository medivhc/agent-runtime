// Package domain contains the provider-independent runtime types.
package domain

import (
	"encoding/json"
	"time"
)

// Role is the role of a message in the conversation.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is one persisted conversation message.
type Message struct {
	ID         string
	SessionID  string
	TurnID     string
	Seq        int64
	Role       Role
	Content    string
	Name       string     // role=tool 时的工具名
	ToolCallID string     // role=tool 时回填
	ToolCalls  []ToolCall // role=assistant 时可能有多个
	CreatedAt  time.Time
}

// ToolCall is a model-requested tool invocation. Arguments are untrusted
// until validated against the tool schema.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"` // 原始 JSON，未校验前不可信
}

// ToolSpec is the JSON-schema description advertised to the provider.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  json.RawMessage
	Strict      bool
}

// FinishReason is the normalized provider finish reason.
type FinishReason string

const (
	FinishStop          FinishReason = "stop"
	FinishToolCalls     FinishReason = "tool_calls"
	FinishLength        FinishReason = "length"
	FinishContentFilter FinishReason = "content_filter"
	FinishError         FinishReason = "error"
)

// Usage is normalized token accounting for one provider call.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	ReasoningTokens  int
	TotalTokens      int
	CostUSD          float64
	// Estimated is true when the provider omitted usage and the adapter
	// derived token counts from character counts (DESIGN §4.3).
	Estimated bool
}
