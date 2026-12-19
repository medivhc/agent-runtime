package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// TestMCPHelperServer is not a real test: when re-executed with
// AGENT_RUNTIME_MCP_HELPER=1 it acts as a deterministic stdio MCP server.
func TestMCPHelperServer(t *testing.T) {
	if os.Getenv("AGENT_RUNTIME_MCP_HELPER") != "1" {
		return
	}
	runHelperServer()
	os.Exit(0)
}

func runHelperServer() {
	mode := os.Getenv("AGENT_RUNTIME_MCP_HELPER_MODE")
	if mode == "fail_init" {
		fmt.Fprintln(os.Stderr, "helper stderr: init exploded")
		<-time.After(2 * time.Second)
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), maxMessageBytes)
	var outMu sync.Mutex
	write := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		outMu.Lock()
		defer outMu.Unlock()
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	reply := func(id json.RawMessage, result any) {
		write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	replyErr := func(id json.RawMessage, code int, message string) {
		write(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error":   map[string]any{"code": code, "message": message},
		})
	}
	listCalls := 0
	rootsAdvertised := false
	rootsResponse := ""
	var pendingRootsCall json.RawMessage
	rootsPayload := func() map[string]any {
		return map[string]any{
			"content": []any{map[string]any{
				"type": "text",
				"text": fmt.Sprintf(`{"advertised":%t,"response":%s}`, rootsAdvertised, rootsResponse),
			}},
		}
	}
	samplingAdvertised := false
	samplingResponse := ""
	var pendingSamplingCall json.RawMessage
	samplingPayload := func() map[string]any {
		return map[string]any{
			"content": []any{map[string]any{
				"type": "text",
				"text": fmt.Sprintf(`{"advertised":%t,"response":%s}`, samplingAdvertised, samplingResponse),
			}},
		}
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if req.Method == "" {
			response := ""
			if len(req.Result) > 0 {
				response = string(req.Result)
			} else if len(req.Error) > 0 {
				response = string(req.Error)
			}
			if mode == "sampling" {
				samplingResponse = response
				if len(pendingSamplingCall) > 0 {
					reply(pendingSamplingCall, samplingPayload())
					pendingSamplingCall = nil
				}
			} else {
				rootsResponse = response
				if len(pendingRootsCall) > 0 {
					reply(pendingRootsCall, rootsPayload())
					pendingRootsCall = nil
				}
			}
			continue
		}
		switch req.Method {
		case "initialize":
			if mode == "bad_init" {
				replyErr(req.ID, -32000, "init refused")
				continue
			}
			caps := map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}}
			switch mode {
			case "no_tools":
				caps = map[string]any{}
			case "tools_only":
				caps = map[string]any{"tools": map[string]any{}}
			case "roots":
				caps = map[string]any{"tools": map[string]any{}}
				var params struct {
					Capabilities map[string]json.RawMessage `json:"capabilities"`
				}
				_ = json.Unmarshal(req.Params, &params)
				_, rootsAdvertised = params.Capabilities["roots"]
			case "sampling":
				caps = map[string]any{"tools": map[string]any{}}
				var params struct {
					Capabilities map[string]json.RawMessage `json:"capabilities"`
				}
				_ = json.Unmarshal(req.Params, &params)
				_, samplingAdvertised = params.Capabilities["sampling"]
			}
			reply(req.ID, map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    caps,
				"serverInfo":      map[string]any{"name": "helper", "version": "1.0"},
			})
		case "notifications/initialized":
			if mode == "roots" {
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      "srv-roots-1",
					"method":  "roots/list",
				})
			}
		case "tools/list":
			if mode == "roots" {
				reply(req.ID, map[string]any{
					"tools": []any{map[string]any{
						"name":        "show_roots",
						"description": "Return captured roots/list response",
						"inputSchema": map[string]any{"type": "object"},
					}},
				})
				continue
			}
			if mode == "sampling" {
				reply(req.ID, map[string]any{
					"tools": []any{map[string]any{
						"name":        "ask",
						"description": "Request a sample from the client",
						"inputSchema": map[string]any{"type": "object"},
					}},
				})
				continue
			}
			if mode == "catalog_refresh" {
				listCalls++
				switch listCalls {
				case 1:
					reply(req.ID, map[string]any{
						"tools": []any{map[string]any{
							"name":        "alpha",
							"description": "Initial alpha",
							"inputSchema": map[string]any{"type": "object"},
						}},
					})
				case 2:
					replyErr(req.ID, -32000, "refresh failed")
				default:
					reply(req.ID, map[string]any{
						"tools": []any{map[string]any{
							"name":        "beta",
							"description": "Refreshed beta",
							"inputSchema": map[string]any{"type": "object"},
						}},
					})
				}
				continue
			}
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == "loop_pagination" {
				reply(req.ID, map[string]any{
					"tools":      []any{map[string]any{"name": "echo", "inputSchema": map[string]any{"type": "object"}}},
					"nextCursor": "same",
				})
				continue
			}
			switch params.Cursor {
			case "":
				reply(req.ID, map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "echo",
							"description": "Echo arguments",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"message": map[string]any{"type": "string"},
								},
								"required":             []string{"message"},
								"additionalProperties": false,
							},
						},
						map[string]any{
							"name":        "fail",
							"description": "Return isError",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
					"nextCursor": "page-2",
				})
			case "page-2":
				reply(req.ID, map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "slow",
							"description": "Sleep before replying",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "structured",
							"description": "Structured content only",
							"inputSchema": nil,
						},
					},
				})
			default:
				replyErr(req.ID, -32602, "unknown cursor")
			}
		case "tools/call":
			var params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == "sampling" {
				if params.Name != "ask" {
					replyErr(req.ID, -32602, "unknown tool")
					continue
				}
				pendingSamplingCall = append(json.RawMessage(nil), req.ID...)
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      "srv-sampling-1",
					"method":  "sampling/createMessage",
					"params": map[string]any{
						"messages": []any{
							map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": "hello sample"}},
							map[string]any{"role": "assistant", "content": map[string]any{"type": "text", "text": "prior answer"}},
						},
						"systemPrompt":     "be brief",
						"includeContext":   "none",
						"maxTokens":        64,
						"temperature":      0.2,
						"stopSequences":    []any{"END", "STOP"},
						"modelPreferences": map[string]any{"hints": []any{map[string]any{"name": "ignored-model"}}},
						"metadata":         map[string]any{"trace": "t1"},
					},
				})
				continue
			}
			if mode == "roots" {
				if params.Name != "show_roots" {
					replyErr(req.ID, -32602, "unknown tool")
					continue
				}
				if rootsResponse != "" {
					reply(req.ID, rootsPayload())
				} else {
					pendingRootsCall = append(json.RawMessage(nil), req.ID...)
				}
				continue
			}
			if mode == "catalog_refresh" {
				switch params.Name {
				case "alpha", "beta":
					write(map[string]any{
						"jsonrpc": "2.0",
						"method":  "notifications/tools/list_changed",
					})
					reply(req.ID, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": params.Name + " ok"}},
					})
					continue
				}
			}
			switch params.Name {
			case "echo":
				reply(req.ID, map[string]any{
					"content": []any{
						map[string]any{"type": "text", "text": "echo:" + string(params.Arguments)},
					},
					"structuredContent": map[string]any{"server": "helper"},
				})
			case "fail":
				reply(req.ID, map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "boom"}},
					"isError": true,
				})
			case "structured":
				reply(req.ID, map[string]any{
					"content":           []any{},
					"structuredContent": map[string]any{"answer": 42},
				})
			case "slow":
				id := append(json.RawMessage(nil), req.ID...)
				go func() {
					time.Sleep(1500 * time.Millisecond)
					reply(id, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "late"}},
					})
				}()
			default:
				replyErr(req.ID, -32602, "unknown tool")
			}
		case "resources/list":
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == "loop_resource_pagination" {
				reply(req.ID, map[string]any{
					"resources":  []any{map[string]any{"uri": "file:///loop", "name": "loop"}},
					"nextCursor": "same",
				})
				continue
			}
			if mode == "duplicate_resource" {
				reply(req.ID, map[string]any{
					"resources": []any{
						map[string]any{"uri": "file:///dup", "name": "one"},
						map[string]any{"uri": "file:///dup", "name": "two"},
					},
				})
				continue
			}
			switch params.Cursor {
			case "":
				reply(req.ID, map[string]any{
					"resources": []any{
						map[string]any{
							"uri":         "file:///a.txt",
							"name":        "a.txt",
							"title":       "Alpha",
							"description": "First resource",
							"mimeType":    "text/plain",
							"size":        14,
						},
					},
					"nextCursor": "res-2",
				})
			case "res-2":
				reply(req.ID, map[string]any{
					"resources": []any{
						map[string]any{
							"uri":      "file:///b.bin",
							"name":     "b.bin",
							"mimeType": "application/octet-stream",
						},
					},
				})
			default:
				replyErr(req.ID, -32602, "unknown resource cursor")
			}
		case "resources/templates/list":
			if mode == "no_resource_templates" {
				replyErr(req.ID, -32601, "method not found")
				continue
			}
			reply(req.ID, map[string]any{
				"resourceTemplates": []any{
					map[string]any{
						"uriTemplate": "file:///{path}",
						"name":        "files",
						"description": "Read a file",
						"mimeType":    "text/plain",
					},
				},
			})
		case "resources/read":
			var params struct {
				URI string `json:"uri"`
			}
			_ = json.Unmarshal(req.Params, &params)
			switch params.URI {
			case "file:///a.txt":
				reply(req.ID, map[string]any{
					"contents": []any{map[string]any{
						"uri": "file:///a.txt", "mimeType": "text/plain", "text": "hello resource",
					}},
				})
			case "file:///b.bin":
				reply(req.ID, map[string]any{
					"contents": []any{map[string]any{
						"uri": "file:///b.bin", "mimeType": "application/octet-stream", "blob": "AAEC",
					}},
				})
			case "file:///multi":
				reply(req.ID, map[string]any{
					"contents": []any{
						map[string]any{"uri": "file:///multi", "mimeType": "text/plain", "text": "one"},
						map[string]any{"mimeType": "text/plain", "text": "two"},
					},
				})
			case "file:///empty":
				reply(req.ID, map[string]any{"contents": []any{}})
			case "file:///invalid-blob":
				reply(req.ID, map[string]any{
					"contents": []any{map[string]any{"uri": params.URI, "mimeType": "application/octet-stream", "blob": "%%%"}},
				})
			case "file:///both":
				reply(req.ID, map[string]any{
					"contents": []any{map[string]any{"uri": params.URI, "text": "x", "blob": "AAEC"}},
				})
			default:
				replyErr(req.ID, -32002, "resource not found")
			}
		case "prompts/list":
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == "loop_prompt_pagination" {
				reply(req.ID, map[string]any{
					"prompts":    []any{map[string]any{"name": "loop"}},
					"nextCursor": "same",
				})
				continue
			}
			if mode == "duplicate_prompt" {
				reply(req.ID, map[string]any{
					"prompts": []any{
						map[string]any{"name": "review"},
						map[string]any{"name": "review"},
					},
				})
				continue
			}
			switch params.Cursor {
			case "":
				reply(req.ID, map[string]any{
					"prompts": []any{
						map[string]any{
							"name":        "review",
							"title":       "Code Review",
							"description": "Review a file",
							"arguments": []any{
								map[string]any{"name": "path", "description": "File path", "required": true},
								map[string]any{"name": "tone", "description": "Review tone"},
							},
						},
					},
					"nextCursor": "prompt-2",
				})
			case "prompt-2":
				reply(req.ID, map[string]any{
					"prompts": []any{
						map[string]any{"name": "media", "description": "Media prompt"},
					},
				})
			default:
				replyErr(req.ID, -32602, "unknown prompt cursor")
			}
		case "prompts/get":
			var params struct {
				Name      string            `json:"name"`
				Arguments map[string]string `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &params)
			switch params.Name {
			case "review":
				reply(req.ID, map[string]any{
					"description": "Review a file",
					"messages": []any{
						map[string]any{"role": "user", "content": map[string]any{
							"type": "text", "text": "Please review " + params.Arguments["path"] + " (" + params.Arguments["tone"] + ")",
						}},
						map[string]any{"role": "assistant", "content": map[string]any{
							"type": "text", "text": "I will review.",
						}},
					},
				})
			case "media":
				reply(req.ID, map[string]any{
					"messages": []any{
						map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": "look"}},
						map[string]any{"role": "assistant", "content": map[string]any{
							"type": "image", "mimeType": "image/png", "data": "iVBORw0KGgo=",
						}},
						map[string]any{"role": "user", "content": map[string]any{
							"type": "resource", "resource": map[string]any{
								"uri": "file:///a.txt", "mimeType": "text/plain", "text": "embedded resource",
							},
						}},
						map[string]any{"role": "assistant", "content": map[string]any{
							"type": "resource", "resource": map[string]any{
								"uri": "file:///b.bin", "mimeType": "application/octet-stream", "blob": "AAEC",
							},
						}},
					},
				})
			case "empty":
				reply(req.ID, map[string]any{"description": "Nothing here", "messages": []any{}})
			case "missing":
				reply(req.ID, map[string]any{"messages": []any{map[string]any{"role": "user"}}})
			case "badrole":
				reply(req.ID, map[string]any{"messages": []any{map[string]any{
					"role": "", "content": map[string]any{"type": "text", "text": "x"},
				}}})
			default:
				replyErr(req.ID, -32602, "unknown prompt")
			}
		default:
			if len(req.ID) > 0 && string(req.ID) != "null" {
				replyErr(req.ID, -32601, "method not found")
			}
		}
	}
}

func helperConfig(t *testing.T, mode string, timeout time.Duration) ServerConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	env := map[string]string{"AGENT_RUNTIME_MCP_HELPER": "1"}
	if mode != "" {
		env["AGENT_RUNTIME_MCP_HELPER_MODE"] = mode
	}
	return ServerConfig{
		Name:    "helper",
		Command: exe,
		Args:    []string{"-test.run=^TestMCPHelperServer$"},
		Env:     env,
		Timeout: timeout,
	}
}

func TestConnectListAndCallTools(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}()
	if c.ProtocolVersion() != "2024-11-05" {
		t.Fatalf("protocol = %q", c.ProtocolVersion())
	}
	if info := c.ServerInfo(); info.Name != "helper" || info.Version != "1.0" {
		t.Fatalf("serverInfo = %+v", info)
	}
	if !c.SupportsTools() {
		t.Fatal("SupportsTools = false, want true")
	}
	if !c.SupportsResources() {
		t.Fatal("SupportsResources = false, want true")
	}
	if !c.SupportsPrompts() {
		t.Fatal("SupportsPrompts = false, want true")
	}

	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, info := range tools {
		names = append(names, info.Name)
	}
	want := []string{"echo", "fail", "slow", "structured"}
	if len(names) != len(want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("tools = %v, want %v", names, want)
		}
	}

	res, err := c.CallTool(context.Background(), "echo", json.RawMessage(`{"message":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	if res.IsError {
		t.Fatal("echo IsError = true")
	}
	if got := res.Text(); got != `echo:{"message":"hi"}` {
		t.Fatalf("echo text = %q", got)
	}
	if string(res.StructuredContent) != `{"server":"helper"}` {
		t.Fatalf("structuredContent = %s", res.StructuredContent)
	}

	res, err = c.CallTool(context.Background(), "fail", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool fail: %v", err)
	}
	if !res.IsError || res.Text() != "boom" {
		t.Fatalf("fail result = %+v text=%q", res, res.Text())
	}

	res, err = c.CallTool(context.Background(), "structured", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool structured: %v", err)
	}
	if got := res.Text(); got != `{"answer":42}` {
		t.Fatalf("structured text = %q", got)
	}

	resources, err := c.ListResources(context.Background())
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resources) != 2 || resources[0].URI != "file:///a.txt" || resources[0].Name != "a.txt" || resources[0].Size == nil || *resources[0].Size != 14 {
		t.Fatalf("resources = %+v", resources)
	}
	if resources[1].URI != "file:///b.bin" || resources[1].MIMEType != "application/octet-stream" {
		t.Fatalf("second resource = %+v", resources[1])
	}
	templates, err := c.ListResourceTemplates(context.Background())
	if err != nil {
		t.Fatalf("ListResourceTemplates: %v", err)
	}
	if len(templates) != 1 || templates[0].URITemplate != "file:///{path}" || templates[0].Name != "files" {
		t.Fatalf("templates = %+v", templates)
	}
	contents, err := c.ReadResource(context.Background(), "file:///a.txt")
	if err != nil {
		t.Fatalf("ReadResource a.txt: %v", err)
	}
	if len(contents) != 1 || contents[0].Text == nil || *contents[0].Text != "hello resource" {
		t.Fatalf("a.txt contents = %+v", contents)
	}
	contents, err = c.ReadResource(context.Background(), "file:///b.bin")
	if err != nil {
		t.Fatalf("ReadResource b.bin: %v", err)
	}
	if len(contents) != 1 || contents[0].Blob != "AAEC" {
		t.Fatalf("b.bin contents = %+v", contents)
	}
	contents, err = c.ReadResource(context.Background(), " file:///multi ")
	if err != nil {
		t.Fatalf("ReadResource multi: %v", err)
	}
	if len(contents) != 2 || contents[1].URI != "file:///multi" {
		t.Fatalf("multi contents = %+v", contents)
	}

	prompts, err := c.ListPrompts(context.Background())
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	if len(prompts) != 2 || prompts[0].Name != "review" || prompts[0].Title != "Code Review" || len(prompts[0].Arguments) != 2 || !prompts[0].Arguments[0].Required {
		t.Fatalf("prompts = %+v", prompts)
	}
	if prompts[1].Name != "media" {
		t.Fatalf("second prompt = %+v", prompts[1])
	}
	prompt, err := c.GetPrompt(context.Background(), "review", map[string]string{"path": "main.go", "tone": "brief"})
	if err != nil {
		t.Fatalf("GetPrompt review: %v", err)
	}
	if prompt.Description != "Review a file" || len(prompt.Messages) != 2 || prompt.Messages[0].Role != "user" || !containsAll(string(prompt.Messages[0].Content), "Please review main.go", "brief") {
		t.Fatalf("review prompt = %+v messages=%s", prompt, prompt.Messages[0].Content)
	}
}

