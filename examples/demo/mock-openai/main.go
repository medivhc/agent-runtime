// Command mock-openai is a deterministic OpenAI-compatible Chat Completions
// server used by the end-to-end demo. It never contacts a real model.
//
// Four scenarios are supported:
//
//	write      - write hello.txt, then summarize (default)
//	sandbox    - write hello.txt, run `ls`, attempt a denied `rm`, then summarize
//	credential - write hello.txt, exercise http_request credential injection,
//	             scope denial, unknown-credential fail-closed and private-target
//	             denial against -target-url, then summarize
//	mcp        - write hello.txt, call the acceptance stdio MCP tools ping and
//	             fail plus resource helpers list_resources/read_resource,
//	             prompt helpers list_prompts/get_prompt, then trigger a
//	             list_changed catalog swap (mutate -> fresh -> removed mutate),
//	             then call the roots helper to inspect the client roots/list
//	             response, then summarize
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type chatRequest struct {
	Model    string        `json:"model"`
	Stream   bool          `json:"stream"`
	Messages []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []toolCall      `json:"tool_calls"`
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type delta struct {
	Role      string     `json:"role,omitempty"`
	Content   string     `json:"content,omitempty"`
	ToolCalls []toolCall `json:"tool_calls,omitempty"`
}

type choice struct {
	Index        int          `json:"index"`
	Delta        delta        `json:"delta,omitempty"`
	Message      *chatMessage `json:"message,omitempty"`
	FinishReason string       `json:"finish_reason,omitempty"`
}

type chunk struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Model   string   `json:"model"`
	Choices []choice `json:"choices"`
	Usage   *usage   `json:"usage,omitempty"`
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

const (
	responseID     = "chatcmpl-agent-runtime-demo"
	toolCallID     = "call_demo_1"
	fileContent    = "hello from agent-runtime demo\n"
	writeText      = "已写入 hello.txt（agent-runtime demo），并已通过 write_file 工具落盘。"
	sandboxText    = "hello.txt 已写入，`ls` 显示它就在工作区；未授权的 `rm` 被沙箱拒绝，文件仍然存在。"
	credentialText = "hello.txt 已写入；带凭据的 http_request 由运行时注入请求头并成功，越权路径、未知凭据和未授权的内网目标均被拒绝。"
	mcpText        = "hello.txt 已写入；MCP 工具 mcp_acceptance_ping 返回 pong，mcp_acceptance_fail 的 isError 已归一化为 error 结果；resources/list 与 read_resource（文本 + 二进制 blob）均可读取；prompts/list 与 get_prompt（参数替换 + 图片/嵌入资源渲染）均可用；notifications/tools/list_changed 刷新后新增 mcp_acceptance_fresh，已移除的 mcp_acceptance_mutate 返回 unknown_tool。"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7420", "listen address")
	failFirst := flag.Int("fail-first", 0, "return 500 for the first N requests (demonstrates retries)")
	scenario := flag.String("scenario", "write", "demo scenario: write | sandbox | credential")
	targetURL := flag.String("target-url", "http://127.0.0.1:17422", "mock credential target base URL for scenario credential")
	delay := flag.Duration("delay", 0, "delay each completion so clients can cancel or crash mid-turn")
	verbose := flag.Bool("verbose", true, "log each model request")
	flag.Parse()

	var requests atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"object": "list",
			"data": []map[string]string{{
				"id": "demo-model", "object": "model", "owned_by": "agent-runtime",
			}},
		})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if *delay > 0 {
			// Honor client cancellation: a cancelled turn closes the request
			// context and unblocks immediately.
			select {
			case <-time.After(*delay):
			case <-r.Context().Done():
				return
			}
		}
		if n <= int64(*failFirst) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"mock transient failure","type":"server_error"}}`))
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":{"message":"invalid JSON request"}}`, http.StatusBadRequest)
			return
		}
		// Count tool results produced by the *current* turn only: a multi-turn
		// session carries earlier tool results in its history, so stop at the
		// last user message.
		toolCount := 0
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				break
			}
			if req.Messages[i].Role == "tool" {
				toolCount++
			}
		}
		if *verbose {
			log.Printf("request #%d model=%s stream=%v messages=%d tool_results=%d scenario=%s",
				n, req.Model, req.Stream, len(req.Messages), toolCount, *scenario)
		}
		if req.Stream {
			serveStream(w, req.Model, *scenario, toolCount, strings.TrimRight(*targetURL, "/"))
			return
		}
		serveJSON(w, req.Model, *scenario, toolCount, strings.TrimRight(*targetURL, "/"))
	})

	log.Printf("mock OpenAI provider listening on http://%s/v1 (model demo-model, scenario %s)", *addr, *scenario)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatal(err)
	}
}

