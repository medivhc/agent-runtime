// Command mock-mcp is a deterministic stdio MCP (Model Context Protocol)
// server used by the acceptance harness. It speaks newline-delimited JSON-RPC
// 2.0 on stdin/stdout and exposes:
//
//	ping - echoes "pong:<message>" as text content
//	fail - returns isError=true with text content "remote boom"
//	resources/list + resources/templates/list - one text/blob resource and template
//	resources/read - "acceptance://greeting" returns text + base64 blob contents
//	prompts/list - two prompt templates (review with arguments, media)
//	prompts/get - renders review text or media/image/embedded-blob messages
//	mutate tool - emits notifications/tools/list_changed and swaps tools/list
//	              from ping/fail/mutate to ping/fresh once the refresh is served
//	roots tool - reports whether initialize advertised client roots and the
//	             client's roots/list response for the configured workspace root
//
// It advertises tools, resources and prompts capabilities, asks the client for
// roots/list after initialization, never contacts the network and exits when
// stdin closes.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var writeMu sync.Mutex
	write := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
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

	var stateMu sync.Mutex
	catalogVersion := 1
	toolsListServed := 0
	toolsListDone := make(chan struct{}, 4)

	var rootsMu sync.Mutex
	rootsAdvertised := false
	rootsListChanged := false
	rootsRequested := false
	var rootsResponse json.RawMessage
	rootsDone := make(chan struct{})
	rootsOnce := sync.Once{}
	markRootsDone := func() { rootsOnce.Do(func() { close(rootsDone) }) }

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
		if strings.TrimSpace(req.Method) == "" {
			// Response to a server-initiated request (roots/list).
			if strings.TrimSpace(string(req.ID)) == "9001" {
				rootsMu.Lock()
				switch {
				case len(req.Result) > 0:
					rootsResponse = append(json.RawMessage(nil), req.Result...)
				case len(req.Error) > 0:
					rootsResponse = append(json.RawMessage(nil), req.Error...)
				default:
					rootsResponse = json.RawMessage(`{}`)
				}
				rootsMu.Unlock()
				markRootsDone()
			}
			continue
		}
		switch req.Method {
		case "initialize":
			var initParams struct {
				Capabilities map[string]json.RawMessage `json:"capabilities"`
			}
			if len(req.Params) > 0 {
				_ = json.Unmarshal(req.Params, &initParams)
			}
			if raw, ok := initParams.Capabilities["roots"]; ok {
				var rootsCap struct {
					ListChanged bool `json:"listChanged"`
				}
				_ = json.Unmarshal(raw, &rootsCap)
				rootsMu.Lock()
				rootsAdvertised = true
				rootsListChanged = rootsCap.ListChanged
				rootsMu.Unlock()
			}
			if !isNotification {
				reply(req.ID, map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities": map[string]any{
						"tools":     map[string]any{},
						"resources": map[string]any{},
						"prompts":   map[string]any{},
					},
					"serverInfo": map[string]any{"name": "acceptance-mock-mcp", "version": "1"},
				})
			}
		case "notifications/initialized":
			// Notification: no response. Ask the client for its configured
			// roots once the session is initialized.
			rootsMu.Lock()
			sendRoots := !rootsRequested
			rootsRequested = true
			rootsMu.Unlock()
			if sendRoots {
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      9001,
					"method":  "roots/list",
				})
			}
		case "tools/list":
			if !isNotification {
				stateMu.Lock()
				version := catalogVersion
				stateMu.Unlock()
				tools := []any{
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
					map[string]any{
						"name":        "mutate",
						"description": "Trigger notifications/tools/list_changed catalog swap",
						"inputSchema": map[string]any{"type": "object"},
					},
					map[string]any{
						"name":        "roots",
						"description": "Report advertised client roots and roots/list response",
						"inputSchema": map[string]any{"type": "object"},
					},
				}
				if version >= 2 {
					tools = []any{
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
							"name":        "fresh",
							"description": "Acceptance tool added by catalog refresh",
							"inputSchema": map[string]any{"type": "object"},
						},
						map[string]any{
							"name":        "roots",
							"description": "Report advertised client roots and roots/list response",
							"inputSchema": map[string]any{"type": "object"},
						},
					}
				}
				reply(req.ID, map[string]any{"tools": tools})
				stateMu.Lock()
				if version > toolsListServed {
					toolsListServed = version
				}
				stateMu.Unlock()
				select {
				case toolsListDone <- struct{}{}:
				default:
				}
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
				case "mutate":
					stateMu.Lock()
					already := catalogVersion >= 2
					if !already {
						catalogVersion = 2
					}
					stateMu.Unlock()
					if already {
						failRPC(req.ID, -32601, "catalog already mutated")
						continue
					}
					idCopy := append(json.RawMessage(nil), req.ID...)
					write(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"})
					go func() {
						timer := time.NewTimer(2 * time.Second)
						defer timer.Stop()
						for {
							stateMu.Lock()
							served := toolsListServed
							stateMu.Unlock()
							if served >= 2 {
								break
							}
							select {
							case <-toolsListDone:
							case <-timer.C:
								reply(idCopy, map[string]any{
									"content": []any{map[string]any{"type": "text", "text": "catalog mutate timed out waiting for tools/list refresh"}},
								})
								return
							}
						}
						// Give the runtime worker a moment to atomically swap
						// the registry after receiving the refreshed tools/list.
						time.Sleep(100 * time.Millisecond)
						reply(idCopy, map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "catalog mutated"}},
						})
					}()
				case "fresh":
					reply(req.ID, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "fresh ok"}},
					})
				case "roots":
					select {
					case <-rootsDone:
					case <-time.After(2 * time.Second):
						reply(req.ID, map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "roots/list timed out"}},
							"isError": true,
						})
						continue
					}
					rootsMu.Lock()
					payload, _ := json.Marshal(map[string]any{
						"advertised":  rootsAdvertised,
						"listChanged": rootsListChanged,
						"response":    rootsResponse,
					})
					rootsMu.Unlock()
					reply(req.ID, map[string]any{
						"content": []any{map[string]any{"type": "text", "text": string(payload)}},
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
		case "prompts/list":
			if !isNotification {
				reply(req.ID, map[string]any{
					"prompts": []any{
						map[string]any{
							"name":        "review",
							"title":       "Review a file",
							"description": "Acceptance review prompt",
							"arguments": []any{
								map[string]any{"name": "path", "description": "Workspace file path", "required": true},
								map[string]any{"name": "tone", "description": "Review tone", "required": false},
							},
						},
						map[string]any{
							"name":        "media",
							"description": "Acceptance media prompt",
						},
					},
				})
			}
		case "prompts/get":
			if !isNotification {
				var params struct {
					Name      string            `json:"name"`
					Arguments map[string]string `json:"arguments"`
				}
				if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
					failRPC(req.ID, -32602, "invalid params: name is required")
					continue
				}
				switch params.Name {
				case "review":
					path := strings.TrimSpace(params.Arguments["path"])
					if path == "" {
						failRPC(req.ID, -32602, "invalid params: path is required")
						continue
					}
					tone := strings.TrimSpace(params.Arguments["tone"])
					if tone == "" {
						tone = "neutral"
					}
					reply(req.ID, map[string]any{
						"description": "Review a file",
						"messages": []any{
							map[string]any{
								"role":    "user",
								"content": map[string]any{"type": "text", "text": fmt.Sprintf("Please review %s (%s)", path, tone)},
							},
							map[string]any{
								"role":    "assistant",
								"content": map[string]any{"type": "text", "text": "I will review."},
							},
						},
					})
				case "media":
					reply(req.ID, map[string]any{
						"description": "Media prompt",
						"messages": []any{
							map[string]any{
								"role":    "user",
								"content": map[string]any{"type": "text", "text": "look"},
							},
							map[string]any{
								"role": "assistant",
								"content": map[string]any{
									"type":     "image",
									"mimeType": "image/png",
									"data":     "iVBORw0KGgo=",
								},
							},
							map[string]any{
								"role": "user",
								"content": map[string]any{
									"type": "resource",
									"resource": map[string]any{
										"uri":      "acceptance://greeting/blob",
										"mimeType": "application/octet-stream",
										"blob":     "AAECAw==",
									},
								},
							},
						},
					})
				default:
					failRPC(req.ID, -32602, fmt.Sprintf("unknown prompt %q", params.Name))
				}
			}
		default:
			if !isNotification {
				failRPC(req.ID, -32601, fmt.Sprintf("method %q not found", req.Method))
			}
		}
	}
}
