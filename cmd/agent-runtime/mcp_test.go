package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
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
					"capabilities":    map[string]any{"tools": map[string]any{}},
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
	if _, ok := registry.Lookup("mcp_demo_ping"); !ok {
		t.Fatal("mcp_demo_ping not registered")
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

	// A broken server command must fail startup and clean up earlier servers.
	bad := config.Default()
	bad.MCP["demo"] = cfg.MCP["demo"]
	bad.MCP["broken"] = config.MCPServerConfig{Command: "/definitely/not/a/command", Timeout: time.Second}
	if _, err := registerMCPTools(context.Background(), bad, tools.NewRegistry(tools.NewJSONSchemaValidator())); err == nil {
		t.Fatal("registerMCPTools with missing command succeeded")
	}
}
