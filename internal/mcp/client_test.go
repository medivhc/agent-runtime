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
	for scanner.Scan() {
		line := scanner.Bytes()
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			if mode == "bad_init" {
				replyErr(req.ID, -32000, "init refused")
				continue
			}
			caps := map[string]any{"tools": map[string]any{}}
			if mode == "no_tools" {
				caps = map[string]any{}
			}
			reply(req.ID, map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    caps,
				"serverInfo":      map[string]any{"name": "helper", "version": "1.0"},
			})
		case "notifications/initialized":
			// Notification: no response.
		case "tools/list":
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