func TestPromptErrorsAndOptions(t *testing.T) {
	toolsOnly, err := Connect(context.Background(), helperConfig(t, "tools_only", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect tools_only: %v", err)
	}
	defer toolsOnly.Close()
	if toolsOnly.SupportsPrompts() {
		t.Fatal("SupportsPrompts = true for tools-only server")
	}
	if prompts, err := toolsOnly.ListPrompts(context.Background()); err != nil || len(prompts) != 0 {
		t.Fatalf("ListPrompts tools_only = %v, %v", prompts, err)
	}
	if _, err := toolsOnly.GetPrompt(context.Background(), "review", nil); err == nil || !containsAll(err.Error(), "does not advertise prompts") {
		t.Fatalf("GetPrompt tools_only err = %v", err)
	}

	loop, err := Connect(context.Background(), helperConfig(t, "loop_prompt_pagination", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect loop_prompt_pagination: %v", err)
	}
	defer loop.Close()
	if _, err := loop.ListPrompts(context.Background()); err == nil || !containsAll(err.Error(), "repeated", "cursor") {
		t.Fatalf("loop ListPrompts err = %v, want repeated cursor", err)
	}

	dup, err := Connect(context.Background(), helperConfig(t, "duplicate_prompt", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect duplicate_prompt: %v", err)
	}
	defer dup.Close()
	if _, err := dup.ListPrompts(context.Background()); err == nil || !containsAll(err.Error(), "duplicate", "review") {
		t.Fatalf("duplicate ListPrompts err = %v", err)
	}

	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if _, err := c.GetPrompt(context.Background(), "  ", nil); err == nil || !containsAll(err.Error(), "prompt name is required") {
		t.Fatalf("GetPrompt empty name err = %v", err)
	}
	if _, err := c.GetPrompt(context.Background(), "review", map[string]string{" ": "x"}); err == nil || !containsAll(err.Error(), "argument name is required") {
		t.Fatalf("GetPrompt empty arg key err = %v", err)
	}
	if _, err := c.GetPrompt(context.Background(), "nope", nil); err == nil || !containsAll(err.Error(), "unknown prompt") {
		t.Fatalf("GetPrompt unknown err = %v", err)
	}
	for name, want := range map[string]string{
		"missing": "invalid content JSON",
		"badrole": "empty role",
	} {
		if _, err := c.GetPrompt(context.Background(), name, nil); err == nil || !containsAll(err.Error(), want) {
			t.Fatalf("GetPrompt %s err = %v, want %q", name, err, want)
		}
	}
	empty, err := c.GetPrompt(context.Background(), "empty", nil)
	if err != nil || empty.Description != "Nothing here" || empty.Messages == nil || len(empty.Messages) != 0 {
		t.Fatalf("GetPrompt empty = %+v, %v", empty, err)
	}
}

func TestResourceErrorsAndOptions(t *testing.T) {
	toolsOnly, err := Connect(context.Background(), helperConfig(t, "tools_only", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect tools_only: %v", err)
	}
	defer toolsOnly.Close()
	if toolsOnly.SupportsResources() {
		t.Fatal("SupportsResources = true for tools-only server")
	}
	if resources, err := toolsOnly.ListResources(context.Background()); err != nil || len(resources) != 0 {
		t.Fatalf("ListResources tools_only = %v, %v", resources, err)
	}
	if templates, err := toolsOnly.ListResourceTemplates(context.Background()); err != nil || len(templates) != 0 {
		t.Fatalf("ListResourceTemplates tools_only = %v, %v", templates, err)
	}
	if _, err := toolsOnly.ReadResource(context.Background(), "file:///a.txt"); err == nil || !containsAll(err.Error(), "does not advertise resources") {
		t.Fatalf("ReadResource tools_only err = %v", err)
	}

	loop, err := Connect(context.Background(), helperConfig(t, "loop_resource_pagination", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect loop_resource_pagination: %v", err)
	}
	defer loop.Close()
	if _, err := loop.ListResources(context.Background()); err == nil || !containsAll(err.Error(), "repeated", "cursor") {
		t.Fatalf("loop ListResources err = %v, want repeated cursor", err)
	}

	dup, err := Connect(context.Background(), helperConfig(t, "duplicate_resource", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect duplicate_resource: %v", err)
	}
	defer dup.Close()
	if _, err := dup.ListResources(context.Background()); err == nil || !containsAll(err.Error(), "duplicate", "file:///dup") {
		t.Fatalf("duplicate ListResources err = %v", err)
	}

	noTemplates, err := Connect(context.Background(), helperConfig(t, "no_resource_templates", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect no_resource_templates: %v", err)
	}
	defer noTemplates.Close()
	if templates, err := noTemplates.ListResourceTemplates(context.Background()); err != nil || len(templates) != 0 {
		t.Fatalf("ListResourceTemplates method-not-found = %v, %v", templates, err)
	}

	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if _, err := c.ReadResource(context.Background(), "  "); err == nil || !containsAll(err.Error(), "uri is required") {
		t.Fatalf("ReadResource empty uri err = %v", err)
	}
	if _, err := c.ReadResource(context.Background(), "file:///missing"); err == nil || !containsAll(err.Error(), "resource not found") {
		t.Fatalf("ReadResource missing err = %v", err)
	}
	for uri, want := range map[string]string{
		"file:///empty":        "no contents",
		"file:///invalid-blob": "base64",
		"file:///multi":        "",
		"file:///both":         "both text and blob",
	} {
		contents, err := c.ReadResource(context.Background(), uri)
		if want == "" {
			if err != nil || len(contents) != 2 {
				t.Fatalf("ReadResource %s = %+v, %v", uri, contents, err)
			}
			continue
		}
		if err == nil || !containsAll(err.Error(), want) {
			t.Fatalf("ReadResource %s err = %v, want %q", uri, err, want)
		}
	}
}

func TestCallToolConcurrentAndTimeout(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	slowCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.CallTool(slowCtx, "slow", json.RawMessage(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow call err = %v, want deadline exceeded", err)
	}

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			args := json.RawMessage(fmt.Sprintf(`{"message":"%d"}`, i))
			res, err := c.CallTool(context.Background(), "echo", args)
			if err != nil {
				errs <- err
				return
			}
			want := fmt.Sprintf(`echo:{"message":"%d"}`, i)
			if got := res.Text(); got != want {
				errs <- fmt.Errorf("echo %d = %q, want %q", i, got, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestConnectFailuresAndOptions(t *testing.T) {
	if _, err := Connect(context.Background(), ServerConfig{Name: "empty"}); err == nil {
		t.Fatal("Connect with empty command succeeded")
	}
	if _, err := Connect(context.Background(), helperConfig(t, "bad_init", 2*time.Second)); err == nil {
		t.Fatal("Connect with bad_init succeeded")
	}
	_, err := Connect(context.Background(), helperConfig(t, "fail_init", 150*time.Millisecond))
	if err == nil {
		t.Fatal("Connect with hanging fail_init succeeded")
	}
	if got := err.Error(); !containsAll(got, "initialize", "helper stderr: init exploded") {
		t.Fatalf("fail_init error = %q, want initialize + stderr tail", got)
	}

	noTools, err := Connect(context.Background(), helperConfig(t, "no_tools", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect no_tools: %v", err)
	}
	if noTools.SupportsTools() {
		t.Fatal("SupportsTools = true for empty capabilities")
	}
	if noTools.SupportsResources() {
		t.Fatal("SupportsResources = true for empty capabilities")
	}
	if noTools.SupportsPrompts() {
		t.Fatal("SupportsPrompts = true for empty capabilities")
	}
	tools, err := noTools.ListTools(context.Background())
	if err != nil || len(tools) != 0 {
		t.Fatalf("ListTools no_tools = %v, %v", tools, err)
	}
	_ = noTools.Close()

	loop, err := Connect(context.Background(), helperConfig(t, "loop_pagination", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect loop_pagination: %v", err)
	}
	defer loop.Close()
	if _, err := loop.ListTools(context.Background()); err == nil || !containsAll(err.Error(), "repeated", "cursor") {
		t.Fatalf("ListTools loop err = %v, want repeated cursor", err)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, part := range parts {
		found := false
		for i := 0; i+len(part) <= len(s); i++ {
			if s[i:i+len(part)] == part {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
