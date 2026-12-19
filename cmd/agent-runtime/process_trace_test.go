package main

// Process lifecycle trace integration: run() must leave both halves of the
// process lifetime in the NDJSON stream. The stop event is emitted from the
// deferred teardown immediately before tracing.Close(), so it is visible after
// the subcommand returns, whether the command succeeded or failed. serve's
// SIGTERM/SIGINT path returns through the same deferred teardown.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/buildinfo"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

type processTraceEvent struct {
	Level string         `json:"level"`
	Trace string         `json:"trace"`
	Event string         `json:"event"`
	KV    map[string]any `json:"kv"`
}

func readProcessTrace(t *testing.T, dir string) []processTraceEvent {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "tracekit-*.ndjson"))
	if err != nil {
		t.Fatalf("glob trace segments: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no trace segments in %s", dir)
	}
	var out []processTraceEvent
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev processTraceEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				_ = f.Close()
				t.Fatalf("decode %s: %v (%q)", name, err, line)
			}
			out = append(out, ev)
		}
		if err := sc.Err(); err != nil {
			_ = f.Close()
			t.Fatalf("scan %s: %v", name, err)
		}
		_ = f.Close()
	}
	return out
}

func findProcessTrace(events []processTraceEvent, name string) (processTraceEvent, int, bool) {
	for i, ev := range events {
		if ev.Event == name {
			return ev, i, true
		}
	}
	return processTraceEvent{}, -1, false
}

func TestProcessLifecycleTrace(t *testing.T) {
	cases := []struct {
		name    string
		args    func(dataDir string) []string
		wantErr bool
	}{
		{
			name: "success",
			args: func(dataDir string) []string {
				return []string{"token", "list", "--data-dir", dataDir}
			},
		},
		{
			name: "error",
			args: func(dataDir string) []string {
				return []string{"token", "bogus", "--data-dir", dataDir}
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			traceDir := t.TempDir()
			dataDir := t.TempDir()
			t.Setenv("AGENT_TRACE", "on")
			t.Setenv("AGENT_TRACE_DIR", traceDir)
			t.Setenv("AGENT_TRACE_LEVEL", "trace")

			if _, _, err := runCLICapture(t, tc.args(dataDir)...); (err != nil) != tc.wantErr {
				t.Fatalf("run error = %v, wantErr %v", err, tc.wantErr)
			}

			// Close() flushed the segment after the deferred stop event, so both
			// halves must be on disk without an explicit Flush in this test.
			events := readProcessTrace(t, traceDir)
			start, startIdx, ok := findProcessTrace(events, "process.start")
			if !ok {
				t.Fatalf("missing process.start; events=%+v", events)
			}
			stop, stopIdx, ok := findProcessTrace(events, "process.stop")
			if !ok {
				t.Fatalf("missing process.stop; events=%+v", events)
			}
			if stopIdx <= startIdx {
				t.Fatalf("process.stop at %d, want after process.start at %d", stopIdx, startIdx)
			}
			if start.Trace != stop.Trace {
				t.Fatalf("process.start trace = %q, process.stop trace = %q, want shared process trace", start.Trace, stop.Trace)
			}

			for label, ev := range map[string]processTraceEvent{"start": start, "stop": stop} {
				if ev.Level != "info" {
					t.Errorf("process.%s level = %q, want info", label, ev.Level)
				}
				if ev.Trace == "" || ev.Trace == "0" {
					t.Errorf("process.%s has no trace id: %+v", label, ev)
				}
				if got := ev.KV["command"]; got != "token" {
					t.Errorf("process.%s command = %v, want token", label, got)
				}
				if got := ev.KV["version"]; got != buildinfo.Version {
					t.Errorf("process.%s version = %v, want %q", label, got, buildinfo.Version)
				}
				if got := ev.KV["commit"]; got != buildinfo.Commit {
					t.Errorf("process.%s commit = %v, want %q", label, got, buildinfo.Commit)
				}
			}

			dur, ok := stop.KV["dur"].(float64)
			if !ok || dur < 0 {
				t.Fatalf("process.stop dur = %v, want non-negative nanoseconds", stop.KV["dur"])
			}
		})
	}
}

