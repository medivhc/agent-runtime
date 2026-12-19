package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/tools"
)

const maxToolNameLen = 64

var invalidToolNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ToolName builds the registry name for one MCP tool:
// mcp_<server>_<tool>. Characters outside [A-Za-z0-9_-] are replaced with
// underscores; if anything was rewritten or the combined name exceeds 64
// characters, an 8-hex-character hash of the original pair is appended so
// different remote names cannot collapse to the same registry tool.
func ToolName(server, tool string) string {
	server = strings.TrimSpace(server)
	tool = strings.TrimSpace(tool)
	sanitizedServer := sanitizeName(server)
	sanitizedTool := sanitizeName(tool)
	if sanitizedServer == "" {
		sanitizedServer = "server"
	}
	if sanitizedTool == "" {
		sanitizedTool = "tool"
	}
	base := "mcp_" + sanitizedServer + "_" + sanitizedTool
	if sanitizedServer != server || sanitizedTool != tool || len(base) > maxToolNameLen {
		sum := sha256.Sum256([]byte(server + "\x00" + tool))
		suffix := "_" + hex.EncodeToString(sum[:4])
		limit := maxToolNameLen - len(suffix)
		if len(base) > limit {
			base = base[:limit]
		}
		base += suffix
	}
	return base
}

func sanitizeName(s string) string {
	return strings.Trim(invalidToolNameChars.ReplaceAllString(s, "_"), "_")
}

// Tool adapts a remote MCP tool to the runtime Tool contract.
type Tool struct {
	server     string
	remoteName string
	name       string
	desc       string
	schema     json.RawMessage
	client     *Client
}

// RegisterTools registers every remote tool from one MCP server. An empty or
// null inputSchema is replaced with a permissive object schema.
func RegisterTools(r *tools.Registry, server string, client *Client, infos []ToolInfo) ([]string, error) {
	if r == nil {
		return nil, errors.New("mcp: nil tool registry")
	}
	if client == nil {
		return nil, errors.New("mcp: nil client")
	}
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("mcp: server name is required")
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		t, err := buildTool(server, client, info)
		if err != nil {
			return nil, err
		}
		if err := r.Register(t); err != nil {
			return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, t.remoteName, t.name, err)
		}
		names = append(names, t.name)
	}
	return names, nil
}

func buildTool(server string, client *Client, info ToolInfo) (*Tool, error) {
	remote := strings.TrimSpace(info.Name)
	if remote == "" {
		return nil, fmt.Errorf("mcp: server %q returned a tool with an empty name", server)
	}
	schema := bytes.TrimSpace(info.InputSchema)
	if len(schema) == 0 || bytes.Equal(schema, []byte("null")) {
		schema = []byte(`{"type":"object"}`)
	}
	if !json.Valid(schema) {
		return nil, fmt.Errorf("mcp: server %q tool %q has invalid inputSchema JSON", server, remote)
	}
	description := strings.TrimSpace(info.Description)
	if description == "" {
		description = fmt.Sprintf("MCP tool %s from server %s", remote, server)
	} else {
		description = fmt.Sprintf("[MCP %s] %s", server, description)
	}
	return &Tool{
		server:     server,
		remoteName: remote,
		name:       ToolName(server, remote),
		desc:       description,
		schema:     append(json.RawMessage(nil), schema...),
		client:     client,
	}, nil
}

// Spec implements tools.Tool.
func (t *Tool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        t.name,
		Description: t.desc,
		Parameters:  append(json.RawMessage(nil), t.schema...),
	}
}

// Call implements tools.Tool.
func (t *Tool) Call(ctx context.Context, call tools.Call) (tools.Result, error) {
	res, err := t.client.CallTool(ctx, t.remoteName, call.Arguments)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tools.Result{}, ctxErr
		}
		return tools.Result{}, fmt.Errorf("mcp: tool %s/%s: %w", t.server, t.remoteName, err)
	}
	out := tools.Result{
		Content: res.Text(),
		IsError: res.IsError,
		Meta:    map[string]string{tools.MetaOutcome: tools.OutcomeOK},
	}
	if len(bytes.TrimSpace(res.StructuredContent)) > 0 && json.Valid(res.StructuredContent) {
		out.Structured = append(json.RawMessage(nil), res.StructuredContent...)
	}
	if res.IsError {
		out.Meta[tools.MetaOutcome] = tools.OutcomeError
		out.Meta[tools.MetaErrorCode] = "mcp_tool_error"
	}
	return out, nil
}

