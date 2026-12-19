package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// TestMCPWiringHelper is re-executed as a tiny stdio MCP server by
// TestRegisterMCPToolsStartsAndRegisters.
func TestMCPWiringHelper(t *testing.T) {
	if os.Getenv("AGENT_RUNTIME_CMD_MCP_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	write := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}},
					"serverInfo":      map[string]any{"name": "cmd-helper", "version": "1"},
				},
			})
		case "notifications/initialized":
		case "tools/list":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tools": []any{map[string]any{
						"name":        "ping",
						"description": "Answer pong",
						"inputSchema": map[string]any{"type": "object"},
					}},
				},
			})
		case "tools/call":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "pong"}},
				},
			})
		case "resources/list":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"resources": []any{map[string]any{
						"uri": "file:///demo.txt", "name": "demo.txt", "mimeType": "text/plain",
					}},
				},
			})
		case "resources/templates/list":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"resourceTemplates": []any{}},
			})
		case "resources/read":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"contents": []any{map[string]any{
						"uri": "file:///demo.txt", "mimeType": "text/plain", "text": "demo resource",
					}},
				},
			})
		case "prompts/list":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"prompts": []any{map[string]any{
						"name": "demo-prompt", "description": "Demo prompt",
					}},
				},
			})
		case "prompts/get":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"messages": []any{map[string]any{
						"role": "user", "content": map[string]any{"type": "text", "text": "hello prompt"},
					}},
				},
			})
		default:
			if len(req.ID) > 0 {
				write(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32601, "message": "method not found"},
				})
			}
		}
	}
	os.Exit(0)
}

func TestRegisterMCPToolsStartsAndRegisters(t *testing.T) {
	empty := config.Default()
	cleanup, err := registerMCPTools(context.Background(), empty, tools.NewRegistry(tools.NewJSONSchemaValidator()))
	if err != nil {
		t.Fatalf("no mcp servers: %v", err)
	}
	cleanup()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.MCP["demo"] = config.MCPServerConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestMCPWiringHelper$"},
		Env:     map[string]string{"AGENT_RUNTIME_CMD_MCP_HELPER": "1"},
		Timeout: 2 * time.Second,
	}
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	cleanup, err = registerMCPTools(context.Background(), cfg, registry)
	if err != nil {
		t.Fatalf("registerMCPTools: %v", err)
	}
	defer cleanup()
	for _, name := range []string{
		"mcp_demo_ping",
		"mcp_demo_list_resources",
		"mcp_demo_read_resource",
		"mcp_demo_list_prompts",
		"mcp_demo_get_prompt",
	} {
		if _, ok := registry.Lookup(name); !ok {
			t.Fatalf("%s not registered", name)
		}
	}
	res := registry.Invoke(context.Background(), tools.Call{
		ID:        "call_ping",
		Name:      "mcp_demo_ping",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError || res.Content != "pong" {
		t.Fatalf("ping result = %+v", res)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_list_resources",
		Name:      "mcp_demo_list_resources",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError || !json.Valid([]byte(res.Content)) || !contains(res.Content, "file:///demo.txt") {
		t.Fatalf("list resources result = %+v", res)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_read_resource",
		Name:      "mcp_demo_read_resource",
		Arguments: json.RawMessage(`{"uri":"file:///demo.txt"}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError || res.Content != "demo resource" {
		t.Fatalf("read resource result = %+v", res)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_list_prompts",
		Name:      "mcp_demo_list_prompts",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError || !json.Valid([]byte(res.Content)) || !contains(res.Content, "demo-prompt") {
		t.Fatalf("list prompts result = %+v", res)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_get_prompt",
		Name:      "mcp_demo_get_prompt",
		Arguments: json.RawMessage(`{"name":"demo-prompt"}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError || res.Content != "user: hello prompt" {
		t.Fatalf("get prompt result = %+v", res)
	}

	// Cleanup detaches the catalogs and removes every registered helper/tool;
	// calling it twice is safe.
	cleanup()
	cleanup()
	if specs := registry.Specs(nil); len(specs) != 0 {
		t.Fatalf("tools left after cleanup: %+v", specs)
	}

	// A broken server command must fail startup and clean up earlier servers.
	bad := config.Default()
	bad.MCP["demo"] = cfg.MCP["demo"]
	bad.MCP["broken"] = config.MCPServerConfig{Command: "/definitely/not/a/command", Timeout: time.Second}
	if _, err := registerMCPTools(context.Background(), bad, tools.NewRegistry(tools.NewJSONSchemaValidator())); err == nil {
		t.Fatal("registerMCPTools with missing command succeeded")
	}
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}
