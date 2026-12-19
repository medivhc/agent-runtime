package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/mcp"
	"github.com/medivhc/agent-runtime/internal/provider"
)

// newProviderSamplingHandler adapts the runtime provider to MCP
// sampling/createMessage. A nil provider disables the sampling capability.
func newProviderSamplingHandler(prov provider.Provider, model string) mcp.SamplingHandler {
	if prov == nil {
		return nil
	}
	model = strings.TrimSpace(model)
	return func(ctx context.Context, req mcp.SamplingRequest) (mcp.SamplingResponse, error) {
		messages := make([]domain.Message, 0, len(req.Messages)+1)
		if strings.TrimSpace(req.SystemPrompt) != "" {
			messages = append(messages, domain.Message{
				Role:    domain.RoleSystem,
				Content: req.SystemPrompt,
			})
		}
		for i, msg := range req.Messages {
			text, err := samplingMessageText(msg.Content)
			if err != nil {
				return mcp.SamplingResponse{}, fmt.Errorf("message[%d]: %w", i, err)
			}
			role := domain.RoleUser
			if msg.Role == "assistant" {
				role = domain.RoleAssistant
			}
			messages = append(messages, domain.Message{Role: role, Content: text})
		}
		resp, err := prov.Chat(ctx, provider.ChatRequest{
			Model:           model,
			Messages:        messages,
			Temperature:     req.Temperature,
			MaxOutputTokens: req.MaxTokens,
			StopSequences:   append([]string(nil), req.StopSequences...),
			Metadata:        map[string]string{"source": "mcp.sampling"},
		})
		if err != nil {
			return mcp.SamplingResponse{}, err
		}
		stopReason := "endTurn"
		if resp.FinishReason == domain.FinishLength {
			stopReason = "maxTokens"
		}
		return mcp.SamplingResponse{
			Role: "assistant",
			Content: mcp.SamplingContent{
				Type: "text",
				Text: resp.Message.Content,
			},
			Model:      model,
			StopReason: stopReason,
		}, nil
	}
}

func samplingMessageText(raw json.RawMessage) (string, error) {
	var item struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return "", fmt.Errorf("invalid content: %w", err)
	}
	if item.Type != "text" {
		return "", fmt.Errorf("unsupported content type %q (only text is supported)", item.Type)
	}
	if item.Text == nil {
		return "", errors.New("text content is missing text")
	}
	return *item.Text, nil
}
