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
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/buildinfo"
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
