// Package mcp implements a minimal Model Context Protocol client over stdio
// and adapts remote tools into the agent-runtime tool registry.
//
// The client speaks newline-delimited JSON-RPC 2.0 to a trusted server process
// configured by the operator. It supports the initialize handshake, paginated
// tools/list and resources/list + resources/templates/list, concurrent
// tools/call and resources/read requests, prompts/list + prompts/get,
// client-side roots/list responses, and optional sampling/createMessage
// handling. No MCP server is started unless it is listed in mcp_servers.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ProtocolVersion is the MCP protocol revision requested during initialize.
	ProtocolVersion = "2024-11-05"
	// DefaultTimeout bounds one MCP request (initialize, list or call).
	DefaultTimeout = 30 * time.Second
	// maxMessageBytes bounds one NDJSON line read from the server.
	maxMessageBytes = 8 << 20
	// maxListPages prevents a buggy server from paginating forever.
	maxListPages = 100
	// maxTools bounds the number of tools registered from one server.
	maxTools = 512
	// maxResources bounds the number of resources returned by one server.
	maxResources = 512
	// maxResourceTemplates bounds the number of resource templates returned.
	maxResourceTemplates = 512
	// maxPrompts bounds the number of prompt templates returned by one server.
	maxPrompts = 512
	// maxSamplingMessages bounds messages in one server sampling request.
	maxSamplingMessages = 256
	// maxSamplingStopSequences bounds stop sequences in one sampling request.
	maxSamplingStopSequences = 64
	// stderrTailBytes bounds the diagnostics captured from a server's stderr.
	stderrTailBytes = 4 << 10
	// closeGrace is how long Close waits for a server to exit after stdin EOF.
	closeGrace = 500 * time.Millisecond
)

// Root is one filesystem (or other URI-addressed) root exposed to an MCP
// server through the client-side roots capability.
type Root struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

type rootsListResult struct {
	Roots []Root `json:"roots"`
}

// SamplingHandler answers a server-initiated sampling/createMessage request.
// It is called asynchronously (never on the client read loop) with a context
// bounded by the configured MCP request timeout and canceled on Close.
type SamplingHandler func(ctx context.Context, req SamplingRequest) (SamplingResponse, error)

// SamplingMessage is one user/assistant message in a sampling request. Content
// stays raw so text, image and audio items validate uniformly.
type SamplingMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// SamplingRequest is the params object of sampling/createMessage.
type SamplingRequest struct {
	Messages         []SamplingMessage `json:"messages"`
	SystemPrompt     string            `json:"systemPrompt,omitempty"`
	IncludeContext   string            `json:"includeContext,omitempty"`
	MaxTokens        int               `json:"maxTokens"`
	Temperature      *float64          `json:"temperature,omitempty"`
	StopSequences    []string          `json:"stopSequences,omitempty"`
	ModelPreferences json.RawMessage   `json:"modelPreferences,omitempty"`
	Metadata         json.RawMessage   `json:"metadata,omitempty"`
}

// SamplingContent is assistant text returned by the sampling handler.
type SamplingContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// SamplingResponse is the result of sampling/createMessage.
type SamplingResponse struct {
	Role       string          `json:"role"`
	Content    SamplingContent `json:"content"`
	Model      string          `json:"model,omitempty"`
	StopReason string          `json:"stopReason,omitempty"`
}

// FileRoot builds a Root with a file:// URI from a local filesystem path.
func FileRoot(path, name string) (Root, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return Root{}, errors.New("mcp: root path is required")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return Root{}, errors.New("mcp: root path contains NUL")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Root{}, fmt.Errorf("mcp: resolve root path %q: %w", path, err)
	}
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return Root{
		URI:  (&url.URL{Scheme: "file", Path: slash}).String(),
		Name: strings.TrimSpace(name),
	}, nil
}