// RegisterResources registers the two helper tools that expose a server's
// resource capability to the model: mcp_<server>_list_resources (resources and
// templates) and mcp_<server>_read_resource (URI read). Servers that do not
// advertise resources return no names and add nothing. These names are
// reserved for resource helpers; a collision with a remote tool fails startup.
func RegisterResources(r *tools.Registry, server string, client *Client) ([]string, error) {
	if r == nil {
		return nil, errors.New("mcp: nil tool registry")
	}
	if client == nil {
		return nil, errors.New("mcp: nil client")
	}
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("mcp: server name is required")
	}
	if !client.SupportsResources() {
		return nil, nil
	}
	list := &resourceListTool{
		server: server,
		name:   ToolName(server, "list_resources"),
		client: client,
	}
	read := &resourceReadTool{
		server: server,
		name:   ToolName(server, "read_resource"),
		client: client,
	}
	for _, name := range []string{list.name, read.name} {
		if _, exists := r.Lookup(name); exists {
			return nil, fmt.Errorf("mcp: register resource helper for server %q: %w: %q", server, tools.ErrDuplicateTool, name)
		}
	}
	if err := r.Register(list); err != nil {
		return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, "list_resources", list.name, err)
	}
	if err := r.Register(read); err != nil {
		return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, "read_resource", read.name, err)
	}
	return []string{list.name, read.name}, nil
}

type resourceListing struct {
	Resources         []Resource         `json:"resources"`
	ResourceTemplates []ResourceTemplate `json:"resourceTemplates"`
}

type resourceReadOutput struct {
	Contents []ResourceContent `json:"contents"`
}

type resourceListTool struct {
	server string
	name   string
	client *Client
}

func (t *resourceListTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        t.name,
		Description: fmt.Sprintf("[MCP %s] List available resources and resource templates.", t.server),
		Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (t *resourceListTool) Call(ctx context.Context, call tools.Call) (tools.Result, error) {
	resources, err := t.client.ListResources(ctx)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: list resources from %s: %w", t.server, err)
	}
	templates, err := t.client.ListResourceTemplates(ctx)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: list resource templates from %s: %w", t.server, err)
	}
	if resources == nil {
		resources = []Resource{}
	}
	if templates == nil {
		templates = []ResourceTemplate{}
	}
	payload, err := json.Marshal(resourceListing{Resources: resources, ResourceTemplates: templates})
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: encode resources from %s: %w", t.server, err)
	}
	return tools.Result{
		Content:    string(payload),
		Structured: append(json.RawMessage(nil), payload...),
		Meta:       map[string]string{tools.MetaOutcome: tools.OutcomeOK},
	}, nil
}

type resourceReadTool struct {
	server string
	name   string
	client *Client
}

func (t *resourceReadTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        t.name,
		Description: fmt.Sprintf("[MCP %s] Read an MCP resource by URI.", t.server),
		Parameters:  json.RawMessage(`{"type":"object","properties":{"uri":{"type":"string","minLength":1}},"required":["uri"],"additionalProperties":false}`),
	}
}

func (t *resourceReadTool) Call(ctx context.Context, call tools.Call) (tools.Result, error) {
	var args struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tools.Result{}, fmt.Errorf("invalid arguments: %w", err)
	}
	contents, err := t.client.ReadResource(ctx, args.URI)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: read resource %q from %s: %w", args.URI, t.server, err)
	}
	payload, err := json.Marshal(resourceReadOutput{Contents: contents})
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: encode resource %q from %s: %w", args.URI, t.server, err)
	}
	return tools.Result{
		Content:    renderResourceContents(contents),
		Structured: append(json.RawMessage(nil), payload...),
		Meta:       map[string]string{tools.MetaOutcome: tools.OutcomeOK},
	}, nil
}

func renderResourceContents(contents []ResourceContent) string {
	parts := make([]string, 0, len(contents))
	for _, content := range contents {
		if content.Text != nil {
			parts = append(parts, *content.Text)
			continue
		}
		mime := content.MIMEType
		if mime == "" {
			mime = "application/octet-stream"
		}
		parts = append(parts, fmt.Sprintf("[binary resource %s (%s), base64 length %d]\n%s", content.URI, mime, len(content.Blob), content.Blob))
	}
	return strings.Join(parts, "\n")
}

// RemoteName returns the original tool name advertised by the MCP server.
func (t *Tool) RemoteName() string { return t.remoteName }

