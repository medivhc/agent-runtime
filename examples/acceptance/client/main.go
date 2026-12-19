// Command acceptance-client drives one real agent-runtime session through the
// public HTTP API and writes a machine-readable + human-readable acceptance
// report. It is intentionally black-box: it drives the /v1 API plus the public
// I2 standard interfaces (/healthz, /version, /metrics, /api/trace/tail), so
// the same client can point at a locally started binary or a running deployment.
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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type options struct {
	base             string
	token            string
	workspace        string
	report           string
	timeout          time.Duration
	sandbox          bool
	credential       bool
	mcp              bool
	targetURL        string
	credentialSecret string
	deferSummary     bool
}

func main() {
	opts := options{}
	flag.StringVar(&opts.base, "base", "http://127.0.0.1:7419", "agent-runtime base URL")
	flag.StringVar(&opts.token, "token", "", "bearer token (required)")
	flag.StringVar(&opts.workspace, "workspace", "", "session workspace (required)")
	flag.StringVar(&opts.report, "report", "acceptance-report.json", "JSON report path (Markdown is written next to it)")
	flag.DurationVar(&opts.timeout, "timeout", 90*time.Second, "overall timeout")
	flag.BoolVar(&opts.sandbox, "sandbox", false, "assert run_command allow/deny behavior (requires mock sandbox scenario)")
	flag.BoolVar(&opts.credential, "credential", false, "assert credential proxy inject/scope/audit behavior (requires mock credential scenario)")
	flag.BoolVar(&opts.mcp, "mcp", false, "assert stdio MCP tool adapter call/error/audit behavior (requires mock mcp scenario)")
	flag.StringVar(&opts.targetURL, "target-url", "", "mock credential target base URL (with -credential)")
	flag.StringVar(&opts.credentialSecret, "credential-secret", "", "expected injected secret value to assert absence from outputs (with -credential)")
	flag.BoolVar(&opts.deferSummary, "defer-summary", false, "skip the final PASS line (a follow-up gc phase appends checks)")
	flag.Parse()

	if opts.token == "" || opts.workspace == "" {
		fmt.Fprintln(os.Stderr, "acceptance-client: -token and -workspace are required")
		os.Exit(2)
	}
	if opts.mcp && (opts.sandbox || opts.credential) {
		fmt.Fprintln(os.Stderr, "acceptance-client: -mcp cannot be combined with -sandbox or -credential")
		os.Exit(2)
	}
	if opts.credential && (opts.targetURL == "" || opts.credentialSecret == "") {
		fmt.Fprintln(os.Stderr, "acceptance-client: -credential requires -target-url and -credential-secret")
		os.Exit(2)
	}
	opts.base = strings.TrimRight(opts.base, "/")

	rep, err := run(opts)
	if rep != nil {
		if writeErr := writeReport(opts.report, rep); writeErr != nil {
			fmt.Fprintf(os.Stderr, "acceptance-client: write report: %v\n", writeErr)
			if err == nil {
				err = writeErr
			}
		} else {
			fmt.Printf("acceptance report: %s\n", opts.report)
			fmt.Printf("acceptance markdown: %s\n", markdownPath(opts.report))
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "acceptance: FAIL: %v\n", err)
		os.Exit(1)
	}
	if !opts.deferSummary {
		fmt.Printf("acceptance: PASS (%d checks)\n", len(rep.Checks))
	}
}

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type versionInfo struct {
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	BuildDate     string `json:"build_date,omitempty"`
	SchemaVersion int    `json:"schema_version"`
}

type report struct {
	GeneratedAt string      `json:"generated_at"`
	Result      string      `json:"result"`
	Error       string      `json:"error,omitempty"`
	Version     versionInfo `json:"version"`
	BaseURL     string      `json:"base_url"`
	SessionID   string      `json:"session_id,omitempty"`
	TurnID      string      `json:"turn_id,omitempty"`
	DurationMS  int64       `json:"duration_ms"`
	SSE         sseReport   `json:"sse"`
	Sandbox     bool        `json:"sandbox"`
	Credential  bool        `json:"credential"`
	MCP         bool        `json:"mcp"`
	GC          bool        `json:"gc"`
	Checks      []check     `json:"checks"`
}

type sseReport struct {
	FirstEventID int64  `json:"first_event_id"`
	LastEventID  int64  `json:"last_event_id"`
	EventsBefore int    `json:"events_before_break"`
	ReplayEvents int    `json:"replayed_events"`
	Truncated    bool   `json:"truncated"`
	Text         string `json:"text"`
}

