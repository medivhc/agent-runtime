package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/mcp"
	"github.com/medivhc/agent-runtime/internal/provider"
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
	reply := func(id json.RawMessage, result any) {
		write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	rootsAdvertised := false
	rootsResponse := ""
	var pendingRootsCall json.RawMessage
	sendRoots := func(id json.RawMessage) {
		reply(id, map[string]any{
			"content": []any{map[string]any{
				"type": "text",
				"text": fmt.Sprintf(`{"advertised":%t,"response":%s}`, rootsAdvertised, rootsResponse),
			}},
		})
	}
	samplingAdvertised := false
	samplingResponse := ""
	var pendingSamplingCall json.RawMessage
	sendSampling := func(id json.RawMessage) {
		reply(id, map[string]any{
			"content": []any{map[string]any{
				"type": "text",
				"text": fmt.Sprintf(`{"advertised":%t,"response":%s}`, samplingAdvertised, samplingResponse),
			}},
		})
	}
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		if req.Method == "" {
			response := ""
			if len(req.Result) > 0 {
				response = string(req.Result)
			} else if len(req.Error) > 0 {
				response = string(req.Error)
			}
			if strings.Trim(string(req.ID), `"`) == "srv-sampling-1" {
				samplingResponse = response
				if len(pendingSamplingCall) > 0 {
					sendSampling(pendingSamplingCall)
					pendingSamplingCall = nil
				}
			} else {
				rootsResponse = response
				if len(pendingRootsCall) > 0 {
					sendRoots(pendingRootsCall)
					pendingRootsCall = nil
				}
			}
			continue
		}
		switch req.Method {
		case "initialize":
			var params struct {
				Capabilities map[string]json.RawMessage `json:"capabilities"`
			}
			_ = json.Unmarshal(req.Params, &params)
			_, rootsAdvertised = params.Capabilities["roots"]
			_, samplingAdvertised = params.Capabilities["sampling"]
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}},
					"serverInfo":      map[string]any{"name": "cmd-helper", "version": "1"},
				},
			})
		case "notifications/initialized":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      "srv-roots-1",
				"method":  "roots/list",
			})
		case "tools/list":
			write(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "ping",
							"description": "Answer pong",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "root_info",
							"description": "Report client roots response",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "sample",
							"description": "Request a client sample",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				},
			})
		case "tools/call":
			var params struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if params.Name == "root_info" {
				if rootsResponse != "" {
					sendRoots(req.ID)
				} else {
					pendingRootsCall = append(json.RawMessage(nil), req.ID...)
				}
				continue
			}
			if params.Name == "sample" {
				pendingSamplingCall = append(json.RawMessage(nil), req.ID...)
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      "srv-sampling-1",
					"method":  "sampling/createMessage",
					"params": map[string]any{
						"messages": []any{
							map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": "summarize"}},
						},
						"systemPrompt":  "be concise",
						"maxTokens":     32,
						"stopSequences": []any{"END"},
					},
				})
				continue
			}
			reply(req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "pong"}},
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
	cleanup, err := registerMCPTools(context.Background(), empty, tools.NewRegistry(tools.NewJSONSchemaValidator()), nil)
	if err != nil {
		t.Fatalf("no mcp servers: %v", err)
	}
	cleanup()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.WorkspaceRoot = t.TempDir()
	cfg.MCP["demo"] = config.MCPServerConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestMCPWiringHelper$"},
		Env:     map[string]string{"AGENT_RUNTIME_CMD_MCP_HELPER": "1"},
		Timeout: 2 * time.Second,
	}
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	samplingProvider := &fakeSamplingProvider{content: "sampled answer"}
	cleanup, err = registerMCPTools(context.Background(), cfg, registry, newProviderSamplingHandler(samplingProvider, "sampling-model"))
	if err != nil {
		t.Fatalf("registerMCPTools: %v", err)
	}
	defer cleanup()
	for _, name := range []string{
		"mcp_demo_ping",
		"mcp_demo_root_info",
		"mcp_demo_sample",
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
		ID:        "call_root_info",
		Name:      "mcp_demo_root_info",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{})
	if res.IsError {
		t.Fatalf("root_info result = %+v", res)
	}
	var rootInfo struct {
		Advertised bool            `json:"advertised"`
		Response   json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal([]byte(res.Content), &rootInfo); err != nil {
		t.Fatalf("decode root_info %q: %v", res.Content, err)
	}
	if !rootInfo.Advertised {
		t.Fatal("MCP client did not advertise roots capability")
	}
	var rootList struct {
		Roots []mcp.Root `json:"roots"`
	}
	if err := json.Unmarshal(rootInfo.Response, &rootList); err != nil {
		t.Fatalf("decode roots/list response %s: %v", rootInfo.Response, err)
	}
	wantRoot, err := mcp.FileRoot(cfg.WorkspaceRoot, "workspace")
	if err != nil {
		t.Fatalf("FileRoot expected: %v", err)
	}
	if len(rootList.Roots) != 1 || rootList.Roots[0] != wantRoot {
		t.Fatalf("roots/list = %+v, want %+v", rootList.Roots, wantRoot)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_sample",
		Name:      "mcp_demo_sample",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{Timeout: 2 * time.Second})
	if res.IsError {
		t.Fatalf("sample result = %+v", res)
	}
	var samplingInfo struct {
		Advertised bool            `json:"advertised"`
		Response   json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal([]byte(res.Content), &samplingInfo); err != nil {
		t.Fatalf("decode sample info %q: %v", res.Content, err)
	}
	if !samplingInfo.Advertised {
		t.Fatal("MCP client did not advertise sampling capability")
	}
	var samplingResp mcp.SamplingResponse
	if err := json.Unmarshal(samplingInfo.Response, &samplingResp); err != nil {
		t.Fatalf("decode sampling response %s: %v", samplingInfo.Response, err)
	}
	if samplingResp.Role != "assistant" || samplingResp.Content.Type != "text" || samplingResp.Content.Text != "sampled answer" || samplingResp.Model != "sampling-model" || samplingResp.StopReason != "endTurn" {
		t.Fatalf("sampling response = %+v", samplingResp)
	}
	lastChat := samplingProvider.lastRequest()
	if lastChat.Model != "sampling-model" || len(lastChat.Messages) != 2 || lastChat.Messages[0].Role != "system" || lastChat.Messages[0].Content != "be concise" || lastChat.Messages[1].Content != "summarize" || lastChat.MaxOutputTokens != 32 || len(lastChat.StopSequences) != 1 || lastChat.StopSequences[0] != "END" {
		t.Fatalf("provider chat request = %+v", lastChat)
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
	if _, err := registerMCPTools(context.Background(), bad, tools.NewRegistry(tools.NewJSONSchemaValidator()), nil); err == nil {
		t.Fatal("registerMCPTools with missing command succeeded")
	}
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

type fakeSamplingProvider struct {
	content string
	mu      sync.Mutex
	req     provider.ChatRequest
	calls   int
}

func (p *fakeSamplingProvider) Name() string { return "fake" }

func (p *fakeSamplingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}

func (p *fakeSamplingProvider) Chat(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	p.mu.Lock()
	p.req = req
	p.calls++
	p.mu.Unlock()
	return provider.ChatResponse{
		Message:      domain.Message{Role: domain.RoleAssistant, Content: p.content},
		FinishReason: domain.FinishStop,
	}, nil
}

func (p *fakeSamplingProvider) ChatStream(ctx context.Context, req provider.ChatRequest, yield func(provider.StreamEvent) error) (provider.ChatResponse, error) {
	resp, err := p.Chat(ctx, req)
	if err != nil {
		return resp, err
	}
	if err := yield(provider.StreamEvent{Type: provider.StreamTextDelta, TextDelta: resp.Message.Content}); err != nil {
		return resp, err
	}
	_ = yield(provider.StreamEvent{Type: provider.StreamDone})
	return resp, nil
}

func (p *fakeSamplingProvider) lastRequest() provider.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.req
}