// ServerConfig describes one stdio MCP server process. Roots, when non-empty,
// advertises the client roots capability and answers server roots/list requests.
type ServerConfig struct {
	Name     string
	Command  string
	Args     []string
	Env      map[string]string
	Timeout  time.Duration
	Roots    []Root
	Sampling SamplingHandler
}

func (c ServerConfig) normalized() ServerConfig {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	var roots []Root
	if len(c.Roots) > 0 {
		roots = make([]Root, len(c.Roots))
		for i, root := range c.Roots {
			roots[i] = Root{
				URI:  strings.TrimSpace(root.URI),
				Name: strings.TrimSpace(root.Name),
			}
		}
	}
	return ServerConfig{
		Name:     c.Name,
		Command:  c.Command,
		Args:     append([]string(nil), c.Args...),
		Env:      cloneEnv(c.Env),
		Timeout:  timeout,
		Roots:    roots,
		Sampling: c.Sampling,
	}
}

func validateRoots(roots []Root) error {
	seen := make(map[string]bool, len(roots))
	for i, root := range roots {
		uri := root.URI
		if uri == "" {
			return fmt.Errorf("mcp: root[%d] uri is required", i)
		}
		if strings.IndexByte(uri, 0) >= 0 || strings.ContainsAny(uri, "\r\n") {
			return fmt.Errorf("mcp: root[%d] uri contains control characters", i)
		}
		parsed, err := url.Parse(uri)
		if err != nil || parsed.Scheme == "" {
			return fmt.Errorf("mcp: root[%d] invalid uri %q", i, uri)
		}
		if seen[uri] {
			return fmt.Errorf("mcp: duplicate root uri %q", uri)
		}
		seen[uri] = true
	}
	return nil
}

// NotificationHandler receives server-initiated JSON-RPC notifications. It is
// called synchronously by the client read loop, so it must return quickly and
// must not call back into the Client synchronously; implementations that need
// to do I/O should signal a worker goroutine.
type NotificationHandler func(method string, params json.RawMessage)

func cloneEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}

// rpcError is a JSON-RPC error object returned by the server.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == 0 {
		return e.Message
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// ToolInfo is one tools/list entry.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ToolResult is the result of tools/call. Content items are retained raw so
// text, image and resource entries all round-trip without losing fields.
type ToolResult struct {
	Content           []json.RawMessage `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError,omitempty"`
}

// Text flattens the result into model-visible text. Text content items are
// joined with newlines; non-text items are rendered as compact JSON. When there
// is no content, structuredContent is returned verbatim (compact JSON).
func (r ToolResult) Text() string {
	var textParts, otherParts []string
	for _, raw := range r.Content {
		var item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "text" {
			textParts = append(textParts, item.Text)
			continue
		}
		otherParts = append(otherParts, compactJSON(raw))
	}
	if len(textParts) > 0 && len(otherParts) == 0 {
		return strings.Join(textParts, "\n")
	}
	if len(textParts) == 0 && len(otherParts) == 0 {
		if len(bytes.TrimSpace(r.StructuredContent)) > 0 {
			return compactJSON(r.StructuredContent)
		}
		return ""
	}
	parts := make([]string, 0, len(textParts)+len(otherParts))
	parts = append(parts, textParts...)
	parts = append(parts, otherParts...)
	if len(parts) == 0 && len(bytes.TrimSpace(r.StructuredContent)) > 0 {
		return compactJSON(r.StructuredContent)
	}
	return strings.Join(parts, "\n")
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err == nil {
		return buf.String()
	}
	return string(raw)
}

// Resource is one resources/list entry.
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	Size        *int64 `json:"size,omitempty"`
}

// ResourceTemplate is one resources/templates/list entry.
type ResourceTemplate struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// ResourceContent is one content item returned by resources/read. Servers
// return either text or a base64-encoded blob.
type ResourceContent struct {
	URI      string  `json:"uri"`
	MIMEType string  `json:"mimeType,omitempty"`
	Text     *string `json:"text,omitempty"`
	Blob     string  `json:"blob,omitempty"`
}

