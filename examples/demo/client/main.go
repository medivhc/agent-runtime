// Command demo-client drives one end-to-end agent-runtime session over the
// HTTP API: create a session, subscribe to SSE, submit a turn, print streamed
// events, then print the persisted messages and audit trail.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type sessionResponse struct {
	ID string `json:"id"`
}

type turnResponse struct {
	TurnID string `json:"turn_id"`
	Status string `json:"status"`
}

type message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	Name       string `json:"name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type auditEvent struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Target  string `json:"target,omitempty"`
}

func main() {
	base := flag.String("base", "http://127.0.0.1:7419", "agent-runtime base URL")
	token := flag.String("token", "", "bearer token (required)")
	workspace := flag.String("workspace", "", "session workspace (required)")
	input := flag.String("input", "请在工作区写入 hello.txt，然后告诉我结果。", "turn input")
	timeout := flag.Duration("timeout", 30*time.Second, "overall timeout")
	flag.Parse()
	if *token == "" || *workspace == "" {
		fmt.Fprintln(os.Stderr, "demo-client: -token and -workspace are required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	c := &client{base: strings.TrimRight(*base, "/"), token: *token, http: &http.Client{}}
	if err := c.run(ctx, *workspace, *input); err != nil {
		fmt.Fprintln(os.Stderr, "demo-client:", err)
		os.Exit(1)
	}
}

type client struct {
	base  string
	token string
	http  *http.Client
}

func (c *client) run(ctx context.Context, workspace, input string) error {
	sess, err := c.createSession(ctx, workspace)
	if err != nil {
		return err
	}
	fmt.Printf("session: %s\n", sess.ID)
	fmt.Printf("workspace: %s\n\n", workspace)

	stream, err := c.openEvents(ctx, sess.ID)
	if err != nil {
		return err
	}
	defer stream.Close()

	turn, err := c.submit(ctx, sess.ID, input)
	if err != nil {
		return err
	}
	fmt.Printf("turn: %s (%s)\n\n", turn.TurnID, turn.Status)
	fmt.Println("--- events ---")

	status, err := readEvents(stream, turn.TurnID, os.Stdout)
	if err != nil {
		return err
	}
	fmt.Printf("\n--- turn finished: %s ---\n\n", status)

	msgs, err := c.messages(ctx, sess.ID)
	if err != nil {
		return err
	}
	fmt.Println("--- persisted messages ---")
	for _, m := range msgs {
		content := strings.ReplaceAll(m.Content, "\n", `\n`)
		if len(content) > 160 {
			content = content[:160] + "…"
		}
		switch {
		case m.Role == "tool":
			fmt.Printf("%-9s %-16s %s\n", m.Role, m.ToolCallID, content)
		default:
			fmt.Printf("%-9s %s\n", m.Role, content)
		}
	}

	events, err := c.audit(ctx, sess.ID)
	if err != nil {
		return err
	}
	fmt.Println("\n--- audit (last 8) ---")
	start := 0
	if len(events) > 8 {
		start = len(events) - 8
	}
	for _, ev := range events[start:] {
		fmt.Printf("%-24s %-9s %s\n", ev.Action, ev.Outcome, ev.Target)
	}
	if status != "completed" {
		return fmt.Errorf("turn finished with status %q", status)
	}
	return nil
}

func (c *client) createSession(ctx context.Context, workspace string) (sessionResponse, error) {
	body := map[string]any{
		"title":     "agent-runtime demo",
		"provider":  "openai",
		"model":     "demo-model",
		"workspace": workspace,
	}
	var out sessionResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", body, &out); err != nil {
		return out, err
	}
	if out.ID == "" {
		return out, fmt.Errorf("create session: empty id")
	}
	return out, nil
}

func (c *client) submit(ctx context.Context, sessionID, input string) (turnResponse, error) {
	var out turnResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+sessionID+"/turns", map[string]any{"input": input}, &out)
	if err != nil {
		return out, err
	}
	if out.TurnID == "" {
		return out, fmt.Errorf("submit turn: empty turn id")
	}
	return out, nil
}

func (c *client) openEvents(ctx context.Context, sessionID string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/sessions/"+sessionID+"/events", nil)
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
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("open events: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return resp.Body, nil
}

func readEvents(r io.Reader, turnID string, out io.Writer) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var (
		event string
		data  []string
	)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event == "" {
				continue
			}
			status, done, err := printEvent(out, event, strings.Join(data, "\n"), turnID)
			if err != nil {
				return "", err
			}
			if done {
				return status, nil
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
			// keepalive
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read events: %w", err)
	}
	return "", fmt.Errorf("event stream closed before turn %s finished", turnID)
}

func printEvent(out io.Writer, event, payload, turnID string) (string, bool, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return "", false, nil
	}
	if id, _ := data["turn_id"].(string); id != "" && id != turnID {
		return "", false, nil
	}
	switch event {
	case "message.delta":
		if text, _ := data["text"].(string); text != "" {
			fmt.Fprint(out, text)
		}
	case "tool.started":
		name, _ := data["name"].(string)
		id, _ := data["tool_call_id"].(string)
		fmt.Fprintf(out, "\n[%s] %s %s\n", event, name, id)
	case "tool.finished":
		status, _ := data["status"].(string)
		name, _ := data["name"].(string)
		fmt.Fprintf(out, "\n[%s] %s %s\n", event, name, status)
	case "turn.finished":
		status, _ := data["status"].(string)
		return status, true, nil
	}
	return "", false, nil
}

func (c *client) messages(ctx context.Context, sessionID string) ([]message, error) {
	var out struct {
		Messages []message `json:"messages"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sessions/"+sessionID+"/messages", nil, &out); err != nil {
		return nil, err
	}
	return out.Messages, nil
}

func (c *client) audit(ctx context.Context, sessionID string) ([]auditEvent, error) {
	var out struct {
		Events []auditEvent `json:"events"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sessions/"+sessionID+"/audit", nil, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

func (c *client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
