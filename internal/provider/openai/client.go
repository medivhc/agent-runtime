// Package openai implements the OpenAI-compatible Chat Completions provider.
package openai

import (
	"context"
	"net/http"

	"github.com/medivhc/agent-runtime/internal/errs"
	"github.com/medivhc/agent-runtime/internal/provider"
)

// Config configures the OpenAI-compatible client.
type Config struct {
	BaseURL    string
	APIKey     string // resolved by config/cred at startup; never persisted
	HTTPClient *http.Client
	MaxRetries int
}

// Client is the OpenAI-compatible provider adapter.
type Client struct {
	cfg        Config
	httpClient *http.Client
}

// New builds the client.
func New(cfg Config) (*Client, error) {
	return nil, errs.ErrNotImplemented
}

// Name returns the adapter name.
func (c *Client) Name() string { return "openai" }

// Capabilities returns the adapter capabilities.
func (c *Client) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Streaming:         true,
		ToolCalls:         true,
		ParallelToolCalls: true,
		StrictJSONSchema:  false,
		UsageInStream:     false,
	}
}

// Chat performs a non-streaming completion.
func (c *Client) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, errs.ErrNotImplemented
}

// ChatStream performs a streaming completion.
func (c *Client) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, errs.ErrNotImplemented
}

var _ provider.Provider = (*Client)(nil)