func run(opts options) (*report, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), opts.timeout)
	defer cancel()

	rep := &report{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Result:      "failed",
		BaseURL:     opts.base,
		Sandbox:     opts.sandbox,
		Credential:  opts.credential,
		MCP:         opts.mcp,
	}
	c := &client{base: opts.base, token: opts.token, http: &http.Client{}}

	ok := func(name, detail string) {
		rep.Checks = append(rep.Checks, check{Name: name, OK: true, Detail: detail})
	}
	fail := func(name string, err error, detail string) (*report, error) {
		rep.Checks = append(rep.Checks, check{Name: name, OK: false, Detail: detail})
		rep.Error = err.Error()
		rep.DurationMS = time.Since(start).Milliseconds()
		return rep, fmt.Errorf("%s: %w", name, err)
	}

	if err := c.health(ctx); err != nil {
		return fail("healthz", err, "")
	}
	ok("healthz", "GET /v1/healthz returned ok")

	if err := c.getJSON(ctx, "/v1/version", &rep.Version); err != nil {
		return fail("version", err, "")
	}
	if rep.Version.Version == "" {
		return fail("version", errors.New("empty version field"), "")
	}
	ok("version", fmt.Sprintf("%s (%s) schema v%d",
		rep.Version.Version, rep.Version.Commit, rep.Version.SchemaVersion))

	// P51/P52: exercise the public I2 standard interfaces without a bearer token,
	// including the hardened headers, 405 semantics, metrics aliases and trace
	// tail input validation contracts.
	var stdHealth map[string]any
	status, hdr, body, err := c.publicGet(ctx, "/healthz")
	if err != nil {
		return fail("standard.healthz", err, "")
	}
	if status != http.StatusOK {
		return fail("standard.healthz", fmt.Errorf("status = %d, want 200", status), string(body))
	}
	if err := checkStandardHeaders(hdr); err != nil {
		return fail("standard.healthz", err, string(body))
	}
	if err := json.Unmarshal(body, &stdHealth); err != nil {
		return fail("standard.healthz", fmt.Errorf("decode body: %w", err), string(body))
	}
	if len(stdHealth) != 4 {
		return fail("standard.healthz", fmt.Errorf("keys = %v, want exactly ok/status/uptime/version", stdHealth), "")
	}
	if stdHealth["ok"] != true || stdHealth["status"] != "ok" {
		return fail("standard.healthz", fmt.Errorf("body = %v", stdHealth), "")
	}
	if up, ok := stdHealth["uptime"].(float64); !ok || up < 0 {
		return fail("standard.healthz", fmt.Errorf("uptime = %#v", stdHealth["uptime"]), "")
	}
	if stdHealth["version"] != rep.Version.Version {
		return fail("standard.healthz", fmt.Errorf("version = %v, want %s", stdHealth["version"], rep.Version.Version), "")
	}
	ok("standard.healthz", "GET /healthz (no auth) returned standard fields + no-store/nosniff")

	var stdVersion struct {
		Version string `json:"version"`
	}
	status, hdr, body, err = c.publicGet(ctx, "/version")
	if err != nil {
		return fail("standard.version", err, "")
	}
	if status != http.StatusOK {
		return fail("standard.version", fmt.Errorf("status = %d, want 200", status), string(body))
	}
	if err := checkStandardHeaders(hdr); err != nil {
		return fail("standard.version", err, string(body))
	}
	if err := json.Unmarshal(body, &stdVersion); err != nil {
		return fail("standard.version", fmt.Errorf("decode body: %w", err), string(body))
	}
	if stdVersion.Version != rep.Version.Version {
		return fail("standard.version", fmt.Errorf("version = %q, want %s", stdVersion.Version, rep.Version.Version), "")
	}
	ok("standard.version", fmt.Sprintf("GET /version (no auth) returned %s + no-store/nosniff", stdVersion.Version))

	var stdMetrics map[string]any
	status, hdr, body, err = c.publicGet(ctx, "/metrics?format=json")
	if err != nil {
		return fail("standard.metrics", err, "")
	}
	if status != http.StatusOK {
		return fail("standard.metrics", fmt.Errorf("status = %d, want 200", status), string(body))
	}
	if err := checkStandardHeaders(hdr); err != nil {
		return fail("standard.metrics", err, string(body))
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return fail("standard.metrics", fmt.Errorf("Content-Type = %q, want application/json", ct), string(body))
	}
	if err := json.Unmarshal(body, &stdMetrics); err != nil {
		return fail("standard.metrics", fmt.Errorf("decode body: %w", err), string(body))
	}
	for _, field := range []string{"ok", "status", "uptime", "version", "requests_total", "errors_total", "latency_ms_p99"} {
		if _, present := stdMetrics[field]; !present {
			return fail("standard.metrics", fmt.Errorf("missing field %s in %v", field, stdMetrics), "")
		}
	}
	if reqs, ok := stdMetrics["requests_total"].(float64); !ok || reqs < 1 {
		return fail("standard.metrics", fmt.Errorf("requests_total = %#v, want >= 1", stdMetrics["requests_total"]), "")
	}
	ok("standard.metrics", fmt.Sprintf("GET /metrics?format=json requests_total=%.0f errors_total=%.0f",
		stdMetrics["requests_total"].(float64), stdMetrics["errors_total"].(float64)))

	status, hdr, tailBody, err := c.publicGet(ctx, "/api/trace/tail?lines=5")
	if err != nil {
		return fail("standard.trace_tail", err, "")
	}
	if status != http.StatusOK {
		return fail("standard.trace_tail", fmt.Errorf("status = %d, want 200", status), string(tailBody))
	}
	if err := checkStandardHeaders(hdr); err != nil {
		return fail("standard.trace_tail", err, string(tailBody))
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		return fail("standard.trace_tail", fmt.Errorf("Content-Type = %q, want text/plain", ct), "")
	}
	tailLines, err := checkNDJSONTail(tailBody, 5)
	if err != nil {
		return fail("standard.trace_tail", err, string(tailBody))
	}
	ok("standard.trace_tail", fmt.Sprintf("GET /api/trace/tail?lines=5 (no auth) returned %d bytes / %d valid NDJSON lines",
		len(tailBody), tailLines))

	for _, path := range []string{"/healthz", "/version", "/api/trace/tail", "/metrics"} {
		status, hdr, body, err := c.publicRequest(ctx, http.MethodPost, path)
		if err != nil {
			return fail("standard.methods", err, "")
		}
		if status != http.StatusMethodNotAllowed {
			return fail("standard.methods", fmt.Errorf("POST %s: status = %d, want 405", path, status), string(body))
		}
		if err := checkStandardHeaders(hdr); err != nil {
			return fail("standard.methods", fmt.Errorf("POST %s: %w", path, err), string(body))
		}
		if got := hdr.Get("Allow"); got != "GET" {
			return fail("standard.methods", fmt.Errorf("POST %s: Allow = %q, want GET", path, got), string(body))
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			return fail("standard.methods", fmt.Errorf("POST %s: Content-Type = %q, want application/json", path, ct), string(body))
		}
		if got := errorCode(body); got != "method_not_allowed" {
			return fail("standard.methods", fmt.Errorf("POST %s: error.code = %q, want method_not_allowed", path, got), string(body))
		}
	}
	ok("standard.methods", "POST /healthz,/version,/api/trace/tail,/metrics -> 405 method_not_allowed, Allow: GET")

	_, _, defaultMetrics, err := c.publicGet(ctx, "/metrics")
	if err != nil {
		return fail("standard.metrics_aliases", err, "")
	}
	for _, path := range []string{"/metrics?format=prometheus", "/metrics?format=TEXT", "/metrics?format=%20text%20"} {
		status, hdr, body, err := c.publicGet(ctx, path)
		if err != nil {
			return fail("standard.metrics_aliases", err, "")
		}
		if status != http.StatusOK {
			return fail("standard.metrics_aliases", fmt.Errorf("GET %s: status = %d, want 200", path, status), string(body))
		}
		if err := checkStandardHeaders(hdr); err != nil {
			return fail("standard.metrics_aliases", fmt.Errorf("GET %s: %w", path, err), string(body))
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			return fail("standard.metrics_aliases", fmt.Errorf("GET %s: Content-Type = %q, want text/plain", path, ct), string(body))
		}
		for _, metric := range []string{"agent_runtime_requests_total ", "agent_runtime_errors_total ", "agent_runtime_latency_ms_p99 "} {
			if !bytes.Contains(body, []byte(metric)) {
				return fail("standard.metrics_aliases", fmt.Errorf("GET %s missing %q", path, metric), string(body))
			}
		}
		if !bytes.Equal(body, defaultMetrics) {
			return fail("standard.metrics_aliases", fmt.Errorf("GET %s output differs from default /metrics", path), "")
		}
	}
	status, hdr, body, err = c.publicGet(ctx, "/metrics?format=xml")
	if err != nil {
		return fail("standard.metrics_aliases", err, "")
	}
	if status != http.StatusBadRequest {
		return fail("standard.metrics_aliases", fmt.Errorf("GET /metrics?format=xml: status = %d, want 400", status), string(body))
	}
	if err := checkStandardHeaders(hdr); err != nil {
		return fail("standard.metrics_aliases", err, string(body))
	}
	if got := errorCode(body); got != "invalid_request" {
		return fail("standard.metrics_aliases", fmt.Errorf("invalid format error.code = %q, want invalid_request", got), string(body))
	}
	ok("standard.metrics_aliases", "default/prometheus/TEXT aliases identical; invalid format -> 400 invalid_request")

	for _, tc := range []struct {
		path     string
		maxLines int
	}{
		{"/api/trace/tail?lines=1", 1},
		{"/api/trace/tail?lines=5000", 5000},
		{"/api/trace/tail?lines=", 200},
		{"/api/trace/tail?limit=1", 1},
		{"/api/trace/tail?lines=1&limit=9999", 1},
	} {
		status, hdr, body, err := c.publicGet(ctx, tc.path)
		if err != nil {
			return fail("standard.trace_validation", err, "")
		}
		if status != http.StatusOK {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: status = %d, want 200", tc.path, status), string(body))
		}
		if err := checkStandardHeaders(hdr); err != nil {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: %w", tc.path, err), string(body))
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: Content-Type = %q, want text/plain", tc.path, ct), string(body))
		}
		if _, err := checkNDJSONTail(body, tc.maxLines); err != nil {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: %w", tc.path, err), string(body))
		}
	}
	for _, path := range []string{
		"/api/trace/tail?lines=0",
		"/api/trace/tail?lines=-1",
		"/api/trace/tail?lines=5001",
		"/api/trace/tail?lines=abc",
		"/api/trace/tail?limit=abc",
		"/api/trace/tail?lines=abc&limit=1",
	} {
		status, hdr, body, err := c.publicGet(ctx, path)
		if err != nil {
			return fail("standard.trace_validation", err, "")
		}
		if status != http.StatusBadRequest {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: status = %d, want 400", path, status), string(body))
		}
		if err := checkStandardHeaders(hdr); err != nil {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: %w", path, err), string(body))
		}
		if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: Content-Type = %q, want application/json", path, ct), string(body))
		}
		if got := errorCode(body); got != "invalid_request" {
			return fail("standard.trace_validation", fmt.Errorf("GET %s: error.code = %q, want invalid_request", path, got), string(body))
		}
	}
	ok("standard.trace_validation", "lines/limit boundaries 1..5000 return valid NDJSON; invalid values -> 400 invalid_request")

	sess, err := c.createSession(ctx, opts.workspace)
	if err != nil {
		return fail("session.create", err, "")
	}
	rep.SessionID = sess.ID
	ok("session.create", sess.ID)

	stream, err := c.openEvents(ctx, sess.ID, 0)
	if err != nil {
		return fail("sse.open", err, "")
	}
	defer stream.Close()

	turn, err := c.submitTurn(ctx, sess.ID, "write hello.txt and report the result")
	if err != nil {
		return fail("turn.submit", err, "")
	}
	rep.TurnID = turn.TurnID
	ok("turn.submit", turn.TurnID)

	// Read the live stream until the first text delta, then break the
	// connection. The turn keeps running: reconnect must replay the rest.
	first, before, err := readUntilDelta(stream, turn.TurnID)
	if err != nil {
		return fail("sse.first_delta", err, "")
	}
	rep.SSE.FirstEventID = first.ID
	rep.SSE.EventsBefore = before
	if first.ID == 0 {
		return fail("sse.first_delta", errors.New("event has no id"), "")
	}
	firstText, _ := first.Data["text"].(string)
	rep.SSE.Text = firstText
	ok("sse.first_delta", fmt.Sprintf("id=%d text=%q", first.ID, firstText))

	// Fault injection: tear down the HTTP connection while the turn runs.
	if err := stream.Close(); err != nil {
		return fail("sse.break", err, "")
	}
	ok("sse.break", "dropped the live connection after the first delta")

	if _, err := c.waitTurn(ctx, sess.ID, turn.TurnID, "completed"); err != nil {
		return fail("turn.completed", err, "")
	}
	ok("turn.completed", turn.TurnID)

	resumed, err := c.openEvents(ctx, sess.ID, first.ID)
	if err != nil {
		return fail("sse.reconnect", err, "")
	}
	defer resumed.Close()
	if resumed.Truncated {
		rep.SSE.Truncated = true
		return fail("sse.reconnect", errors.New("replay window was truncated"), "")
	}

	lastID := first.ID
	var replayText strings.Builder
	for {
		ev, err := resumed.next()
		if err != nil {
			return fail("sse.reconnect", err, "")
		}
		if ev.ID == 0 {
			return fail("sse.reconnect", errors.New("replayed event has no id"), "")
		}
		if ev.ID != lastID+1 {
			return fail("sse.reconnect", fmt.Errorf("expected id %d, got %d", lastID+1, ev.ID), "")
		}
		lastID = ev.ID
		rep.SSE.ReplayEvents++
		if id, _ := ev.Data["turn_id"].(string); id != "" && id != turn.TurnID {
			continue
		}
		if ev.Event == "message.delta" {
			text, _ := ev.Data["text"].(string)
			replayText.WriteString(text)
		}
		if ev.Event == "turn.finished" {
			if status, _ := ev.Data["status"].(string); status != "completed" {
				return fail("sse.reconnect", fmt.Errorf("turn.finished status = %q, want completed", status), "")
			}
			break
		}
	}
	rep.SSE.LastEventID = lastID
	rep.SSE.Text += replayText.String()
	if rep.SSE.ReplayEvents == 0 {
		return fail("sse.reconnect", errors.New("no events replayed after Last-Event-ID"), "")
	}
	ok("sse.reconnect", fmt.Sprintf("Last-Event-ID=%d replayed %d events, ids %d..%d",
		first.ID, rep.SSE.ReplayEvents, first.ID+1, lastID))

	msgs, err := c.messages(ctx, sess.ID)
	if err != nil {
		return fail("messages", err, "")
	}
	var assistant string
	for _, m := range msgs {
		if m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
			assistant = m.Content
		}
	}
	if assistant == "" {
		return fail("messages", errors.New("no assistant content"), "")
	}
	if assistant != rep.SSE.Text {
		return fail("messages", fmt.Errorf("assistant content %q does not match replayed deltas %q",
			assistant, rep.SSE.Text), "")
	}
	ok("messages", fmt.Sprintf("%d messages; assistant=%q", len(msgs), assistant))

	toolContent := make(map[string]string)
	if opts.sandbox || opts.credential || opts.mcp {
		for _, m := range msgs {
			if m.Role == "tool" {
				toolContent[m.ToolCallID] = m.Content
			}
		}
	}
	if opts.sandbox {
		var allowed struct {
			ExitCode int    `json:"exit_code"`
			Stdout   string `json:"stdout"`
		}
		if raw := toolContent["call_demo_2"]; raw == "" {
			return fail("sandbox.allowlist", errors.New("missing run_command ls tool result"), "")
		} else if err := json.Unmarshal([]byte(raw), &allowed); err != nil {
			return fail("sandbox.allowlist", fmt.Errorf("decode ls result: %w", err), raw)
		} else if allowed.ExitCode != 0 || !strings.Contains(allowed.Stdout, "hello.txt") {
			return fail("sandbox.allowlist",
				fmt.Errorf("ls exit=%d stdout=%q, want exit 0 and hello.txt", allowed.ExitCode, allowed.Stdout), raw)
		}
		ok("sandbox.allowlist", fmt.Sprintf("ls exit=%d stdout=%q", allowed.ExitCode, strings.TrimSpace(allowed.Stdout)))

		var denied struct {
			Error string `json:"error"`
		}
		if raw := toolContent["call_demo_3"]; raw == "" {
			return fail("sandbox.denied", errors.New("missing run_command rm tool result"), "")
		} else if err := json.Unmarshal([]byte(raw), &denied); err != nil {
			return fail("sandbox.denied", fmt.Errorf("decode rm result: %w", err), raw)
		} else if denied.Error != "denied" {
			return fail("sandbox.denied", fmt.Errorf("rm result error=%q, want denied", denied.Error), raw)
		}
		ok("sandbox.denied", "rm rejected before execution")
	}

	if opts.credential {
		var allowedHTTP struct {
			Status  int               `json:"status"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		}
		raw := toolContent["call_cred_allowed"]
		if raw == "" {
			return fail("credential.inject", errors.New("missing allowed http_request tool result"), "")
		}
		if err := json.Unmarshal([]byte(raw), &allowedHTTP); err != nil {
			return fail("credential.inject", fmt.Errorf("decode allowed http_request result: %w", err), raw)
		}
		if allowedHTTP.Status != http.StatusOK {
			return fail("credential.inject", fmt.Errorf("allowed target status = %d, want 200", allowedHTTP.Status), raw)
		}
		var targetBody struct {
			OK         bool   `json:"ok"`
			Authorized bool   `json:"authorized"`
			Resource   string `json:"resource"`
		}
		if err := json.Unmarshal([]byte(allowedHTTP.Body), &targetBody); err != nil {
			return fail("credential.inject", fmt.Errorf("decode target body: %w", err), allowedHTTP.Body)
		}
		if !targetBody.OK || !targetBody.Authorized || targetBody.Resource != "allowed" {
			return fail("credential.inject", fmt.Errorf("target body = %+v, want ok+authorized allowed", targetBody), allowedHTTP.Body)
		}
		for name := range allowedHTTP.Headers {
			if strings.EqualFold(name, "set-cookie") {
				return fail("credential.inject", fmt.Errorf("http_request result leaked response header %q", name), raw)
			}
		}

		stats, err := c.targetStats(ctx, opts.targetURL)
		if err != nil {
			return fail("credential.inject", err, "")
		}
		if stats.AllowedHits != 1 || stats.ForbiddenHits != 0 || stats.UnauthorizedHits != 0 {
			return fail("credential.inject",
				fmt.Errorf("target stats = allowed:%d forbidden:%d unauthorized:%d, want 1/0/0",
					stats.AllowedHits, stats.ForbiddenHits, stats.UnauthorizedHits), "")
		}
		ok("credential.inject", "GET /v1/allowed status=200 authorized=true; target hits=1/0/0; Set-Cookie stripped")

		var forbiddenErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		raw = toolContent["call_cred_forbidden"]
		if raw == "" {
			return fail("credential.scope_denied", errors.New("missing scope-denied http_request tool result"), "")
		}
		if err := json.Unmarshal([]byte(raw), &forbiddenErr); err != nil {
			return fail("credential.scope_denied", fmt.Errorf("decode forbidden result: %w", err), raw)
		}
		if forbiddenErr.Error != "denied" || !strings.Contains(forbiddenErr.Message, "credential scope denied") {
			return fail("credential.scope_denied",
				fmt.Errorf("forbidden result error=%q message=%q, want denied/credential scope denied",
					forbiddenErr.Error, forbiddenErr.Message), raw)
		}
		stats, err = c.targetStats(ctx, opts.targetURL)
		if err != nil {
			return fail("credential.scope_denied", err, "")
		}
		if stats.AllowedHits != 1 || stats.ForbiddenHits != 0 || stats.UnauthorizedHits != 0 {
			return fail("credential.scope_denied",
				fmt.Errorf("target stats after denial = allowed:%d forbidden:%d unauthorized:%d, want 1/0/0",
					stats.AllowedHits, stats.ForbiddenHits, stats.UnauthorizedHits), "")
		}
		ok("credential.scope_denied", "GET /v1/forbidden denied by lease scope before egress")

		var missingErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		raw = toolContent["call_cred_missing"]
		if raw == "" {
			return fail("credential.lease_denied", errors.New("missing unknown-credential tool result"), "")
		}
		if err := json.Unmarshal([]byte(raw), &missingErr); err != nil {
			return fail("credential.lease_denied", fmt.Errorf("decode missing-credential result: %w", err), raw)
		}
		if missingErr.Error != "credential_invalid" || !strings.Contains(missingErr.Message, "unknown credential") {
			return fail("credential.lease_denied",
				fmt.Errorf("missing-credential result error=%q message=%q, want credential_invalid/unknown credential",
					missingErr.Error, missingErr.Message), raw)
		}
		stats, err = c.targetStats(ctx, opts.targetURL)
		if err != nil {
			return fail("credential.lease_denied", err, "")
		}
		if stats.AllowedHits != 1 || stats.ForbiddenHits != 0 || stats.UnauthorizedHits != 0 {
			return fail("credential.lease_denied",
				fmt.Errorf("target stats after unknown credential = allowed:%d forbidden:%d unauthorized:%d, want 1/0/0",
					stats.AllowedHits, stats.ForbiddenHits, stats.UnauthorizedHits), "")
		}
		ok("credential.lease_denied", "unknown credential denied before tool invocation (fail-closed)")

		var privateErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		raw = toolContent["call_cred_private"]
		if raw == "" {
			return fail("credential.private_target_denied", errors.New("missing uncredentialed private-target result"), "")
		}
		if err := json.Unmarshal([]byte(raw), &privateErr); err != nil {
			return fail("credential.private_target_denied", fmt.Errorf("decode private-target result: %w", err), raw)
		}
		if privateErr.Error != "denied" || !strings.Contains(privateErr.Message, "private or loopback") {
			return fail("credential.private_target_denied",
				fmt.Errorf("private-target result error=%q message=%q, want denied/private or loopback",
					privateErr.Error, privateErr.Message), raw)
		}
		stats, err = c.targetStats(ctx, opts.targetURL)
		if err != nil {
			return fail("credential.private_target_denied", err, "")
		}
		if stats.AllowedHits != 1 || stats.ForbiddenHits != 0 || stats.UnauthorizedHits != 0 {
			return fail("credential.private_target_denied",
				fmt.Errorf("target stats after private denial = allowed:%d forbidden:%d unauthorized:%d, want 1/0/0",
					stats.AllowedHits, stats.ForbiddenHits, stats.UnauthorizedHits), "")
		}
		ok("credential.private_target_denied", "uncredentialed http_request to loopback target denied before egress")
	}

	if opts.mcp {
		pingRaw := toolContent["call_mcp_ping"]
		if pingRaw == "" {
			return fail("mcp.tool_call", errors.New("missing mcp_acceptance_ping tool result"), "")
		}
		if strings.TrimSpace(pingRaw) != "pong:hello-mcp" {
			return fail("mcp.tool_call",
				fmt.Errorf("mcp_acceptance_ping result = %q, want %q", strings.TrimSpace(pingRaw), "pong:hello-mcp"), pingRaw)
		}
		ok("mcp.tool_call", "mcp_acceptance_ping returned flattened text pong:hello-mcp")

		failRaw := toolContent["call_mcp_fail"]
		if failRaw == "" {
			return fail("mcp.error", errors.New("missing mcp_acceptance_fail tool result"), "")
		}
		if strings.TrimSpace(failRaw) != "remote boom" {
			return fail("mcp.error",
				fmt.Errorf("mcp_acceptance_fail result = %q, want remote boom", strings.TrimSpace(failRaw)), failRaw)
		}
		ok("mcp.error", "remote isError=true result normalized to error outcome with content remote boom")

		listRaw := toolContent["call_mcp_list_resources"]
		if listRaw == "" {
			return fail("mcp.resources_list", errors.New("missing mcp_acceptance_list_resources tool result"), "")
		}
		var listing struct {
			Resources []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"resources"`
			ResourceTemplates []struct {
				URITemplate string `json:"uriTemplate"`
				Name        string `json:"name"`
			} `json:"resourceTemplates"`
		}
		if err := json.Unmarshal([]byte(listRaw), &listing); err != nil {
			return fail("mcp.resources_list", fmt.Errorf("decode list_resources result: %w", err), listRaw)
		}
		foundResource := false
		for _, r := range listing.Resources {
			if r.URI == "acceptance://greeting" && r.Name == "greeting" {
				foundResource = true
			}
		}
		foundTemplate := false
		for _, t := range listing.ResourceTemplates {
			if t.URITemplate == "acceptance://{name}" && t.Name == "acceptance-resource" {
				foundTemplate = true
			}
		}
		if !foundResource || !foundTemplate {
			return fail("mcp.resources_list",
				fmt.Errorf("list_resources resource=%t template=%t, want both from fixture", foundResource, foundTemplate), listRaw)
		}
		ok("mcp.resources_list", fmt.Sprintf("mcp_acceptance_list_resources returned %d resource(s) + %d template(s)",
			len(listing.Resources), len(listing.ResourceTemplates)))

		readRaw := toolContent["call_mcp_read_resource"]
		if readRaw == "" {
			return fail("mcp.resource_read", errors.New("missing mcp_acceptance_read_resource tool result"), "")
		}
		if !strings.Contains(readRaw, "hello resource") ||
			!strings.Contains(readRaw, "[binary resource acceptance://greeting/blob (application/octet-stream), base64 length 8]") ||
			!strings.Contains(readRaw, "AAECAw==") {
			return fail("mcp.resource_read",
				errors.New("read_resource result missing rendered text content or binary blob marker/base64 payload"), readRaw)
		}
		ok("mcp.resource_read", "mcp_acceptance_read_resource rendered text content and base64 blob marker")

		promptsRaw := toolContent["call_mcp_list_prompts"]
		if promptsRaw == "" {
			return fail("mcp.prompts_list", errors.New("missing mcp_acceptance_list_prompts tool result"), "")
		}
		var promptListing struct {
			Prompts []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Arguments   []struct {
					Name     string `json:"name"`
					Required bool   `json:"required"`
				} `json:"arguments"`
			} `json:"prompts"`
		}
		if err := json.Unmarshal([]byte(promptsRaw), &promptListing); err != nil {
			return fail("mcp.prompts_list", fmt.Errorf("decode list_prompts result: %w", err), promptsRaw)
		}
		reviewFound := false
		mediaFound := false
		for _, p := range promptListing.Prompts {
			switch p.Name {
			case "review":
				hasPath, hasTone := false, false
				for _, arg := range p.Arguments {
					if arg.Name == "path" && arg.Required {
						hasPath = true
					}
					if arg.Name == "tone" && !arg.Required {
						hasTone = true
					}
				}
				reviewFound = hasPath && hasTone && p.Description == "Acceptance review prompt"
			case "media":
				mediaFound = p.Description == "Acceptance media prompt"
			}
		}
		if !reviewFound || !mediaFound {
			return fail("mcp.prompts_list",
				fmt.Errorf("list_prompts review=%t media=%t, want both from fixture", reviewFound, mediaFound), promptsRaw)
		}
		ok("mcp.prompts_list", fmt.Sprintf("mcp_acceptance_list_prompts returned %d prompt(s) with review arguments + media", len(promptListing.Prompts)))

		reviewRaw := toolContent["call_mcp_get_prompt_review"]
		if reviewRaw == "" {
			return fail("mcp.prompt_get", errors.New("missing mcp_acceptance_get_prompt review result"), "")
		}
		wantReview := "user: Please review hello.txt (brief)\n\nassistant: I will review."
		if strings.TrimSpace(reviewRaw) != wantReview {
			return fail("mcp.prompt_get",
				fmt.Errorf("get_prompt review result = %q, want %q", strings.TrimSpace(reviewRaw), wantReview), reviewRaw)
		}
		mediaRaw := toolContent["call_mcp_get_prompt_media"]
		if mediaRaw == "" {
			return fail("mcp.prompt_get", errors.New("missing mcp_acceptance_get_prompt media result"), "")
		}
		for _, wantPart := range []string{
			"user: look",
			"assistant: [image image/png, base64 length 12]",
			"user: [binary resource acceptance://greeting/blob (application/octet-stream), base64 length 8]\nAAECAw==",
		} {
			if !strings.Contains(mediaRaw, wantPart) {
				return fail("mcp.prompt_get",
					fmt.Errorf("get_prompt media result missing %q", wantPart), mediaRaw)
			}
		}
		ok("mcp.prompt_get", "mcp_acceptance_get_prompt rendered review args and media image/embedded resource markers")

		mutateRaw := toolContent["call_mcp_mutate"]
		if strings.TrimSpace(mutateRaw) != "catalog mutated" {
			return fail("mcp.list_changed",
				fmt.Errorf("mcp_acceptance_mutate result = %q, want catalog mutated", strings.TrimSpace(mutateRaw)), mutateRaw)
		}
		freshRaw := toolContent["call_mcp_fresh"]
		if strings.TrimSpace(freshRaw) != "fresh ok" {
			return fail("mcp.list_changed",
				fmt.Errorf("mcp_acceptance_fresh result = %q, want fresh ok after list_changed refresh", strings.TrimSpace(freshRaw)), freshRaw)
		}
		afterRaw := toolContent["call_mcp_list_resources_after"]
		if !strings.Contains(afterRaw, "acceptance://greeting") || !strings.Contains(afterRaw, "acceptance://{name}") {
			return fail("mcp.list_changed",
				errors.New("list_resources helper lost entries after catalog refresh"), afterRaw)
		}
		ok("mcp.list_changed", "notifications/tools/list_changed refresh added mcp_acceptance_fresh and preserved resource helpers")

		mutateAgainRaw := toolContent["call_mcp_mutate_again"]
		if !strings.Contains(mutateAgainRaw, `"unknown_tool"`) || !strings.Contains(mutateAgainRaw, "not registered") {
			return fail("mcp.catalog_replace",
				fmt.Errorf("removed mcp_acceptance_mutate result = %q, want unknown_tool/not registered", strings.TrimSpace(mutateAgainRaw)), mutateAgainRaw)
		}
		ok("mcp.catalog_replace", "atomic catalog swap removed mcp_acceptance_mutate; call rejected with unknown_tool")

		rootsRaw := toolContent["call_mcp_roots"]
		if rootsRaw == "" {
			return fail("mcp.roots_list", errors.New("missing mcp_acceptance_roots tool result"), "")
		}
		var rootsResult struct {
			Advertised  bool `json:"advertised"`
			ListChanged bool `json:"listChanged"`
			Response    struct {
				Roots []struct {
					URI  string `json:"uri"`
					Name string `json:"name"`
				} `json:"roots"`
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(rootsRaw), &rootsResult); err != nil {
			return fail("mcp.roots_list", fmt.Errorf("decode roots result: %w", err), rootsRaw)
		}
		absWorkspace, err := filepath.Abs(opts.workspace)
		if err != nil {
			return fail("mcp.roots_list", fmt.Errorf("resolve workspace: %w", err), "")
		}
		wantRootURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(absWorkspace)}).String()
		if !rootsResult.Advertised || rootsResult.ListChanged || rootsResult.Response.Error != nil {
			return fail("mcp.roots_list",
				fmt.Errorf("roots capability advertised=%t listChanged=%t error=%+v, want advertised=true listChanged=false no error",
					rootsResult.Advertised, rootsResult.ListChanged, rootsResult.Response.Error), rootsRaw)
		}
		if len(rootsResult.Response.Roots) != 1 ||
			rootsResult.Response.Roots[0].Name != "workspace" ||
			rootsResult.Response.Roots[0].URI != wantRootURI {
			return fail("mcp.roots_list",
				fmt.Errorf("roots/list response = %+v, want single workspace root %q", rootsResult.Response.Roots, wantRootURI), rootsRaw)
		}
		ok("mcp.roots_list", fmt.Sprintf("mcp_acceptance_roots confirmed advertised roots (listChanged=false) with workspace root %s after catalog refresh", wantRootURI))
	}

	data, err := os.ReadFile(filepath.Join(opts.workspace, "hello.txt"))
	if err != nil {
		return fail("workspace", err, "")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fail("workspace", errors.New("hello.txt is empty"), "")
	}
	ok("workspace", fmt.Sprintf("hello.txt: %q", strings.TrimSpace(string(data))))

	auditEvents, err := c.audit(ctx, sess.ID)
	if err != nil {
		return fail("audit.list", err, "")
	}
	want := map[string]bool{
		"session.create": false,
		"turn.queued":    false,
		"turn.start":     false,
		"tool.start":     false,
		"tool.finish":    false,
		"turn.finish":    false,
	}
	for _, ev := range auditEvents {
		if _, ok := want[ev.Action]; ok {
			want[ev.Action] = true
		}
	}
	for action, found := range want {
		if !found {
			return fail("audit.list", fmt.Errorf("missing audit action %s", action), "")
		}
	}
	ok("audit.list", fmt.Sprintf("%d events include the full turn lifecycle", len(auditEvents)))

	if opts.sandbox {
		var allowed, denied bool
		for _, ev := range auditEvents {
			if ev.Action != "tool.finish" || ev.Target != "run_command" {
				continue
			}
			switch ev.Outcome {
			case "ok":
				allowed = true
			case "denied":
				denied = true
			}
		}
		if !allowed || !denied {
			return fail("sandbox.audit",
				fmt.Errorf("run_command audit outcomes: ok=%t denied=%t, want both", allowed, denied), "")
		}
		ok("sandbox.audit", "run_command audit records both ok and denied outcomes")
	}

	if opts.mcp {
		startOK := make(map[string]bool)
		finish := make(map[string]map[string]bool)
		for _, ev := range auditEvents {
			if ev.Action != "tool.start" && ev.Action != "tool.finish" {
				continue
			}
			switch ev.Target {
			case "mcp_acceptance_ping", "mcp_acceptance_fail",
				"mcp_acceptance_list_resources", "mcp_acceptance_read_resource",
				"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
				"mcp_acceptance_mutate", "mcp_acceptance_fresh",
				"mcp_acceptance_roots":
			default:
				continue
			}
			switch ev.Action {
			case "tool.start":
				if ev.Outcome == "ok" {
					startOK[ev.Target] = true
				}
			case "tool.finish":
				if finish[ev.Target] == nil {
					finish[ev.Target] = map[string]bool{}
				}
				finish[ev.Target][ev.Outcome] = true
			}
		}
		// P56 audited 4 MCP tools; P57 audited 6 MCP tools; P58 added mutate/fresh
		// (8 MCP tools, with mutate finished ok then error after removal); P59 adds
		// roots/list (9 MCP tools).
		names := []string{
			"mcp_acceptance_ping", "mcp_acceptance_fail",
			"mcp_acceptance_list_resources", "mcp_acceptance_read_resource",
			"mcp_acceptance_list_prompts", "mcp_acceptance_get_prompt",
			"mcp_acceptance_mutate", "mcp_acceptance_fresh",
			"mcp_acceptance_roots",
		}
		for _, name := range names {
			if !startOK[name] {
				return fail("mcp.audit", fmt.Errorf("missing ok tool.start for %s", name), "")
			}
		}
		wantOutcome := map[string][]string{
			"mcp_acceptance_ping":           {"ok"},
			"mcp_acceptance_fail":           {"error"},
			"mcp_acceptance_list_resources": {"ok"},
			"mcp_acceptance_read_resource":  {"ok"},
			"mcp_acceptance_list_prompts":   {"ok"},
			"mcp_acceptance_get_prompt":     {"ok"},
			"mcp_acceptance_mutate":         {"ok", "error"},
			"mcp_acceptance_fresh":          {"ok"},
			"mcp_acceptance_roots":          {"ok"},
		}
		for _, name := range names {
			for _, want := range wantOutcome[name] {
				if !finish[name][want] {
					return fail("mcp.audit",
						fmt.Errorf("tool.finish outcomes for %s = %v, want %s", name, finish[name], want), "")
				}
			}
		}
		ok("mcp.audit", "tool.start/tool.finish recorded for 9 MCP tools; outcomes ping/helpers/fresh/roots=ok fail=error mutate=ok+error")
	}

	if opts.credential {
		issued := 0
		revoked := 0
		useOK := 0
		useScopeDenied := 0
		leaseDenied := false
		issuedIDs := make(map[string]bool)
		revokedIDs := make(map[string]bool)
		for _, ev := range auditEvents {
			if ev.Actor != "cred" {
				continue
			}
			detail := make(map[string]any)
			if len(ev.Detail) > 0 {
				_ = json.Unmarshal(ev.Detail, &detail)
			}
			leaseID, _ := detail["lease_id"].(string)
			reason, _ := detail["reason"].(string)
			switch ev.Action {
			case "cred.lease.issued":
				if ev.Outcome != "ok" || ev.Target != "acceptance-api" {
					continue
				}
				if detail["tool"] != "http_request" || leaseID == "" {
					return fail("credential.audit", fmt.Errorf("bad issued detail: %s", string(ev.Detail)), "")
				}
				issued++
				issuedIDs[leaseID] = true
			case "cred.lease.revoked":
				if ev.Outcome != "ok" || ev.Target != "acceptance-api" || leaseID == "" {
					return fail("credential.audit", fmt.Errorf("bad revoked event: target=%q detail=%s", ev.Target, string(ev.Detail)), "")
				}
				revoked++
				revokedIDs[leaseID] = true
			case "cred.use":
				status, _ := detail["status"].(float64)
				switch ev.Outcome {
				case "ok":
					if ev.Target == "acceptance-api" && detail["host"] == "127.0.0.1" &&
						detail["method"] == "GET" && status == 200 {
						useOK++
					}
				case "denied":
					if ev.Target == "acceptance-api" && reason == "scope_denied" {
						useScopeDenied++
					}
				}
			case "cred.lease.denied":
				if ev.Outcome == "denied" && ev.Target == "acceptance-missing" &&
					reason == "credential_not_configured" {
					leaseDenied = true
				}
			}
		}
		if issued != 2 || revoked != 2 {
			return fail("credential.audit",
				fmt.Errorf("lease audit issued=%d revoked=%d, want 2/2", issued, revoked), "")
		}
		for id := range issuedIDs {
			if !revokedIDs[id] {
				return fail("credential.audit", fmt.Errorf("issued lease %s was not revoked", id), "")
			}
		}
		if useOK != 1 || useScopeDenied != 1 || !leaseDenied {
			return fail("credential.audit",
				fmt.Errorf("cred.use ok=%d scope_denied=%d lease.denied=%t, want 1/1/true",
					useOK, useScopeDenied, leaseDenied), "")
		}
		ok("credential.audit",
			fmt.Sprintf("cred.lease.issued=%d revoked=%d; cred.use ok+scope_denied; cred.lease.denied recorded", issued, revoked))

		needle := opts.credentialSecret
		var haystack strings.Builder
		haystack.WriteString(rep.SSE.Text)
		haystack.WriteString(assistant)
		for _, m := range msgs {
			haystack.WriteString(m.Role)
			haystack.WriteString(m.Content)
			haystack.WriteString(m.Name)
			haystack.WriteString(m.ToolCallID)
		}
		for _, ev := range auditEvents {
			haystack.WriteString(ev.Actor)
			haystack.WriteString(ev.Action)
			haystack.WriteString(ev.Outcome)
			haystack.WriteString(ev.Target)
			haystack.Write(ev.Detail)
		}
		if strings.Contains(haystack.String(), needle) {
			return fail("credential.secret_safe",
				errors.New("credential secret value appeared in SSE text, messages, tool results or audit details"), "")
		}
		ok("credential.secret_safe", "secret absent from SSE text, messages, tool results and audit details")
	}

	var verify struct {
		OK        bool   `json:"ok"`
		Checked   int64  `json:"checked"`
		BrokenSeq int64  `json:"broken_seq"`
		Reason    string `json:"reason"`
	}
	if err := c.getJSON(ctx, "/v1/audit/verify", &verify); err != nil {
		return fail("audit.verify", err, "")
	}
	if !verify.OK {
		return fail("audit.verify", fmt.Errorf("hash chain broken at seq %d: %s", verify.BrokenSeq, verify.Reason), "")
	}
	if verify.Checked <= 0 {
		return fail("audit.verify", errors.New("hash chain checked 0 events"), "")
	}
	ok("audit.verify", fmt.Sprintf("hash chain ok, %d events checked", verify.Checked))

	rep.Result = "passed"
	rep.DurationMS = time.Since(start).Milliseconds()
	return rep, nil
}

