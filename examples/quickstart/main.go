// Command quickstart drives one real agent-runtime session over HTTP: it checks
// health/version, creates a session, consumes SSE while a turn runs, then prints
// persisted messages, usage and audit-chain status.
//
// It is intentionally a single-file, dependency-free reference for API clients.
// Error envelopes and retry rules mirror docs/API.md.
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
	"strconv"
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
	status := ""
	if e.StatusCode != 0 {
		status = fmt.Sprintf("HTTP %d: ", e.StatusCode)
	}
	return fmt.Sprintf("%s%s: %s (retryable=%t)", status, e.Code, e.Message, e.Retryable)
}

func decodeAPIError(status int, body []byte) *apiError {
	var env struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error != nil {
		env.Error.StatusCode = status
		return env.Error
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &apiError{
		StatusCode: status,
		Code:       fmt.Sprintf("http_%d", status),
		Message:    msg,
	}
}

func shouldRetry(status int, err *apiError) bool {
	if err != nil && err.Retryable {
		return true
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

type client struct {
	base       string
	token      string
	http       *http.Client
	maxRetries int
	backoff    time.Duration
	out        io.Writer
}

func (c *client) doJSON(ctx context.Context, method, path string, body, out any, idem string) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}

	// Retrying is only safe for GETs and POSTs protected by an idempotency key.
	safe := method == http.MethodGet || idem != ""
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !safe || attempt >= c.maxRetries {
				return fmt.Errorf("%s %s: %w", method, path, err)
			}
			if err := c.wait(ctx, attempt, 0); err != nil {
				return err
			}
			continue
		}

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("read %s %s: %w", method, path, readErr)
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out != nil && len(bytes.TrimSpace(data)) > 0 {
				if err := json.Unmarshal(data, out); err != nil {
					return fmt.Errorf("decode %s %s: %w", method, path, err)
				}
			}
			return nil
		}

		apiErr := decodeAPIError(resp.StatusCode, data)
		if safe && attempt < c.maxRetries && shouldRetry(resp.StatusCode, apiErr) {
			if err := c.wait(ctx, attempt, retryAfter(resp.Header)); err != nil {
				return err
			}
			continue
		}
		return apiErr
	}
}

func (c *client) wait(ctx context.Context, attempt int, minimum time.Duration) error {
	delay := c.backoff
	if delay <= 0 {
		delay = 250 * time.Millisecond
	}
	for i := 0; i < attempt; i++ {
		delay *= 2
	}
	if delay < minimum {
		delay = minimum
	}
	if delay > 5*time.Second {
		delay = 5 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryAfter(h http.Header) time.Duration {
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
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
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
		return nil, decodeAPIError(resp.StatusCode, data)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		defer resp.Body.Close()
		return nil, fmt.Errorf("open events: unexpected content-type %q", ct)
	}
	return resp.Body, nil
}

type streamResult struct {
	Status       string
	FinishReason string
	ErrorCode    string
	Text         string
}

// consumeEvents reads one SSE stream until the target turn reaches a terminal
// state. Events for other turns and keepalive comments are ignored.
func consumeEvents(ctx context.Context, r io.Reader, turnID string, out io.Writer) (streamResult, error) {
	var res streamResult
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)

	var (
		event string
		data  []string
	)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if event == "" {
				continue
			}
			done, err := handleEvent(out, event, strings.Join(data, "\n"), turnID, &res)
			if err != nil {
				return res, err
			}
			if done {
				return res, nil
			}
			event, data = "", nil
			continue
		}
		switch {
		case strings.HasPrefix(line, ":"):
			// keepalive
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(line, "data:"))
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, fmt.Errorf("read events: %w", err)
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	return res, fmt.Errorf("event stream ended before turn %s finished", turnID)
}

func handleEvent(out io.Writer, event, payload, turnID string, res *streamResult) (bool, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return false, fmt.Errorf("decode %s event: %w", event, err)
	}
	id, _ := data["turn_id"].(string)
	if id != "" && turnID != "" && id != turnID {
		return false, nil
	}

	switch event {
	case "message.delta":
		if text, _ := data["text"].(string); text != "" {
			res.Text += text
			fmt.Fprint(out, text)
		}
	case "tool.started":
		fmt.Fprintf(out, "\n[tool.started] %v %v\n", data["name"], data["tool_call_id"])
	case "tool.finished":
		fmt.Fprintf(out, "[tool.finished] %v %v\n", data["name"], data["status"])
	case "turn.finished":
		// The cancel API can publish a summary event without a turn_id; the
		// running turn still emits its own terminal event.
		if id == "" && turnID != "" {
			return false, nil
		}
		res.Status, _ = data["status"].(string)
		res.FinishReason, _ = data["finish_reason"].(string)
		res.ErrorCode, _ = data["error_code"].(string)
		fmt.Fprintf(out, "\n[turn.finished] status=%s finish_reason=%s error_code=%s\n",
			res.Status, res.FinishReason, res.ErrorCode)
		return true, nil
	}
	return false, nil
}