// ReadResourceResult is the result of resources/read.
type ReadResourceResult struct {
	Contents []ResourceContent `json:"contents"`
}

// PromptArgument describes one argument accepted by a prompt template.
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// PromptInfo is one prompts/list entry.
type PromptInfo struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

// PromptMessage is one message returned by prompts/get. Content stays raw so
// text, image, audio and embedded resource items round-trip unchanged.
type PromptMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// GetPromptResult is the result of prompts/get.
type GetPromptResult struct {
	Description string          `json:"description,omitempty"`
	Messages    []PromptMessage `json:"messages"`
}

type promptsListResult struct {
	Prompts    []PromptInfo `json:"prompts"`
	NextCursor string       `json:"nextCursor"`
}

type toolsListResult struct {
	Tools      []ToolInfo `json:"tools"`
	NextCursor string     `json:"nextCursor"`
}

type resourcesListResult struct {
	Resources  []Resource `json:"resources"`
	NextCursor string     `json:"nextCursor"`
}

type resourceTemplatesListResult struct {
	ResourceTemplates []ResourceTemplate `json:"resourceTemplates"`
	NextCursor        string             `json:"nextCursor"`
}

// Client is a running MCP server connection.
type Client struct {
	cfg ServerConfig
	cmd *exec.Cmd

	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	writeMu sync.Mutex

	mu               sync.Mutex
	nextID           int64
	pending          map[int64]chan rpcMessage
	closed           bool
	closedErr        error
	protocol         string
	serverInfo       ServerInfo
	toolsCapable     bool
	resourcesCapable bool
	promptsCapable   bool
	notifyHandler    NotificationHandler

	done        chan struct{}
	closeOnce   sync.Once
	processDone chan struct{}
	baseCtx     context.Context
	baseCancel  context.CancelFunc

	stderrMu   sync.Mutex
	stderrTail []byte
}