type client struct {
	base  string
	token string
	http  *http.Client
}

func (c *client) health(ctx context.Context) error {
	var out map[string]any
	if err := c.getJSON(ctx, "/v1/healthz", &out); err != nil {
		return err
	}
	if out["status"] != "ok" {
		return fmt.Errorf("status = %v", out["status"])
	}
	return nil
}

type sessionCreated struct {
	ID string `json:"id"`
}

type turnCreated struct {
	TurnID string `json:"turn_id"`
}

func (c *client) createSession(ctx context.Context, workspace string) (sessionCreated, error) {
	var out sessionCreated
	body := map[string]any{
		"title":     "P6 acceptance",
		"provider":  "openai",
		"model":     "demo-model",
		"workspace": workspace,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", body, &out); err != nil {
		return out, err
	}
	if out.ID == "" {
		return out, errors.New("empty session id")
	}
	return out, nil
}

func (c *client) submitTurn(ctx context.Context, sessionID, input string) (turnCreated, error) {
	var out turnCreated
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/"+sessionID+"/turns",
		map[string]any{"input": input}, &out); err != nil {
		return out, err
	}
	if out.TurnID == "" {
		return out, errors.New("empty turn id")
	}
	return out, nil
}

func (c *client) waitTurn(ctx context.Context, sessionID, turnID, want string) (map[string]any, error) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var out struct {
			Turns []map[string]any `json:"turns"`
		}
		if err := c.getJSON(ctx, "/v1/sessions/"+sessionID+"/turns", &out); err != nil {
			return nil, err
		}
		for _, turn := range out.Turns {
			if id, _ := turn["id"].(string); id != turnID {
				continue
			}
			status, _ := turn["status"].(string)
			if status == want {
				return turn, nil
			}
			switch status {
			case "failed", "cancelled", "interrupted":
				return turn, fmt.Errorf("turn %s ended as %s (error_code=%v)", turnID, status, turn["error_code"])
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for turn %s: %w", turnID, ctx.Err())
		case <-ticker.C:
		}
	}
}