type message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	Name       string `json:"name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Seq        int64  `json:"seq"`
}

type usageView struct {
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "quickstart:", err)
		os.Exit(1)
	}
}

func run() error {
	base := flag.String("base", "http://127.0.0.1:7419", "agent-runtime base URL")
	tokenFlag := flag.String("token", "", "bearer token (default: AGENT_RUNTIME_TOKEN or ~/.agent-runtime/api-token)")
	workspace := flag.String("workspace", ".", "session workspace")
	provider := flag.String("provider", "openai", "provider name stored on the session")
	model := flag.String("model", "gpt-4o-mini", "model name stored on the session")
	input := flag.String("input", "在工作区写入 hello.txt，内容为 hello，然后告诉我结果", "turn input")
	timeout := flag.Duration("timeout", 60*time.Second, "overall timeout")
	maxRetries := flag.Int("max-retries", 3, "retries for retryable errors")
	flag.Parse()

	token, err := resolveToken(*tokenFlag)
	if err != nil {
		return err
	}
	ws, err := filepath.Abs(*workspace)
	if err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	c := &client{
		base:       strings.TrimRight(*base, "/"),
		token:      token,
		http:       &http.Client{},
		maxRetries: *maxRetries,
		backoff:    250 * time.Millisecond,
		out:        os.Stdout,
	}

	var health map[string]string
	if err := c.doJSON(ctx, http.MethodGet, "/v1/healthz", nil, &health, ""); err != nil {
		return fmt.Errorf("healthz: %w", err)
	}
	fmt.Printf("health:  %s\n", health["status"])

	var version struct {
		Version       string `json:"version"`
		Commit        string `json:"commit"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/version", nil, &version, ""); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	fmt.Printf("version: %s (commit %s, schema %d)\n", version.Version, version.Commit, version.SchemaVersion)

	sessionKey := "quickstart-session-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	var sess struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	create := map[string]any{
		"title":     "quickstart",
		"provider":  *provider,
		"model":     *model,
		"workspace": ws,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", create, &sess, sessionKey); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if sess.ID == "" {
		return errors.New("create session: empty session id")
	}
	fmt.Printf("session: %s (%s)\nworkspace: %s\n\n", sess.ID, sess.Status, ws)

	stream, err := c.openEvents(ctx, sess.ID)
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}

	turnKey := "quickstart-turn-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	var turn struct {
		TurnID        string `json:"turn_id"`
		Status        string `json:"status"`
		QueuePosition int    `json:"queue_position"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+sess.ID+"/turns",
		map[string]string{"input": *input}, &turn, turnKey); err != nil {
		_ = stream.Close()
		return fmt.Errorf("submit turn: %w", err)
	}
	fmt.Printf("turn: %s (%s, queue_position=%d)\n--- events ---\n",
		turn.TurnID, turn.Status, turn.QueuePosition)

	result, streamErr := consumeEvents(ctx, stream, turn.TurnID, os.Stdout)
	_ = stream.Close()

	// Always show persisted messages. This is also the documented catch-up path
	// when the live stream breaks or drops events.
	var msgs struct {
		Messages []message `json:"messages"`
	}
	if err := c.doJSON(ctx, http.MethodGet,
		"/v1/sessions/"+sess.ID+"/messages?after_seq=0", nil, &msgs, ""); err != nil {
		return fmt.Errorf("messages: %w", err)
	}
	fmt.Println("\n--- persisted messages ---")
	for _, m := range msgs.Messages {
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

	var detail struct {
		Status string     `json:"status"`
		Usage  *usageView `json:"usage"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sessions/"+sess.ID, nil, &detail, ""); err != nil {
		return fmt.Errorf("session detail: %w", err)
	}
	if detail.Usage != nil {
		fmt.Printf("\n--- usage ---\nprompt=%d completion=%d total=%d cost_usd=%.6f\n",
			detail.Usage.PromptTokens, detail.Usage.CompletionTokens,
			detail.Usage.TotalTokens, detail.Usage.CostUSD)
	}

	var verify struct {
		OK      bool   `json:"ok"`
		Checked int    `json:"checked"`
		Reason  string `json:"reason"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/audit/verify", nil, &verify, ""); err != nil {
		return fmt.Errorf("audit verify: %w", err)
	}
	fmt.Printf("\n--- audit ---\nok=%t checked=%d reason=%q\n", verify.OK, verify.Checked, verify.Reason)

	if streamErr != nil {
		return fmt.Errorf("stream interrupted: %w (messages above are the catch-up view)", streamErr)
	}
	if result.Status != "completed" {
		return fmt.Errorf("turn finished with status %q (error_code=%q)", result.Status, result.ErrorCode)
	}
	return nil
}

func resolveToken(flagValue string) (string, error) {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_RUNTIME_TOKEN")); v != "" {
		return v, nil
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
	data, err := os.ReadFile(filepath.Join(dataDir, "api-token"))
	if err != nil {
		return "", fmt.Errorf("token: pass -token, set AGENT_RUNTIME_TOKEN, or create %s: %w",
			filepath.Join(dataDir, "api-token"), err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("token: %s is empty", filepath.Join(dataDir, "api-token"))
	}
	return token, nil
}
