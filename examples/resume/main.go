// Command resume demonstrates resumable consumption of an agent-runtime turn.
//
// The SSE endpoint can replay a bounded window of recent events when the
// client sends Last-Event-ID (the server keeps 256 events per session), but
// that window is in-memory and does not survive a process restart. This
// example therefore treats the persisted message sequence as the durable
// resume point. A client:
//
//  1. records session_id, turn_id and the last message seq it has seen;
//  2. after a network drop, reconnects to /events for live events;
//  3. catches up missed output with GET /messages?after_seq=<seq>.
//
// This example runs in two phases so the drop happens in one process and the
// resume happens in a fresh one:
//
//	go run ./examples/resume -mode start  -state /tmp/resume.json ...
//	go run ./examples/resume -mode resume -state /tmp/resume.json ...
//
// examples/resume/run.sh does both against a local mock stack.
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

type sseEvent struct {
	Name string
	Data string
}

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
			continue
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

// readStream consumes events for one turn. stopAfter > 0 simulates a network
// drop after that many events for the target turn; the caller must close the
// response body afterwards.
func readStream(ctx context.Context, r io.Reader, turnID string, stopAfter int, out io.Writer) (result streamResult, dropped bool, err error) {
	seen := 0
	done := false
	err = readSSE(r, func(event sseEvent) (bool, error) {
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

		if stopAfter > 0 && data.TurnID == turnID {
			seen++
			if seen >= stopAfter {
				dropped = true
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return result, dropped, ctx.Err()
		}
		return result, dropped, err
	}
	if !done && !dropped {
		if ctx.Err() != nil {
			return result, dropped, ctx.Err()
		}
		return result, dropped, errors.New("event stream ended before turn finished")
	}
	return result, dropped, nil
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

func (c *client) turnStatus(ctx context.Context, sessionID, turnID string) (string, error) {
	var response struct {
		Turns []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turns"`
	}
	if err := c.doJSON(ctx, http.MethodGet,
		"/v1/sessions/"+sessionID+"/turns?after_seq=0", nil, &response); err != nil {
		return "", err
	}
	for _, turn := range response.Turns {
		if turn.ID == turnID {
			return turn.Status, nil
		}
	}
	return "", fmt.Errorf("turn %s not found in session %s", turnID, sessionID)
}

type checkpoint struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	AfterSeq  int64     `json:"after_seq"`
	UpdatedAt time.Time `json:"updated_at"`
}

func loadCheckpoint(path string) (*checkpoint, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cp checkpoint
	if err := json.Unmarshal(body, &cp); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if cp.SessionID == "" || cp.TurnID == "" {
		return nil, fmt.Errorf("decode %s: missing session_id/turn_id", path)
	}
	return &cp, nil
}

func saveCheckpoint(path string, cp *checkpoint) error {
	cp.UpdatedAt = time.Now().UTC()
	body, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// collectMessages fetches everything after cp.AfterSeq, prints it, and advances
// the durable checkpoint. This is the actual "resume" primitive.
func collectMessages(ctx context.Context, c *client, cp *checkpoint, out io.Writer) (int, error) {
	msgs, err := c.messages(ctx, cp.SessionID, cp.AfterSeq)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(out, "recovered %d message(s) after seq=%d\n", len(msgs), cp.AfterSeq)
	for _, m := range msgs {
		if m.Seq > cp.AfterSeq {
			cp.AfterSeq = m.Seq
		}
		content := strings.ReplaceAll(m.Content, "\n", `\n`)
		if len(content) > 160 {
			content = content[:160] + "…"
		}
		if m.Role == "tool" {
			fmt.Fprintf(out, "  %-9s %-16s %s\n", m.Role, m.ToolCallID, content)
		} else {
			fmt.Fprintf(out, "  %-9s %s\n", m.Role, content)
		}
	}
	fmt.Fprintf(out, "checkpoint after_seq=%d\n", cp.AfterSeq)
	return len(msgs), nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "resume:", err)
		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "start", "start or resume")
	statePath := flag.String("state", "resume-state.json", "checkpoint file")
	base := flag.String("base", "http://127.0.0.1:7419", "agent-runtime base URL")
	tokenFlag := flag.String("token", "", "bearer token (default: AGENT_RUNTIME_TOKEN or ~/.agent-runtime/api-token)")
	workspace := flag.String("workspace", ".", "session workspace (start mode)")
	provider := flag.String("provider", "openai", "provider name stored on the session")
	model := flag.String("model", "gpt-4o-mini", "model name stored on the session")
	input := flag.String("input", "请调用 write_file 在工作区写入 hello.txt，然后告诉我结果。", "turn input")
	dropAfter := flag.Int("drop-after", 1, "simulate a network drop after N events for the target turn (0 disables)")
	timeout := flag.Duration("timeout", 60*time.Second, "overall timeout")
	flag.Parse()

	if *mode != "start" && *mode != "resume" {
		return fmt.Errorf("unknown -mode %q (want start or resume)", *mode)
	}
	token, err := resolveToken(*tokenFlag)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	c := &client{
		base:  strings.TrimRight(*base, "/"),
		token: token,
		http:  &http.Client{},
	}

	switch *mode {
	case "start":
		return start(ctx, c, *statePath, *workspace, *provider, *model, *input, *dropAfter)
	default:
		return resume(ctx, c, *statePath)
	}
}

func start(ctx context.Context, c *client, statePath, workspace, provider, model, input string, dropAfter int) error {
	workspacePath, err := filepath.Abs(workspace)
	if err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	if err := os.MkdirAll(workspacePath, 0o755); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}

	var session struct {
		ID string `json:"id"`
	}
	create := map[string]any{
		"title":     "resume example",
		"provider":  provider,
		"model":     model,
		"workspace": workspacePath,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", create, &session); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if session.ID == "" {
		return errors.New("create session: empty session id")
	}

	stream, err := c.openEvents(ctx, session.ID)
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	defer stream.Close()

	var turn struct {
		TurnID string `json:"turn_id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+session.ID+"/turns",
		map[string]string{"input": input}, &turn); err != nil {
		return fmt.Errorf("submit turn: %w", err)
	}
	if turn.TurnID == "" {
		return errors.New("submit turn: empty turn id")
	}

	fmt.Printf("session: %s\nworkspace: %s\nturn: %s\n", session.ID, workspacePath, turn.TurnID)
	fmt.Println("--- live events (will drop early) ---")

	result, dropped, err := readStream(ctx, stream, turn.TurnID, dropAfter, os.Stdout)
	_ = stream.Close()
	if err != nil {
		return fmt.Errorf("read events: %w", err)
	}

	cp := &checkpoint{SessionID: session.ID, TurnID: turn.TurnID}
	// Persist the user message (already durable when the turn was claimed).
	if _, err := collectMessages(ctx, c, cp, io.Discard); err != nil {
		return fmt.Errorf("checkpoint messages: %w", err)
	}
	if err := saveCheckpoint(statePath, cp); err != nil {
		return fmt.Errorf("save checkpoint: %w", err)
	}

	if dropped {
		fmt.Printf("\nconnection dropped after %d event(s); turn keeps running server-side\n", dropAfter)
		fmt.Printf("checkpoint: %s (session=%s turn=%s after_seq=%d)\n",
			statePath, cp.SessionID, cp.TurnID, cp.AfterSeq)
		fmt.Printf("resume with: %s -mode resume -state %s -base %s -token ...\n",
			os.Args[0], statePath, c.base)
		return nil
	}

	fmt.Printf("\nturn already finished: status=%s finish_reason=%s error_code=%s\n",
		result.Status, result.FinishReason, result.ErrorCode)
	return nil
}

func resume(ctx context.Context, c *client, statePath string) error {
	cp, err := loadCheckpoint(statePath)
	if err != nil {
		return fmt.Errorf("load checkpoint: %w", err)
	}
	fmt.Printf("loaded checkpoint: %s\n  session=%s turn=%s after_seq=%d\n",
		statePath, cp.SessionID, cp.TurnID, cp.AfterSeq)
	fmt.Println("SSE replay window is bounded; recovering durable messages first.")

	if _, err := collectMessages(ctx, c, cp, os.Stdout); err != nil {
		return fmt.Errorf("recover messages: %w", err)
	}

	status, err := c.turnStatus(ctx, cp.SessionID, cp.TurnID)
	if err != nil {
		return fmt.Errorf("turn status: %w", err)
	}
	fmt.Printf("turn status: %s\n", status)

	if status != "queued" && status != "running" {
		if err := saveCheckpoint(statePath, cp); err != nil {
			return fmt.Errorf("save checkpoint: %w", err)
		}
		fmt.Printf("turn finished during the gap; no live events remain. durable view is complete.\n")
		if status != "completed" {
			return fmt.Errorf("turn finished with status %q", status)
		}
		return nil
	}

	fmt.Println("turn still running; reconnecting to /events for live events")
	stream, err := c.openEvents(ctx, cp.SessionID)
	if err != nil {
		return fmt.Errorf("reconnect: %w", err)
	}
	result, _, err := readStream(ctx, stream, cp.TurnID, 0, os.Stdout)
	_ = stream.Close()
	if err != nil {
		return fmt.Errorf("read events: %w", err)
	}

	// The assistant message is written at the end of the turn. Fetch it even
	// though the live stream may already have shown the deltas.
	if _, err := collectMessages(ctx, c, cp, os.Stdout); err != nil {
		return fmt.Errorf("recover final messages: %w", err)
	}
	if err := saveCheckpoint(statePath, cp); err != nil {
		return fmt.Errorf("save checkpoint: %w", err)
	}
	if result.Status != "completed" {
		return fmt.Errorf("turn finished with status %q (error_code=%q)", result.Status, result.ErrorCode)
	}
	fmt.Printf("resume complete; final after_seq=%d\n", cp.AfterSeq)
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
