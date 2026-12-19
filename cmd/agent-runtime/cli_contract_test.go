package main

// CLI contract tests.
//
// The HTTP surface is pinned by internal/api/contract_p2x_test.go. The other
// public surface is the single binary itself: scripts and service managers rely
// on `version`, `help`, unknown-subcommand handling and per-flag errors keeping
// their exit status (0 vs non-zero) and message shapes. These tests call run()
// in-process and assert stdout/stderr/error for that surface.
//
// Tests never start a server, load a provider or touch the data directory: every
// case fails at the flag/argument layer, before config.Load. Tracing is forced
// off so a test run cannot write ./out segments.

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/buildinfo"
)

// runCLICapture swaps os.Stdout/os.Stderr for pipes around run() so the CLI's
// direct fmt.Println/Fprint output can be asserted. Tests are not parallel.
func runCLICapture(t *testing.T, args ...string) (stdout, stderr string, runErr error) {
	t.Helper()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}

	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() { b, _ := io.ReadAll(outR); outCh <- string(b) }()
	go func() { b, _ := io.ReadAll(errR); errCh <- string(b) }()

	runErr = run(args)
	_ = outW.Close()
	_ = errW.Close()
	stdout = <-outCh
	stderr = <-errCh
	_ = outR.Close()
	_ = errR.Close()
	return stdout, stderr, runErr
}

func TestCLIContractVersion(t *testing.T) {
	for _, arg := range []string{"version", "-version", "--version"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, err := runCLICapture(t, arg)
			if err != nil {
				t.Fatalf("%s returned error: %v", arg, err)
			}
			if want := buildinfo.String() + "\n"; stdout != want {
				t.Fatalf("%s stdout = %q, want %q", arg, stdout, want)
			}
			if stderr != "" {
				t.Fatalf("%s stderr = %q, want empty", arg, stderr)
			}
		})
	}
}

func TestCLIContractUsage(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "no args"},
		{name: "help", args: []string{"help"}},
		{name: "-h", args: []string{"-h"}},
		{name: "--help", args: []string{"--help"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLICapture(t, tc.args...)
			if err != nil {
				t.Fatalf("run(%v) returned error: %v", tc.args, err)
			}
			if stdout != "" {
				t.Fatalf("run(%v) stdout = %q, want empty", tc.args, stdout)
			}
			for _, want := range []string{
				"usage: agent-runtime",
				"serve", "run", "replay", "doctor", "token", "gc", "version",
			} {
				if !strings.Contains(stderr, want) {
					t.Fatalf("run(%v) usage missing %q:\n%s", tc.args, want, stderr)
				}
			}
		})
	}
}

func TestCLIContractUnknownSubcommand(t *testing.T) {
	stdout, stderr, err := runCLICapture(t, "bogus")
	if err == nil {
		t.Fatal("unknown subcommand returned nil error, want non-zero exit")
	}
	if !strings.Contains(err.Error(), `unknown subcommand "bogus"`) {
		t.Fatalf("error = %q, want unknown subcommand message", err)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "usage: agent-runtime") {
		t.Fatalf("stderr missing usage:\n%s", stderr)
	}
}

func TestCLIContractFlagErrors(t *testing.T) {
	// Every subcommand uses flag.ContinueOnError, so an unknown flag must be a
	// returned error (non-zero exit) and must not fall through to config.Load.
	for _, sub := range []string{"serve", "run", "replay", "doctor", "token", "gc"} {
		t.Run(sub, func(t *testing.T) {
			t.Setenv("AGENT_TRACE", "off")
			stdout, stderr, err := runCLICapture(t, sub, "--bogus")
			if err == nil {
				t.Fatalf("%s --bogus returned nil error, want non-zero exit", sub)
			}
			if !strings.Contains(err.Error(), "-bogus") {
				t.Fatalf("%s --bogus error = %q, want it to name -bogus", sub, err)
			}
			if stdout != "" {
				t.Fatalf("%s --bogus stdout = %q, want empty", sub, stdout)
			}
			if !strings.Contains(stderr, "flag provided but not defined") {
				t.Fatalf("%s --bogus stderr missing flag error:\n%s", sub, stderr)
			}
		})
	}
}

func TestCLIContractArgumentErrors(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		want      string
		wantUsage bool
	}{
		{
			name:      "run missing task",
			args:      []string{"run", "--workspace", t.TempDir()},
			want:      "run: missing task",
			wantUsage: true,
		},
		{
			// runReplay returns before printing usage on a bad --format.
			name: "replay unknown format",
			args: []string{"replay", "--format", "bogus"},
			want: `replay: unknown --format "bogus"`,
		},
		{
			name:      "token missing action",
			args:      []string{"token"},
			want:      "token: missing action",
			wantUsage: true,
		},
		{
			name:      "token extra args",
			args:      []string{"token", "list", "a", "b"},
			want:      "token: unexpected arguments",
			wantUsage: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_TRACE", "off")
			stdout, stderr, err := runCLICapture(t, tc.args...)
			if err == nil {
				t.Fatalf("%s returned nil error, want non-zero exit", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s error = %q, want it to contain %q", tc.name, err, tc.want)
			}
			if stdout != "" {
				t.Fatalf("%s stdout = %q, want empty", tc.name, stdout)
			}
			if tc.wantUsage && !strings.Contains(stderr, "usage: agent-runtime") {
				t.Fatalf("%s stderr missing usage:\n%s", tc.name, stderr)
			}
		})
	}
}
