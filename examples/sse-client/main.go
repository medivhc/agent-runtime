// Command sse-client is a dependency-free reference client for the
// agent-runtime SSE API.
//
// It creates a session, subscribes to /v1/sessions/{id}/events, submits a turn,
// and prints the streamed events until turn.finished. It then reads the
// persisted messages so the same code path also works after a dropped stream.
//
// Run it against a live server:
//
//	go run ./examples/sse-client -base http://127.0.0.1:7419 -workspace /tmp/ws
//
// Or use examples/sse-client/run.sh to start a local mock stack automatically.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxBodyRead = 4 << 20

type apiError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
}

func (e *apiError) Error() string {
	if e == nil {
		return "<nil>"
	}
	prefix := ""
	if e.StatusCode != 0 {
		prefix = fmt.Sprintf("HTTP %d: ", e.StatusCode)
	}
	return fmt.Sprintf("%s%s: %s (retryable=%t)", prefix, e.Code, e.Message, e.Retryable)
}

func decodeAPIError(status int, body []byte) *apiError {
	var envelope struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil {
		envelope.Error.StatusCode = status
		return envelope.Error
	}
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = http.StatusText(status)
	}
	return &apiError{StatusCode: status, Code: fmt.Sprintf("http_%d", status), Message: message}
}

type client struct {
	base  string
	token string
	http  *http.Client
}