// ServerInfo echoes the server identity from initialize.
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initializeResult struct {
	ProtocolVersion string                     `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	ServerInfo      ServerInfo                 `json:"serverInfo"`
	Instructions    string                     `json:"instructions"`
}

// Connect starts cfg.Command and performs the MCP initialize handshake.
// On error the child process is closed before returning.
func Connect(ctx context.Context, cfg ServerConfig) (*Client, error) {
	cfg = cfg.normalized()
	cfg.Command = strings.TrimSpace(cfg.Command)
	if cfg.Command == "" {
		return nil, errors.New("mcp: server command is required")
	}
	if err := validateRoots(cfg.Roots); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Env = mergeEnv(os.Environ(), cfg.Env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %q: %w", cfg.Command, err)
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	c := &Client{
		cfg:              cfg,
		cmd:              cmd,
		stdin:            stdin,
		stdout:           stdout,
		stderr:           stderr,
		pending:          make(map[int64]chan rpcMessage),
		done:             make(chan struct{}),
		processDone:      make(chan struct{}),
		baseCtx:          baseCtx,
		baseCancel:       baseCancel,
		toolsCapable:     true,
		resourcesCapable: true,
		promptsCapable:   true,
	}
	go c.readLoop()
	go c.readStderr()
	go c.waitProcess()

	clientCaps := map[string]any{}
	if len(cfg.Roots) > 0 {
		clientCaps["roots"] = map[string]any{"listChanged": false}
	}
	if cfg.Sampling != nil {
		clientCaps["sampling"] = map[string]any{}
	}
	var initRes initializeResult
	if err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    clientCaps,
		"clientInfo": map[string]any{
			"name":    "agent-runtime",
			"version": "0.8.0",
		},
	}, &initRes); err != nil {
		tail := c.StderrTail()
		_ = c.Close()
		if tail != "" {
			return nil, fmt.Errorf("mcp: server %q initialize: %w (stderr: %s)", serverLabel(cfg), err, tail)
		}
		return nil, fmt.Errorf("mcp: server %q initialize: %w", serverLabel(cfg), err)
	}
	if strings.TrimSpace(initRes.ProtocolVersion) == "" {
		_ = c.Close()
		return nil, fmt.Errorf("mcp: server %q returned an empty protocolVersion", serverLabel(cfg))
	}
	if initRes.Capabilities != nil {
		_, c.toolsCapable = initRes.Capabilities["tools"]
		_, c.resourcesCapable = initRes.Capabilities["resources"]
		_, c.promptsCapable = initRes.Capabilities["prompts"]
	}
	c.mu.Lock()
	c.protocol = initRes.ProtocolVersion
	c.serverInfo = initRes.ServerInfo
	c.mu.Unlock()

	if err := c.notify("notifications/initialized"); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp: server %q initialized notification: %w", serverLabel(cfg), err)
	}
	return c, nil
}

func serverLabel(cfg ServerConfig) string {
	if strings.TrimSpace(cfg.Name) != "" {
		return cfg.Name
	}
	return cfg.Command
}

func mergeEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}
	merged := make(map[string]string, len(base)+len(overrides))
	order := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, exists := merged[key]; !exists {
			order = append(order, key)
		}
		merged[key] = val
	}
	for key, val := range overrides {
		if _, exists := merged[key]; !exists {
			order = append(order, key)
		}
		merged[key] = val
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, key+"="+merged[key])
	}
	return out
}

// ProtocolVersion returns the version negotiated by initialize.
func (c *Client) ProtocolVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.protocol
}

// ServerInfo returns the server identity from initialize.
func (c *Client) ServerInfo() ServerInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverInfo
}

// SupportsTools reports whether the server advertised the tools capability
// (or omitted capabilities entirely).
func (c *Client) SupportsTools() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.toolsCapable
}

// SupportsResources reports whether the server advertised the resources
// capability (or omitted capabilities entirely).
func (c *Client) SupportsResources() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resourcesCapable
}

// SupportsPrompts reports whether the server advertised the prompts capability
// (or omitted capabilities entirely).
func (c *Client) SupportsPrompts() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.promptsCapable
}

// SupportsRoots reports whether this connection advertises client roots.
func (c *Client) SupportsRoots() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.cfg.Roots) > 0
}

// SupportsSampling reports whether this connection advertised the sampling
// capability.
func (c *Client) SupportsSampling() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Sampling != nil
}

// Roots returns a copy of the configured client roots.
func (c *Client) Roots() []Root {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cfg.Roots) == 0 {
		return nil
	}
	return append([]Root(nil), c.cfg.Roots...)
}

// SetNotificationHandler installs (or clears, with nil) the handler invoked for
// server notifications. It is safe to call concurrently with reads.
func (c *Client) SetNotificationHandler(handler NotificationHandler) {
	c.mu.Lock()
	c.notifyHandler = handler
	c.mu.Unlock()
}

// StderrTail returns up to the last 4 KiB of stderr captured from the server.
func (c *Client) StderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(string(c.stderrTail))
}

// Close closes stdin, gives the server a short grace period to exit and then
// kills it. It is idempotent and returns nil once the process has been reaped
// or killed.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		if c.baseCancel != nil {
			c.baseCancel()
		}
		_ = c.stdin.Close()
		select {
		case <-c.processDone:
		case <-time.After(closeGrace):
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
			select {
			case <-c.processDone:
			case <-time.After(time.Second):
			}
		}
	})
	return nil
}

var errClientClosed = errors.New("mcp: client closed")

// ListTools fetches every page of tools/list. Servers that do not advertise
// the tools capability return an empty slice without a request.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	if !c.SupportsTools() {
		return nil, nil
	}
	all, err := listPaged(ctx, c, "tools/list", "tools", maxTools, func(raw json.RawMessage) ([]ToolInfo, string, error) {
		var res toolsListResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, "", fmt.Errorf("mcp: decode tools/list result: %w", err)
		}
		return res.Tools, res.NextCursor, nil
	})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(all))
	for _, info := range all {
		if strings.TrimSpace(info.Name) == "" {
			return nil, fmt.Errorf("mcp: server %q returned a tool with an empty name", serverLabel(c.cfg))
		}
		if seen[info.Name] {
			return nil, fmt.Errorf("mcp: server %q returned duplicate tool %q", serverLabel(c.cfg), info.Name)
		}
		seen[info.Name] = true
	}
	return all, nil
}

// ListResources fetches every page of resources/list. Servers that do not
// advertise the resources capability return an empty slice without a request.
func (c *Client) ListResources(ctx context.Context) ([]Resource, error) {
	if !c.SupportsResources() {
		return nil, nil
	}
	all, err := listPaged(ctx, c, "resources/list", "resources", maxResources, func(raw json.RawMessage) ([]Resource, string, error) {
		var res resourcesListResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, "", fmt.Errorf("mcp: decode resources/list result: %w", err)
		}
		return res.Resources, res.NextCursor, nil
	})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(all))
	for _, res := range all {
		if strings.TrimSpace(res.URI) == "" {
			return nil, fmt.Errorf("mcp: server %q returned a resource with an empty uri", serverLabel(c.cfg))
		}
		if seen[res.URI] {
			return nil, fmt.Errorf("mcp: server %q returned duplicate resource %q", serverLabel(c.cfg), res.URI)
		}
		seen[res.URI] = true
	}
	return all, nil
}

// ListResourceTemplates fetches every page of resources/templates/list. A
// server that answers method-not-found (-32601) is treated as exposing no
// templates, since templates are optional within the resources capability.
func (c *Client) ListResourceTemplates(ctx context.Context) ([]ResourceTemplate, error) {
	if !c.SupportsResources() {
		return nil, nil
	}
	all, err := listPaged(ctx, c, "resources/templates/list", "resource templates", maxResourceTemplates, func(raw json.RawMessage) ([]ResourceTemplate, string, error) {
		var res resourceTemplatesListResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, "", fmt.Errorf("mcp: decode resources/templates/list result: %w", err)
		}
		return res.ResourceTemplates, res.NextCursor, nil
	})
	if err != nil {
		if isMethodNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	seen := make(map[string]bool, len(all))
	for _, tmpl := range all {
		if strings.TrimSpace(tmpl.URITemplate) == "" {
			return nil, fmt.Errorf("mcp: server %q returned a resource template with an empty uriTemplate", serverLabel(c.cfg))
		}
		if seen[tmpl.URITemplate] {
			return nil, fmt.Errorf("mcp: server %q returned duplicate resource template %q", serverLabel(c.cfg), tmpl.URITemplate)
		}
		seen[tmpl.URITemplate] = true
	}
	return all, nil
}

// ReadResource invokes resources/read for one URI. Text and blob contents are
// validated (exactly one must be present, blobs must be base64).
func (c *Client) ReadResource(ctx context.Context, uri string) ([]ResourceContent, error) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return nil, errors.New("mcp: resource uri is required")
	}
	if strings.IndexByte(uri, 0) >= 0 {
		return nil, errors.New("mcp: resource uri contains NUL")
	}
	if !c.SupportsResources() {
		return nil, fmt.Errorf("mcp: server %q does not advertise resources", serverLabel(c.cfg))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var res ReadResourceResult
	if err := c.call(ctx, "resources/read", map[string]any{"uri": uri}, &res); err != nil {
		return nil, err
	}
	if len(res.Contents) == 0 {
		return nil, fmt.Errorf("mcp: resource %q returned no contents", uri)
	}
	out := make([]ResourceContent, 0, len(res.Contents))
	for i, item := range res.Contents {
		if strings.TrimSpace(item.URI) == "" {
			item.URI = uri
		}
		hasText := item.Text != nil
		hasBlob := item.Blob != ""
		if hasText && hasBlob {
			return nil, fmt.Errorf("mcp: resource %q content[%d] has both text and blob", uri, i)
		}
		if !hasText && !hasBlob {
			return nil, fmt.Errorf("mcp: resource %q content[%d] has neither text nor blob", uri, i)
		}
		if hasBlob {
			if _, err := base64.StdEncoding.DecodeString(item.Blob); err != nil {
				return nil, fmt.Errorf("mcp: resource %q content[%d] invalid base64 blob: %w", uri, i, err)
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func listPaged[T any](ctx context.Context, c *Client, method, label string, maxItems int, decode func(json.RawMessage) ([]T, string, error)) ([]T, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var all []T
	seenCursor := make(map[string]bool)
	cursor := ""
	for page := 0; page < maxListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var raw json.RawMessage
		if err := c.call(ctx, method, params, &raw); err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
			raw = json.RawMessage(`{}`)
		}
		items, next, err := decode(raw)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(all) > maxItems {
			return nil, fmt.Errorf("mcp: server %q returned more than %d %s", serverLabel(c.cfg), maxItems, label)
		}
		if next == "" {
			return all, nil
		}
		if seenCursor[next] {
			return nil, fmt.Errorf("mcp: server %q repeated %s cursor %q", serverLabel(c.cfg), method, next)
		}
		seenCursor[next] = true
		cursor = next
	}
	return nil, fmt.Errorf("mcp: server %q exceeded %d %s pages", serverLabel(c.cfg), maxListPages, method)
}

func isMethodNotFound(err error) bool {
	var rpcErr *rpcError
	return errors.As(err, &rpcErr) && rpcErr.Code == -32601
}

// ListPrompts fetches every page of prompts/list. Servers that do not advertise
// the prompts capability return an empty slice without a request.
func (c *Client) ListPrompts(ctx context.Context) ([]PromptInfo, error) {
	if !c.SupportsPrompts() {
		return nil, nil
	}
	all, err := listPaged(ctx, c, "prompts/list", "prompts", maxPrompts, func(raw json.RawMessage) ([]PromptInfo, string, error) {
		var res promptsListResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, "", fmt.Errorf("mcp: decode prompts/list result: %w", err)
		}
		return res.Prompts, res.NextCursor, nil
	})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(all))
	for _, info := range all {
		if strings.TrimSpace(info.Name) == "" {
			return nil, fmt.Errorf("mcp: server %q returned a prompt with an empty name", serverLabel(c.cfg))
		}
		if seen[info.Name] {
			return nil, fmt.Errorf("mcp: server %q returned duplicate prompt %q", serverLabel(c.cfg), info.Name)
		}
		seen[info.Name] = true
	}
	return all, nil
}

// GetPrompt invokes prompts/get with string arguments and validates that every
// returned message has a role and content JSON.
func (c *Client) GetPrompt(ctx context.Context, name string, arguments map[string]string) (*GetPromptResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("mcp: prompt name is required")
	}
	if strings.IndexByte(name, 0) >= 0 {
		return nil, errors.New("mcp: prompt name contains NUL")
	}
	if !c.SupportsPrompts() {
		return nil, fmt.Errorf("mcp: server %q does not advertise prompts", serverLabel(c.cfg))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := map[string]any{"name": name}
	if len(arguments) > 0 {
		copied := make(map[string]string, len(arguments))
		for key, value := range arguments {
			if strings.TrimSpace(key) == "" {
				return nil, errors.New("mcp: prompt argument name is required")
			}
			if strings.IndexByte(key, 0) >= 0 || strings.IndexByte(value, 0) >= 0 {
				return nil, errors.New("mcp: prompt argument contains NUL")
			}
			copied[key] = value
		}
		params["arguments"] = copied
	}
	var res GetPromptResult
	if err := c.call(ctx, "prompts/get", params, &res); err != nil {
		return nil, err
	}
	out := make([]PromptMessage, 0, len(res.Messages))
	for i, msg := range res.Messages {
		role := strings.TrimSpace(msg.Role)
		if role == "" {
			return nil, fmt.Errorf("mcp: prompt %q message[%d] has an empty role", name, i)
		}
		content := bytes.TrimSpace(msg.Content)
		if len(content) == 0 || !json.Valid(content) {
			return nil, fmt.Errorf("mcp: prompt %q message[%d] has invalid content JSON", name, i)
		}
		out = append(out, PromptMessage{Role: role, Content: append(json.RawMessage(nil), content...)})
	}
	return &GetPromptResult{Description: res.Description, Messages: out}, nil
}

// CallTool invokes one remote tool with raw JSON arguments.
func (c *Client) CallTool(ctx context.Context, name string, arguments json.RawMessage) (*ToolResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("mcp: tool name is required")
	}
	args := bytes.TrimSpace(arguments)
	if len(args) == 0 {
		args = []byte(`{}`)
	}
	if !json.Valid(args) {
		return nil, errors.New("mcp: tool arguments are not valid JSON")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var res ToolResult
	if err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": json.RawMessage(args),
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (c *Client) call(parent context.Context, method string, params any, out any) error {
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	c.mu.Lock()
	if c.closed {
		err := c.closedErr
		c.mu.Unlock()
		if err == nil {
			err = errClientClosed
		}
		return err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.writeJSON(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		c.removePending(id)
		return fmt.Errorf("mcp: write %s: %w", method, err)
	}

	parse := func(msg rpcMessage) error {
		if msg.Error != nil {
			return msg.Error
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(msg.Result, out); err != nil {
			return fmt.Errorf("mcp: decode %s result: %w", method, err)
		}
		return nil
	}

	select {
	case msg := <-ch:
		return parse(msg)
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	case <-c.done:
		c.removePending(id)
		select {
		case msg := <-ch:
			return parse(msg)
		default:
		}
		if err := c.connectionErr(); err != nil {
			return err
		}
		return errClientClosed
	}
}

func (c *Client) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) connectionErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closedErr
}

func (c *Client) notify(method string) error {
	return c.writeJSON(rpcNotification{JSONRPC: "2.0", Method: method})
}

func (c *Client) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		if err := c.connectionErr(); err != nil {
			return err
		}
		return errClientClosed
	default:
	}
	_, err = c.stdin.Write(data)
	return err
}

func (c *Client) handleSamplingRequest(id json.RawMessage, raw json.RawMessage) {
	fail := func(code int, message string) {
		_ = c.writeJSON(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: code, Message: message},
		})
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		fail(-32602, "sampling/createMessage: params are required")
		return
	}
	var req SamplingRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		fail(-32602, "sampling/createMessage: invalid params: "+err.Error())
		return
	}
	if err := validateSamplingRequest(&req); err != nil {
		fail(-32602, err.Error())
		return
	}
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(c.baseCtx, timeout)
	defer cancel()
	resp, err := c.cfg.Sampling(ctx, req)
	if err != nil {
		fail(-32000, "sampling failed: "+err.Error())
		return
	}
	if err := normalizeSamplingResponse(&resp); err != nil {
		fail(-32603, err.Error())
		return
	}
	_ = c.writeJSON(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  resp,
	})
}

func validateSamplingRequest(req *SamplingRequest) error {
	if len(req.Messages) == 0 {
		return errors.New("sampling/createMessage: messages are required")
	}
	if len(req.Messages) > maxSamplingMessages {
		return fmt.Errorf("sampling/createMessage: more than %d messages", maxSamplingMessages)
	}
	if req.MaxTokens <= 0 {
		return errors.New("sampling/createMessage: maxTokens must be > 0")
	}
	switch req.IncludeContext {
	case "", "none", "thisServer", "allServers":
	default:
		return fmt.Errorf("sampling/createMessage: invalid includeContext %q", req.IncludeContext)
	}
	if len(req.StopSequences) > maxSamplingStopSequences {
		return fmt.Errorf("sampling/createMessage: more than %d stopSequences", maxSamplingStopSequences)
	}
	for i := range req.Messages {
		msg := &req.Messages[i]
		msg.Role = strings.TrimSpace(msg.Role)
		if msg.Role != "user" && msg.Role != "assistant" {
			return fmt.Errorf("sampling/createMessage: messages[%d] role must be user or assistant", i)
		}
		content := bytes.TrimSpace(msg.Content)
		if len(content) == 0 || !json.Valid(content) {
			return fmt.Errorf("sampling/createMessage: messages[%d] content is invalid JSON", i)
		}
		var item struct {
			Type string  `json:"type"`
			Text *string `json:"text"`
		}
		if err := json.Unmarshal(content, &item); err != nil || strings.TrimSpace(item.Type) == "" {
			return fmt.Errorf("sampling/createMessage: messages[%d] content type is required", i)
		}
		if item.Type == "text" && item.Text == nil {
			return fmt.Errorf("sampling/createMessage: messages[%d] text content is missing text", i)
		}
		msg.Content = append(json.RawMessage(nil), content...)
	}
	return nil
}

func normalizeSamplingResponse(resp *SamplingResponse) error {
	resp.Role = strings.TrimSpace(resp.Role)
	if resp.Role == "" {
		resp.Role = "assistant"
	}
	if resp.Role != "assistant" {
		return fmt.Errorf("sampling handler returned invalid role %q", resp.Role)
	}
	resp.Content.Type = strings.TrimSpace(resp.Content.Type)
	if resp.Content.Type == "" {
		resp.Content.Type = "text"
	}
	if resp.Content.Type != "text" {
		return fmt.Errorf("sampling handler returned unsupported content type %q", resp.Content.Type)
	}
	resp.StopReason = strings.TrimSpace(resp.StopReason)
	if resp.StopReason == "" {
		resp.StopReason = "endTurn"
	}
	return nil
}

func (c *Client) readLoop() {
	defer close(c.done)
	scanner := bufio.NewScanner(c.stdout)
	scanner.Buffer(make([]byte, 64<<10), maxMessageBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		switch {
		case msg.Method != "" && len(msg.ID) > 0 && !isNullID(msg.ID):
			// Answer supported client-side requests; everything else is
			// method-not-found.
			if msg.Method == "sampling/createMessage" && c.cfg.Sampling != nil {
				id := append(json.RawMessage(nil), msg.ID...)
				params := append(json.RawMessage(nil), msg.Params...)
				go c.handleSamplingRequest(id, params)
				continue
			}
			if msg.Method == "roots/list" && len(c.cfg.Roots) > 0 {
				_ = c.writeJSON(rpcResponse{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Result:  rootsListResult{Roots: c.cfg.Roots},
				})
				continue
			}
			_ = c.writeJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32601, Message: "method not found"},
			})
		case msg.Method != "":
			c.mu.Lock()
			handler := c.notifyHandler
			c.mu.Unlock()
			if handler != nil {
				handler(msg.Method, append(json.RawMessage(nil), msg.Params...))
			}
		default:
			id, ok := parseMessageID(msg.ID)
			if !ok {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}
	err := scanner.Err()
	c.fail(fmt.Errorf("mcp: server %q connection closed: %v", serverLabel(c.cfg), err))
}

func isNullID(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func parseMessageID(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		n, err := strconv.ParseInt(s, 10, 64)
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.closedErr = err
	}
	c.mu.Unlock()
	// done is closed by readLoop's defer; callers waiting on done observe
	// closedErr after the close. fail also wakes Close paths that only wait on
	// done (readLoop's defer handles that), so nothing else is needed here.
}

func (c *Client) readStderr() {
	reader := bufio.NewReaderSize(c.stderr, 4<<10)
	buf := make([]byte, 4<<10)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			c.stderrTail = append(c.stderrTail, buf[:n]...)
			if len(c.stderrTail) > stderrTailBytes {
				c.stderrTail = append([]byte(nil), c.stderrTail[len(c.stderrTail)-stderrTailBytes:]...)
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) waitProcess() {
	<-c.done
	_ = c.cmd.Wait()
	close(c.processDone)
}