func serveJSON(w http.ResponseWriter, model, scenario string, toolCount int, targetURL string) {
	msg := chatMessage{Role: "assistant", Content: mustRaw(finalText(scenario))}
	finish := "stop"
	if call, ok := nextCall(scenario, toolCount, targetURL); ok {
		msg.Content = mustRaw("")
		msg.ToolCalls = []toolCall{call}
		finish = "tool_calls"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      responseID,
		"object":  "chat.completion",
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
		"usage":   usage{PromptTokens: 24, CompletionTokens: 12, TotalTokens: 36},
	})
}

func serveStream(w http.ResponseWriter, model, scenario string, toolCount int, targetURL string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	emit := func(c chunk) bool {
		b, err := json.Marshal(c)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	base := func(c choice) chunk {
		return chunk{ID: responseID, Object: "chat.completion.chunk", Model: model, Choices: []choice{c}}
	}

	if call, ok := nextCall(scenario, toolCount, targetURL); ok {
		// Split the arguments across two deltas so the provider's SSE
		// aggregation logic is exercised by the demo.
		half := len(call.Function.Arguments) / 2
		first := call
		first.Function.Arguments = call.Function.Arguments[:half]
		second := toolCall{ID: "", Type: "function"}
		second.Function.Name = ""
		second.Function.Arguments = call.Function.Arguments[half:]

		if !emit(base(choice{Delta: delta{Role: "assistant"}})) {
			return
		}
		if !emit(base(choice{Delta: delta{ToolCalls: []toolCall{first}}})) {
			return
		}
		if !emit(base(choice{Delta: delta{ToolCalls: []toolCall{second}}})) {
			return
		}
		if !emit(base(choice{FinishReason: "tool_calls"})) {
			return
		}
	} else {
		for _, part := range splitText(finalText(scenario)) {
			if !emit(base(choice{Delta: delta{Content: part}})) {
				return
			}
		}
		if !emit(base(choice{FinishReason: "stop"})) {
			return
		}
		u := usage{PromptTokens: 32, CompletionTokens: 16, TotalTokens: 48}
		if !emit(chunk{ID: responseID, Object: "chat.completion.chunk", Model: model, Usage: &u}) {
			return
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func nextCall(scenario string, toolCount int, targetURL string) (toolCall, bool) {
	switch scenario {
	case "credential":
		switch toolCount {
		case 0:
			return writeFileCall(), true
		case 1:
			return httpRequestCall("call_cred_allowed", targetURL+"/v1/allowed", "acceptance-api"), true
		case 2:
			return httpRequestCall("call_cred_forbidden", targetURL+"/v1/forbidden", "acceptance-api"), true
		case 3:
			return httpRequestCall("call_cred_missing", targetURL+"/v1/allowed", "acceptance-missing"), true
		case 4:
			return httpRequestCall("call_cred_private", targetURL+"/v1/allowed", ""), true
		}
	case "sandbox":
		switch toolCount {
		case 0:
			return writeFileCall(), true
		case 1:
			return commandCall("call_demo_2", []string{"ls", "-1"}), true
		case 2:
			// `rm` is intentionally not in the demo allowlist. The call must
			// be denied before any process runs.
			return commandCall("call_demo_3", []string{"rm", "-rf", "hello.txt"}), true
		}
	case "mcp":
		switch toolCount {
		case 0:
			return writeFileCall(), true
		case 1:
			return mcpToolCall("call_mcp_ping", "mcp_acceptance_ping", map[string]any{"message": "hello-mcp"}), true
		case 2:
			return mcpToolCall("call_mcp_fail", "mcp_acceptance_fail", map[string]any{}), true
		case 3:
			return mcpToolCall("call_mcp_list_resources", "mcp_acceptance_list_resources", map[string]any{}), true
		case 4:
			return mcpToolCall("call_mcp_read_resource", "mcp_acceptance_read_resource", map[string]any{"uri": "acceptance://greeting"}), true
		case 5:
			return mcpToolCall("call_mcp_list_prompts", "mcp_acceptance_list_prompts", map[string]any{}), true
		case 6:
			return mcpToolCall("call_mcp_get_prompt_review", "mcp_acceptance_get_prompt", map[string]any{
				"name":      "review",
				"arguments": map[string]any{"path": "hello.txt", "tone": "brief"},
			}), true
		case 7:
			return mcpToolCall("call_mcp_get_prompt_media", "mcp_acceptance_get_prompt", map[string]any{"name": "media"}), true
		case 8:
			return mcpToolCall("call_mcp_mutate", "mcp_acceptance_mutate", map[string]any{}), true
		case 9:
			return mcpToolCall("call_mcp_fresh", "mcp_acceptance_fresh", map[string]any{}), true
		case 10:
			return mcpToolCall("call_mcp_mutate_again", "mcp_acceptance_mutate", map[string]any{}), true
		case 11:
			return mcpToolCall("call_mcp_list_resources_after", "mcp_acceptance_list_resources", map[string]any{}), true
		case 12:
			return mcpToolCall("call_mcp_roots", "mcp_acceptance_roots", map[string]any{}), true
		}
	default:
		if toolCount == 0 {
			return writeFileCall(), true
		}
	}
	return toolCall{}, false
}

func finalText(scenario string) string {
	switch scenario {
	case "sandbox":
		return sandboxText
	case "credential":
		return credentialText
	case "mcp":
		return mcpText
	}
	return writeText
}

func splitText(s string) []string {
	runes := []rune(s)
	if len(runes) <= 6 {
		return []string{s}
	}
	a := len(runes) / 3
	b := 2 * len(runes) / 3
	return []string{string(runes[:a]), string(runes[a:b]), string(runes[b:])}
}

func writeFileCall() toolCall {
	call := toolCall{ID: toolCallID, Type: "function"}
	call.Function.Name = "write_file"
	call.Function.Arguments = `{"path":"hello.txt","content":` + strconvQuote(fileContent) + `}`
	return call
}

func commandCall(id string, argv []string) toolCall {
	call := toolCall{ID: id, Type: "function"}
	call.Function.Name = "run_command"
	payload, _ := json.Marshal(map[string]any{"argv": argv})
	call.Function.Arguments = string(payload)
	return call
}

func mcpToolCall(id, name string, args map[string]any) toolCall {
	call := toolCall{ID: id, Type: "function"}
	call.Function.Name = name
	raw, _ := json.Marshal(args)
	call.Function.Arguments = string(raw)
	return call
}

func httpRequestCall(id, url, credential string) toolCall {
	call := toolCall{ID: id, Type: "function"}
	call.Function.Name = "http_request"
	payload := map[string]any{"method": "GET", "url": url}
	if credential != "" {
		payload["credential"] = credential
	}
	raw, _ := json.Marshal(payload)
	call.Function.Arguments = string(raw)
	return call
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func mustRaw(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
