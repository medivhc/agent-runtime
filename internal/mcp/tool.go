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
// malformed inputSchema is replaced with a permissive object schema.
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
		t := &Tool{
			server:     server,
			remoteName: remote,
			name:       ToolName(server, remote),
			desc:       description,
			schema:     append(json.RawMessage(nil), schema...),
			client:     client,
		}
		if err := r.Register(t); err != nil {
			return nil, fmt.Errorf("mcp: register %s/%s as %s: %w", server, remote, t.name, err)
		}
		names = append(names, t.name)
	}
	return names, nil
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

// Server returns the configured server name for this tool.
func (t *Tool) Server() string { return t.server }

// RemoteName returns the original tool name advertised by the MCP server.
func (t *Tool) RemoteName() string { return t.remoteName }