type message struct {
	Role       string `json:"role"`
	Name       string `json:"name,omitempty"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
}

func (c *client) messages(ctx context.Context, sessionID string) ([]message, error) {
	var out struct {
		Messages []message `json:"messages"`
	}
	if err := c.getJSON(ctx, "/v1/sessions/"+sessionID+"/messages", &out); err != nil {
		return nil, err
	}
	return out.Messages, nil
}

type auditEvent struct {
	Actor   string          `json:"actor"`
	Action  string          `json:"action"`
	Outcome string          `json:"outcome"`
	Target  string          `json:"target"`
	Detail  json.RawMessage `json:"detail"`
}

type targetStats struct {
	AllowedHits      int64 `json:"allowed_hits"`
	ForbiddenHits    int64 `json:"forbidden_hits"`
	UnauthorizedHits int64 `json:"unauthorized_hits"`
}

func (c *client) targetStats(ctx context.Context, targetURL string) (targetStats, error) {
	var out targetStats
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(targetURL, "/")+"/__stats", nil)
	if err != nil {
		return out, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("get target stats: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return out, fmt.Errorf("get target stats: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("decode target stats: %w", err)
	}
	return out, nil
}

func (c *client) audit(ctx context.Context, sessionID string) ([]auditEvent, error) {
	var out struct {
		Events []auditEvent `json:"events"`
	}
	if err := c.getJSON(ctx, "/v1/sessions/"+sessionID+"/audit", &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

type sseEvent struct {
	ID    int64
	Event string
	Data  map[string]any
}

type sseStream struct {
	body      io.ReadCloser
	sc        *bufio.Scanner
	Truncated bool
}

func (c *client) openEvents(ctx context.Context, sessionID string, lastID int64) (*sseStream, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v1/sessions/"+sessionID+"/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "text/event-stream")
	if lastID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("open events: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("open events: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	return &sseStream{
		body:      resp.Body,
		sc:        sc,
		Truncated: resp.Header.Get("X-SSE-Replay-Truncated") == "true",
	}, nil
}

func (s *sseStream) Close() error {
	if s == nil || s.body == nil {
		return nil
	}
	return s.body.Close()
}

func (s *sseStream) next() (sseEvent, error) {
	var (
		id    int64
		event string
		data  []string
	)
	for s.sc.Scan() {
		line := s.sc.Text()
		switch {
		case line == "":
			if event == "" {
				continue
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &payload); err != nil {
				return sseEvent{}, fmt.Errorf("decode event %q: %w", event, err)
			}
			return sseEvent{ID: id, Event: event, Data: payload}, nil
		case strings.HasPrefix(line, ":"):
			// keepalive
		case strings.HasPrefix(line, "id:"):
			parsed, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64)
			if err != nil {
				return sseEvent{}, fmt.Errorf("decode event id: %w", err)
			}
			id = parsed
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := s.sc.Err(); err != nil {
		return sseEvent{}, fmt.Errorf("read events: %w", err)
	}
	return sseEvent{}, io.EOF
}

func readUntilDelta(stream *sseStream, turnID string) (sseEvent, int, error) {
	before := 0
	for {
		ev, err := stream.next()
		if err != nil {
			return sseEvent{}, before, err
		}
		if id, _ := ev.Data["turn_id"].(string); id != "" && id != turnID {
			continue
		}
		before++
		if ev.Event == "message.delta" {
			return ev, before, nil
		}
	}
}

func (c *client) getJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, nil, out)
}

func (c *client) publicGetJSON(ctx context.Context, path string, out any) error {
	status, _, body, err := c.publicGet(ctx, path)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("GET %s: status %d: %s", path, status, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode GET %s: %w", path, err)
	}
	return nil
}

func (c *client) publicGet(ctx context.Context, path string) (int, http.Header, []byte, error) {
	return c.publicRequest(ctx, http.MethodGet, path)
}

func (c *client) publicRequest(ctx context.Context, method, path string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	// Deliberately no Authorization header: I2 public endpoints must not need it.
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, body, nil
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
		return err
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

func checkStandardHeaders(hdr http.Header) error {
	if got := hdr.Get("Cache-Control"); got != "no-store" {
		return fmt.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := hdr.Get("X-Content-Type-Options"); got != "nosniff" {
		return fmt.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	return nil
}

func errorCode(body []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return ""
	}
	return env.Error.Code
}

func checkNDJSONTail(body []byte, maxLines int) (int, error) {
	if len(body) == 0 {
		return 0, nil
	}
	if !bytes.HasSuffix(body, []byte("\n")) {
		return 0, errors.New("trace tail does not end with a newline")
	}
	lines := bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"))
	if len(lines) > maxLines {
		return 0, fmt.Errorf("trace tail returned %d lines, want <= %d", len(lines), maxLines)
	}
	for i, line := range lines {
		if !json.Valid(line) {
			return 0, fmt.Errorf("trace tail line %d is not valid JSON", i+1)
		}
	}
	return len(lines), nil
}

func markdownPath(jsonPath string) string {
	ext := filepath.Ext(jsonPath)
	return strings.TrimSuffix(jsonPath, ext) + ".md"
}

func writeReport(path string, rep *report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# agent-runtime acceptance report\n\n")
	fmt.Fprintf(&b, "- **Result**: %s\n", strings.ToUpper(rep.Result))
	if rep.Error != "" {
		fmt.Fprintf(&b, "- **Error**: %s\n", rep.Error)
	}
	fmt.Fprintf(&b, "- **Generated**: %s\n", rep.GeneratedAt)
	fmt.Fprintf(&b, "- **Version**: %s (%s), schema v%d\n",
		rep.Version.Version, rep.Version.Commit, rep.Version.SchemaVersion)
	fmt.Fprintf(&b, "- **Base URL**: %s\n", rep.BaseURL)
	fmt.Fprintf(&b, "- **Session**: %s\n", rep.SessionID)
	fmt.Fprintf(&b, "- **Turn**: %s\n", rep.TurnID)
	fmt.Fprintf(&b, "- **Sandbox**: %t\n", rep.Sandbox)
	fmt.Fprintf(&b, "- **Credential proxy**: %t\n", rep.Credential)
	fmt.Fprintf(&b, "- **MCP adapter**: %t\n", rep.MCP)
	fmt.Fprintf(&b, "- **Data retention / gc**: %t\n", rep.GC)
	fmt.Fprintf(&b, "- **Duration**: %d ms\n\n", rep.DurationMS)
	fmt.Fprintf(&b, "## SSE reconnect\n\n")
	fmt.Fprintf(&b, "- First event id: %d\n", rep.SSE.FirstEventID)
	fmt.Fprintf(&b, "- Last event id: %d\n", rep.SSE.LastEventID)
	fmt.Fprintf(&b, "- Events before break: %d\n", rep.SSE.EventsBefore)
	fmt.Fprintf(&b, "- Replayed events: %d\n", rep.SSE.ReplayEvents)
	fmt.Fprintf(&b, "- Replay truncated: %t\n", rep.SSE.Truncated)
	fmt.Fprintf(&b, "- Reconstructed text: `%s`\n\n", rep.SSE.Text)
	fmt.Fprintf(&b, "## Checks\n\n")
	fmt.Fprintf(&b, "| Check | Result | Detail |\n|---|---|---|\n")
	for _, c := range rep.Checks {
		state := "PASS"
		if !c.OK {
			state = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", c.Name, state, strings.ReplaceAll(c.Detail, "|", "\\|"))
	}
	return os.WriteFile(markdownPath(path), []byte(b.String()), 0o644)
}
