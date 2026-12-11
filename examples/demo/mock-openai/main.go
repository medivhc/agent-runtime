// Command mock-openai is a deterministic OpenAI-compatible Chat Completions
// server used by the end-to-end demo. It never contacts a real model: the
// first call asks the runtime to write a file, and the second call summarizes
// the tool result.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sync/atomic"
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
	responseID  = "chatcmpl-agent-runtime-demo"
	toolCallID  = "call_demo_1"
	fileContent = "hello from agent-runtime demo\n"
	finalText   = "已写入 hello.txt（agent-runtime demo），并已通过 write_file 工具落盘。"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7420", "listen address")
	failFirst := flag.Int("fail-first", 0, "return 500 for the first N requests (demonstrates retries)")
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
		hasToolResult := false
		for _, m := range req.Messages {
			if m.Role == "tool" {
				hasToolResult = true
			}
		}
		if *verbose {
			log.Printf("request #%d model=%s stream=%v messages=%d tool_result=%v",
				n, req.Model, req.Stream, len(req.Messages), hasToolResult)
		}
		if req.Stream {
			serveStream(w, req.Model, hasToolResult)
			return
		}
		serveJSON(w, req.Model, hasToolResult)
	})

	log.Printf("mock OpenAI provider listening on http://%s/v1 (model demo-model)", *addr)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatal(err)
	}
}

func serveJSON(w http.ResponseWriter, model string, hasToolResult bool) {
	msg := chatMessage{Role: "assistant", Content: mustRaw(finalText)}
	finish := "stop"
	if !hasToolResult {
		call := demoCall()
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

func serveStream(w http.ResponseWriter, model string, hasToolResult bool) {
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

	if !hasToolResult {
		call := demoCall()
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
		for _, part := range []string{"已写入 ", "hello.txt", "（agent-runtime demo）。"} {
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

func demoCall() toolCall {
	call := toolCall{ID: toolCallID, Type: "function"}
	call.Function.Name = "write_file"
	call.Function.Arguments = `{"path":"hello.txt","content":` + strconvQuote(fileContent) + `}`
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
