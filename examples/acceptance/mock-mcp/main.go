// Command mock-mcp is a deterministic stdio MCP (Model Context Protocol)
// server used by the acceptance harness. It speaks newline-delimited JSON-RPC
// 2.0 on stdin/stdout and exposes:
//
//	ping - echoes "pong:<message>" as text content
//	fail - returns isError=true with text content "remote boom"
//	resources/list + resources/templates/list - one text/blob resource and template
//	resources/read - "acceptance://greeting" returns text + base64 blob contents
//
// It advertises both tools and resources capabilities, never contacts the
// network and exits when stdin closes.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	write := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	reply := func(id json.RawMessage, result any) {
		write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	failRPC := func(id json.RawMessage, code int, message string) {
		write(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": rpcError{Code: code, Message: message},
		})
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		isNotification := len(req.ID) == 0 || string(req.ID) == "null"
		switch req.Method {
		case "initialize":
			if !isNotification {
				reply(req.ID, map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities": map[string]any{
						"tools":     map[string]any{},
						"resources": map[string]any{},
					},
					"serverInfo": map[string]any{"name": "acceptance-mock-mcp", "version": "1"},
				})
			}
		case "notifications/initialized":
			// notification: no response
		case "tools/list":
			if !isNotification {
				reply(req.ID, map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "ping",
							"description": "Acceptance ping",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"message": map[string]any{"type": "string"},
								},
							},
						},
						map[string]any{
							"name":        "fail",
							"description": "Acceptance remote failure",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				})
			}
		case "tools/call":
			var call struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if !isNotification {
				if err := json.Unmarshal(req.Params, &call); err != nil {
					failRPC(req.ID, -32602, "invalid params")
					continue
				}
				switch call.Name {
				case "ping":
					var args struct {
						Message string `json:"message"`
					}
					if len(call.Arguments) > 0 && string(call.Arguments) != "null" {
						if err := json.Unmarshal(call.Arguments, &args); err != nil {
							failRPC(req.ID, -32602, "invalid arguments")
							continue
						}
					}
					msg := strings.TrimSpace(args.Message)
					if msg == "" {
						msg = "ok"
					}
					reply(req.ID, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "pong:" + msg}},
					})
				case "fail":
					reply(req.ID, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "remote boom"}},
						"isError": true,
					})
				default:
					failRPC(req.ID, -32601, fmt.Sprintf("unknown tool %q", call.Name))
				}
			}
		case "resources/list":
			if !isNotification {
				reply(req.ID, map[string]any{
					"resources": []any{
						map[string]any{
							"uri":         "acceptance://greeting",
							"name":        "greeting",
							"title":       "Acceptance greeting",
							"description": "Text and binary resource fixture",
							"mimeType":    "text/plain",
						},
					},
				})
			}
		case "resources/templates/list":
			if !isNotification {
				reply(req.ID, map[string]any{
					"resourceTemplates": []any{
						map[string]any{
							"uriTemplate": "acceptance://{name}",
							"name":        "acceptance-resource",
							"description": "Acceptance resource template",
							"mimeType":    "text/plain",
						},
					},
				})
			}
		case "resources/read":
			if !isNotification {
				var params struct {
					URI string `json:"uri"`
				}
				if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
					failRPC(req.ID, -32602, "invalid params: uri is required")
					continue
				}
				if params.URI != "acceptance://greeting" {
					failRPC(req.ID, -32602, fmt.Sprintf("unknown resource %q", params.URI))
					continue
				}
				reply(req.ID, map[string]any{
					"contents": []any{
						map[string]any{
							"uri":      "acceptance://greeting",
							"mimeType": "text/plain",
							"text":     "hello resource",
						},
						map[string]any{
							"uri":      "acceptance://greeting/blob",
							"mimeType": "application/octet-stream",
							"blob":     "AAECAw==",
						},
					},
				})
			}
		default:
			if !isNotification {
				failRPC(req.ID, -32601, fmt.Sprintf("method %q not found", req.Method))
			}
		}
	}
}