func (c *client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		payload, err = json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
	if err != nil {
		return fmt.Errorf("read %s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeAPIError(resp.StatusCode, body)
	}
	if out != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

func (c *client) openEvents(ctx context.Context, sessionID string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v1/sessions/"+sessionID+"/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("open events: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
		return nil, decodeAPIError(resp.StatusCode, body)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		defer resp.Body.Close()
		return nil, fmt.Errorf("open events: unexpected Content-Type %q", contentType)
	}
	return resp.Body, nil
}

// sseEvent is one dispatched SSE event. Multi-line data fields are joined with
// "\n", matching the SSE specification.
type sseEvent struct {
	Name string
	Data string
}

// readSSE parses an event stream. emit returns stop=true after the terminal
// event; comments (": keepalive") and unknown fields are ignored.
func readSSE(r io.Reader, emit func(sseEvent) (stop bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)

	var (
		name string
		data []string
	)
	dispatch := func() (bool, error) {
		if name == "" && len(data) == 0 {
			return false, nil
		}
		event := sseEvent{Name: name, Data: strings.Join(data, "\n")}
		if event.Name == "" {
			event.Name = "message"
		}
		name = ""
		data = nil
		return emit(event)
	}

	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			stop, err := dispatch()
			if err != nil || stop {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // keepalive or other comment
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			data = append(data, value)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	// A well-behaved server terminates every event with a blank line. Dispatch
	// a trailing event anyway so a truncated final record is not lost.
	_, err := dispatch()
	return err
}

type eventData struct {
	TurnID       string `json:"turn_id"`
	Status       string `json:"status"`
	Text         string `json:"text"`
	Name         string `json:"name"`
	ToolCallID   string `json:"tool_call_id"`
	FinishReason string `json:"finish_reason"`
	ErrorCode    string `json:"error_code"`
}

type streamResult struct {
	Status       string
	FinishReason string
	ErrorCode    string
	Text         string
}

// consumeEvents reads until the target turn finishes. Events for other turns
// and keepalive comments are ignored.
func consumeEvents(ctx context.Context, r io.Reader, turnID string, out io.Writer) (streamResult, error) {
	var (
		result streamResult
		done   bool
	)
	err := readSSE(r, func(event sseEvent) (bool, error) {
		var data eventData
		if err := json.Unmarshal([]byte(event.Data), &data); err != nil {
			return false, fmt.Errorf("decode %s event: %w", event.Name, err)
		}
		if data.TurnID != "" && turnID != "" && data.TurnID != turnID {
			return false, nil
		}

		switch event.Name {
		case "turn.started":
			fmt.Fprintf(out, "\n[turn.started] status=%s\n", data.Status)
		case "message.delta":
			result.Text += data.Text
			fmt.Fprint(out, data.Text)
		case "tool.started":
			fmt.Fprintf(out, "\n[tool.started] %s %s\n", data.Name, data.ToolCallID)
		case "tool.finished":
			fmt.Fprintf(out, "[tool.finished] %s %s\n", data.Name, data.Status)
		case "turn.finished":
			// POST /cancel also broadcasts a summary event without turn_id.
			if data.TurnID == "" && turnID != "" {
				return false, nil
			}
			result.Status = data.Status
			result.FinishReason = data.FinishReason
			result.ErrorCode = data.ErrorCode
			done = true
			fmt.Fprintf(out, "\n[turn.finished] status=%s finish_reason=%s error_code=%s\n",
				result.Status, result.FinishReason, result.ErrorCode)
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, err
	}
	if !done {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, errors.New("event stream ended before turn finished")
	}
	return result, nil
}

type message struct {
	Seq        int64  `json:"seq"`
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

func (c *client) messages(ctx context.Context, sessionID string, afterSeq int64) ([]message, error) {
	var response struct {
		Messages []message `json:"messages"`
	}
	path := fmt.Sprintf("/v1/sessions/%s/messages?after_seq=%d", sessionID, afterSeq)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	return response.Messages, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sse-client:", err)
		os.Exit(1)
	}
}

func run() error {
	base := flag.String("base", "http://127.0.0.1:7419", "agent-runtime base URL")
	tokenFlag := flag.String("token", "", "bearer token (default: AGENT_RUNTIME_TOKEN or ~/.agent-runtime/api-token)")
	workspace := flag.String("workspace", ".", "session workspace")
	provider := flag.String("provider", "openai", "provider name stored on the session")
	model := flag.String("model", "gpt-4o-mini", "model name stored on the session")
	input := flag.String("input", "请调用 write_file 在工作区写入 hello.txt，然后告诉我结果。", "turn input")
	timeout := flag.Duration("timeout", 60*time.Second, "overall timeout")
	flag.Parse()

	token, err := resolveToken(*tokenFlag)
	if err != nil {
		return err
	}
	workspacePath, err := filepath.Abs(*workspace)
	if err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	if err := os.MkdirAll(workspacePath, 0o755); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	c := &client{
		base:  strings.TrimRight(*base, "/"),
		token: token,
		http:  &http.Client{},
	}

	var health struct {
		Status string `json:"status"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/healthz", nil, &health); err != nil {
		return fmt.Errorf("healthz: %w", err)
	}
	fmt.Printf("health:  %s\n", health.Status)

	var version struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/version", nil, &version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	fmt.Printf("version: %s (commit %s)\n", version.Version, version.Commit)

	var session struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	create := map[string]any{
		"title":     "sse-client example",
		"provider":  *provider,
		"model":     *model,
		"workspace": workspacePath,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", create, &session); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if session.ID == "" {
		return errors.New("create session: empty session id")
	}
	fmt.Printf("session: %s (%s)\nworkspace: %s\n", session.ID, session.Status, workspacePath)

	// Subscribe before submitting so the first turn.started event is not missed.
	stream, err := c.openEvents(ctx, session.ID)
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	defer stream.Close()

	var turn struct {
		TurnID string `json:"turn_id"`
		Status string `json:"status"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+session.ID+"/turns",
		map[string]string{"input": *input}, &turn); err != nil {
		return fmt.Errorf("submit turn: %w", err)
	}
	if turn.TurnID == "" {
		return errors.New("submit turn: empty turn id")
	}
	fmt.Printf("turn:    %s (%s)\n--- events ---\n", turn.TurnID, turn.Status)

	result, streamErr := consumeEvents(ctx, stream, turn.TurnID, os.Stdout)
	_ = stream.Close()

	// Even when the stream broke, messages are the durable catch-up view.
	msgs, msgErr := c.messages(ctx, session.ID, 0)
	if msgErr != nil {
		return fmt.Errorf("messages: %w", msgErr)
	}
	fmt.Println("\n--- persisted messages ---")
	for _, m := range msgs {
		content := strings.ReplaceAll(m.Content, "\n", `\n`)
		if len(content) > 160 {
			content = content[:160] + "…"
		}
		if m.Role == "tool" {
			fmt.Printf("%-9s %-16s %s\n", m.Role, m.ToolCallID, content)
		} else {
			fmt.Printf("%-9s %s\n", m.Role, content)
		}
	}

	if streamErr != nil {
		return fmt.Errorf("stream interrupted: %w (use messages?after_seq= to catch up)", streamErr)
	}
	if result.Status != "completed" {
		return fmt.Errorf("turn finished with status %q (error_code=%q)", result.Status, result.ErrorCode)
	}
	return nil
}

func resolveToken(flagValue string) (string, error) {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value, nil
	}
	if value := strings.TrimSpace(os.Getenv("AGENT_RUNTIME_TOKEN")); value != "" {
		return value, nil
	}
	dataDir := strings.TrimSpace(os.Getenv("AGENT_RUNTIME_DATA_DIR"))
	if dataDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("token: %w", err)
		}
		dataDir = filepath.Join(home, ".agent-runtime")
	}
	if strings.HasPrefix(dataDir, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			dataDir = filepath.Join(home, dataDir[2:])
		}
	}
	body, err := os.ReadFile(filepath.Join(dataDir, "api-token"))
	if err != nil {
		return "", fmt.Errorf("token: pass -token, set AGENT_RUNTIME_TOKEN, or create %s: %w",
			filepath.Join(dataDir, "api-token"), err)
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("token: %s is empty", filepath.Join(dataDir, "api-token"))
	}
	return token, nil
}