// RegisterPrompts registers the two helper tools that expose a server's prompt
// capability: mcp_<server>_list_prompts and mcp_<server>_get_prompt. Servers
// that do not advertise prompts return no names and add nothing. These names
// are reserved; a collision with a remote tool fails startup.
func RegisterPrompts(r *tools.Registry, server string, client *Client) ([]string, error) {
	if r == nil {
		return nil, errors.New("mcp: nil tool registry")
	}
	if client == nil {
		return nil, errors.New("mcp: nil client")
	}
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("mcp: server name is required")
	}
	if !client.SupportsPrompts() {
		return nil, nil
	}
	list := &promptListTool{
		server: server,
		name:   ToolName(server, "list_prompts"),
		client: client,
	}
	get := &promptGetTool{
		server: server,
		name:   ToolName(server, "get_prompt"),
		client: client,
	}
	for _, name := range []string{list.name, get.name} {
		if _, exists := r.Lookup(name); exists {
			return nil, fmt.Errorf("mcp: register prompt helper for server %q: %w: %q", server, tools.ErrDuplicateTool, name)
		}
	}
	if err := r.Register(list); err != nil {
		return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, "list_prompts", list.name, err)
	}
	if err := r.Register(get); err != nil {
		return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, "get_prompt", get.name, err)
	}
	return []string{list.name, get.name}, nil
}

type promptListing struct {
	Prompts []PromptInfo `json:"prompts"`
}

type promptListTool struct {
	server string
	name   string
	client *Client
}

func (t *promptListTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        t.name,
		Description: fmt.Sprintf("[MCP %s] List available prompt templates.", t.server),
		Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (t *promptListTool) Call(ctx context.Context, call tools.Call) (tools.Result, error) {
	prompts, err := t.client.ListPrompts(ctx)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: list prompts from %s: %w", t.server, err)
	}
	if prompts == nil {
		prompts = []PromptInfo{}
	}
	payload, err := json.Marshal(promptListing{Prompts: prompts})
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: encode prompts from %s: %w", t.server, err)
	}
	return tools.Result{
		Content:    string(payload),
		Structured: append(json.RawMessage(nil), payload...),
		Meta:       map[string]string{tools.MetaOutcome: tools.OutcomeOK},
	}, nil
}

type promptGetTool struct {
	server string
	name   string
	client *Client
}

func (t *promptGetTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        t.name,
		Description: fmt.Sprintf("[MCP %s] Render a prompt template by name with optional string arguments.", t.server),
		Parameters:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","minLength":1},"arguments":{"type":"object","additionalProperties":{"type":"string"}}},"required":["name"],"additionalProperties":false}`),
	}
}

func (t *promptGetTool) Call(ctx context.Context, call tools.Call) (tools.Result, error) {
	var args struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments,omitempty"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tools.Result{}, fmt.Errorf("invalid arguments: %w", err)
	}
	res, err := t.client.GetPrompt(ctx, args.Name, args.Arguments)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: get prompt %q from %s: %w", args.Name, t.server, err)
	}
	payload, err := json.Marshal(res)
	if err != nil {
		return tools.Result{}, fmt.Errorf("mcp: encode prompt %q from %s: %w", args.Name, t.server, err)
	}
	return tools.Result{
		Content:    renderPromptMessages(res.Messages),
		Structured: append(json.RawMessage(nil), payload...),
		Meta:       map[string]string{tools.MetaOutcome: tools.OutcomeOK},
	}, nil
}

func renderPromptMessages(messages []PromptMessage) string {
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		parts = append(parts, msg.Role+": "+renderPromptContent(msg.Content))
	}
	return strings.Join(parts, "\n\n")
}

func renderPromptContent(raw json.RawMessage) string {
	var item struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
		Resource *struct {
			URI      string  `json:"uri"`
			MIMEType string  `json:"mimeType"`
			Text     *string `json:"text"`
			Blob     string  `json:"blob"`
		} `json:"resource"`
	}
	if json.Unmarshal(raw, &item) == nil {
		switch item.Type {
		case "text":
			return item.Text
		case "image", "audio":
			mime := item.MIMEType
			if mime == "" {
				mime = "application/octet-stream"
			}
			return fmt.Sprintf("[%s %s, base64 length %d]", item.Type, mime, len(item.Data))
		case "resource":
			if item.Resource != nil {
				if item.Resource.Text != nil {
					return *item.Resource.Text
				}
				if item.Resource.Blob != "" {
					mime := item.Resource.MIMEType
					if mime == "" {
						mime = "application/octet-stream"
					}
					return fmt.Sprintf("[binary resource %s (%s), base64 length %d]\n%s", item.Resource.URI, mime, len(item.Resource.Blob), item.Resource.Blob)
				}
			}
		}
	}
	return compactJSON(raw)
}
