package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/mcp"
	"github.com/medivhc/agent-runtime/internal/provider"
)

type recordingSamplingProvider struct {
	req  provider.ChatRequest
	resp provider.ChatResponse
	err  error
}

func (p *recordingSamplingProvider) Name() string { return "recording" }
func (p *recordingSamplingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}
func (p *recordingSamplingProvider) Chat(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	p.req = req
	return p.resp, p.err
}
func (p *recordingSamplingProvider) ChatStream(ctx context.Context, req provider.ChatRequest, _ func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	return p.Chat(ctx, req)
}

func TestNewProviderSamplingHandlerNilDisablesCapability(t *testing.T) {
	if h := newProviderSamplingHandler(nil, "model"); h != nil {
		t.Fatal("nil provider returned non-nil sampling handler")
	}
}

func TestProviderSamplingHandlerMapsRequestAndLengthStop(t *testing.T) {
	prov := &recordingSamplingProvider{
		resp: provider.ChatResponse{
			Message:      domain.Message{Role: domain.RoleAssistant, Content: "truncated sample"},
			FinishReason: domain.FinishLength,
		},
	}
	h := newProviderSamplingHandler(prov, "  sample-model  ")
	temp := 0.4
	resp, err := h(context.Background(), mcp.SamplingRequest{
		SystemPrompt:  "system prompt",
		MaxTokens:     128,
		Temperature:   &temp,
		StopSequences: []string{"END"},
		Messages: []mcp.SamplingMessage{
			{Role: "user", Content: json.RawMessage(`{"type":"text","text":"hello"}`)},
			{Role: "assistant", Content: json.RawMessage(`{"type":"text","text":"prior"}`)},
			{Role: "user", Content: json.RawMessage(`{"type":"text","text":"continue"}`)},
		},
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if resp.Role != "assistant" || resp.Content.Type != "text" || resp.Content.Text != "truncated sample" || resp.Model != "sample-model" || resp.StopReason != "maxTokens" {
		t.Fatalf("sampling response = %+v", resp)
	}
	if prov.req.Model != "sample-model" || prov.req.MaxOutputTokens != 128 || prov.req.Temperature == nil || *prov.req.Temperature != temp {
		t.Fatalf("provider request = %+v", prov.req)
	}
	if len(prov.req.StopSequences) != 1 || prov.req.StopSequences[0] != "END" || prov.req.Metadata["source"] != "mcp.sampling" {
		t.Fatalf("provider request stop/metadata = %+v", prov.req)
	}
	if len(prov.req.Messages) != 4 ||
		prov.req.Messages[0].Role != domain.RoleSystem || prov.req.Messages[0].Content != "system prompt" ||
		prov.req.Messages[1].Role != domain.RoleUser || prov.req.Messages[1].Content != "hello" ||
		prov.req.Messages[2].Role != domain.RoleAssistant || prov.req.Messages[2].Content != "prior" ||
		prov.req.Messages[3].Role != domain.RoleUser || prov.req.Messages[3].Content != "continue" {
		t.Fatalf("provider messages = %+v", prov.req.Messages)
	}
}

func TestProviderSamplingHandlerRejectsNonTextAndPropagatesError(t *testing.T) {
	h := newProviderSamplingHandler(&recordingSamplingProvider{}, "model")
	_, err := h(context.Background(), mcp.SamplingRequest{
		MaxTokens: 16,
		Messages: []mcp.SamplingMessage{
			{Role: "user", Content: json.RawMessage(`{"type":"image","data":"AAAA"}`)},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported content type") {
		t.Fatalf("non-text error = %v", err)
	}

	boom := errors.New("provider unavailable")
	h = newProviderSamplingHandler(&recordingSamplingProvider{err: boom}, "model")
	_, err = h(context.Background(), mcp.SamplingRequest{
		MaxTokens: 16,
		Messages: []mcp.SamplingMessage{
			{Role: "user", Content: json.RawMessage(`{"type":"text","text":"hi"}`)},
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("provider error = %v, want %v", err, boom)
	}
}