// TestProcessStopOnServeShutdown starts the real serve loop on a loopback
// listener, cancels its root context (the same path SIGTERM/SIGINT and the
// Windows SCM take), and asserts process.stop was flushed before the tracer
// closed.
func TestProcessStopOnServeShutdown(t *testing.T) {
	traceDir := t.TempDir()
	dataDir := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("AGENT_TRACE", "on")
	t.Setenv("AGENT_TRACE_DIR", traceDir)
	t.Setenv("AGENT_TRACE_LEVEL", "trace")

	addr := freeLoopbackAddr(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := fmt.Sprintf(`{"listen":%q,"data_dir":%q,"workspace_root":%q,"sandbox":{"enabled":false}}`,
		addr, dataDir, workspace)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runWithContext(ctx, []string{"serve", "--config", cfgPath}) }()

	waitForServeReady(t, addr, done)

	tokenBytes, err := os.ReadFile(filepath.Join(dataDir, "api-token"))
	if err != nil {
		cancel()
		t.Fatalf("read api token: %v", err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	baseURL := "http://" + addr

	status, healthTrace, body := serveTraceRequest(t, http.MethodGet, baseURL+"/v1/healthz", token, "")
	var sessionTrace string
	if status != http.StatusOK {
		cancel()
		t.Fatalf("GET /v1/healthz = %d %s", status, body)
	}
	sessionBody := fmt.Sprintf(`{"title":"trace","provider":"openai","model":"gpt-trace","workspace":%q}`, workspace)
	status, sessionTrace, body = serveTraceRequest(t, http.MethodPost, baseURL+"/v1/sessions", token, sessionBody)
	if status != http.StatusCreated {
		cancel()
		t.Fatalf("POST /v1/sessions = %d %s", status, body)
	}

	// The engine runs in a goroutine; wait until its recovery trace event is on
	// disk before cancelling so the shared-trace assertion is deterministic.
	engineEvent := waitForProcessTraceEvent(t, traceDir, "engine.recover")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v, want nil after context cancel", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop within 10s of context cancel")
	}

	events := readProcessTrace(t, traceDir)
	start, startIdx, ok := findProcessTrace(events, "process.start")
	if !ok {
		t.Fatalf("missing process.start; events=%+v", events)
	}
	stop, stopIdx, ok := findProcessTrace(events, "process.stop")
	if !ok {
		t.Fatalf("missing process.stop after serve shutdown; events=%+v", events)
	}
	if stopIdx <= startIdx {
		t.Fatalf("process.stop at %d, want after process.start at %d", stopIdx, startIdx)
	}
	if got := start.KV["command"]; got != "serve" {
		t.Fatalf("process.start command = %v, want serve", got)
	}
	if got := stop.KV["command"]; got != "serve" {
		t.Fatalf("process.stop command = %v, want serve", got)
	}
	if dur, ok := stop.KV["dur"].(float64); !ok || dur < 0 {
		t.Fatalf("process.stop dur = %v, want non-negative nanoseconds", stop.KV["dur"])
	}
	if start.Trace == "" || start.Trace == "0" {
		t.Fatalf("process.start has no trace id: %+v", start)
	}
	if stop.Trace != start.Trace {
		t.Fatalf("process.stop trace = %q, want process.start trace %q", stop.Trace, start.Trace)
	}
	if healthTrace != start.Trace || sessionTrace != start.Trace {
		t.Fatalf("response X-Trace-Id health=%q session=%q, want process trace %q", healthTrace, sessionTrace, start.Trace)
	}
	if engineEvent.Trace != start.Trace {
		t.Fatalf("engine.recover trace = %q, want process trace %q", engineEvent.Trace, start.Trace)
	}
	for _, name := range []string{"api.request", "session.create"} {
		ev, _, ok := findProcessTrace(events, name)
		if !ok {
			t.Fatalf("missing %s event; events=%+v", name, events)
		}
		if ev.Trace != start.Trace {
			t.Fatalf("%s trace = %q, want process trace %q", name, ev.Trace, start.Trace)
		}
	}
}

func serveTraceRequest(t *testing.T, method, url, token, body string) (int, string, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, url, err)
	}
	return resp.StatusCode, resp.Header.Get("X-Trace-Id"), string(respBody)
}

func waitForProcessTraceEvent(t *testing.T, dir, event string) processTraceEvent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := tracing.Flush(); err != nil {
			t.Fatalf("tracing.Flush: %v", err)
		}
		events := readProcessTrace(t, dir)
		if ev, _, ok := findProcessTrace(events, event); ok {
			return ev
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for trace event %q; events=%+v", event, events)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("release loopback port: %v", err)
	}
	return addr
}

func waitForServeReady(t *testing.T, addr string, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("serve exited before listening: %v", err)
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("serve did not listen on %s within 10s", addr)
}
