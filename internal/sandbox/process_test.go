//go:build unix

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == helperCommand {
		if err := RunHelperFromArgs(os.Args[2:]); err != nil {
			os.Stderr.WriteString("agent-runtime sandbox helper: " + err.Error() + "\n")
			os.Exit(125)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newRunner(t *testing.T, allow ...string) *ProcessRunner {
	t.Helper()
	return NewProcessRunner(Policy{
		CommandAllow: allow,
		EnvAllow:     []string{"DEMO_ALLOWED"},
	}, Options{
		HelperPath:  os.Args[0], // TestMain dispatches __sandbox-exec.
		GracePeriod: 200 * time.Millisecond,
	})
}

func runSpec(t *testing.T, dir string, argv ...string) (Result, error) {
	t.Helper()
	ws := t.TempDir()
	if dir == "" {
		dir = ws
	}
	return newRunner(t, argv[0]).Run(context.Background(), Spec{
		Argv:          argv,
		Dir:           dir,
		WorkspaceRoot: ws,
		Timeout:       5 * time.Second,
		Limits: Limits{
			MemoryBytes:    512 << 20,
			CPUSeconds:     5,
			MaxProcesses:   32,
			MaxOpenFiles:   64,
			MaxFileBytes:   1 << 20,
			MaxOutputBytes: 4096,
		},
	})
}

func TestProcessRunnerRunsCommand(t *testing.T) {
	echo, err := lookPath("echo")
	if err != nil {
		t.Skipf("echo not available: %v", err)
	}
	res, err := runSpec(t, "", echo, "hello", "sandbox")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 || res.TimedOut || res.Killed {
		t.Fatalf("result = %+v", res)
	}
	if got := strings.TrimSpace(string(res.Stdout)); got != "hello sandbox" {
		t.Fatalf("stdout = %q", got)
	}
}

func TestProcessRunnerPreservesExitCodeAndStderr(t *testing.T) {
	if _, err := lookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	sh, _ := lookPath("sh")
	res, err := runSpec(t, "", sh, "-c", "printf oops >&2; exit 7")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", res.ExitCode)
	}
	if got := strings.TrimSpace(string(res.Stderr)); got != "oops" {
		t.Fatalf("stderr = %q", got)
	}
}

func TestProcessRunnerKillsOnTimeout(t *testing.T) {
	sleep, err := lookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	ws := t.TempDir()
	start := time.Now()
	res, err := newRunner(t, sleep).Run(context.Background(), Spec{
		Argv:          []string{sleep, "5"},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("TimedOut = false, result = %+v", res)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestProcessRunnerHonorsContextCancel(t *testing.T) {
	sleep, err := lookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	ws := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	res, err := newRunner(t, sleep).Run(ctx, Spec{
		Argv:          []string{sleep, "5"},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Killed {
		t.Fatalf("Killed = false, result = %+v", res)
	}
}

func TestProcessRunnerTruncatesOutput(t *testing.T) {
	echo, err := lookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	ws := t.TempDir()
	res, err := NewProcessRunner(Policy{CommandAllow: []string{echo}}, Options{
		HelperPath:     os.Args[0],
		MaxOutputBytes: 32,
		GracePeriod:    100 * time.Millisecond,
	}).Run(context.Background(), Spec{
		Argv:          []string{echo, strings.Repeat("x", 4096)},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("Truncated = false")
	}
	if len(res.Stdout) > 32 {
		t.Fatalf("stdout bytes = %d, want <= 32", len(res.Stdout))
	}
}

func TestProcessRunnerFiltersEnvironment(t *testing.T) {
	env, err := lookPath("env")
	if err != nil {
		t.Skip("env not available")
	}
	ws := t.TempDir()
	res, err := newRunner(t, env).Run(context.Background(), Spec{
		Argv:          []string{env},
		Dir:           ws,
		WorkspaceRoot: ws,
		Env:           []string{"DEMO_ALLOWED=yes", "DEMO_SECRET=leak"},
		Timeout:       time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	out := string(res.Stdout)
	if !strings.Contains(out, "DEMO_ALLOWED=yes") {
		t.Fatalf("allowed env missing: %q", out)
	}
	if strings.Contains(out, "DEMO_SECRET") || strings.Contains(out, "leak") {
		t.Fatalf("secret env leaked: %q", out)
	}
}

func TestProcessRunnerRejectsCwdEscape(t *testing.T) {
	echo, err := lookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	ws := t.TempDir()
	outside := t.TempDir()
	_, err = newRunner(t, echo).Run(context.Background(), Spec{
		Argv:          []string{echo, "hi"},
		Dir:           outside,
		WorkspaceRoot: ws,
		Timeout:       time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "outside workspace") {
		t.Fatalf("Run outside workspace = %v, want error", err)
	}
}

func TestProcessRunnerRejectsUnlistedCommand(t *testing.T) {
	_, err := newRunner(t, "ls").Run(context.Background(), Spec{
		Argv:          []string{"rm", "-rf", filepath.Join(t.TempDir(), "x")},
		Dir:           t.TempDir(),
		WorkspaceRoot: t.TempDir(),
		Timeout:       time.Second,
	})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("Run unlisted = %v, want ErrDenied", err)
	}
}

func TestProcessRunnerLandlockBlocksOutsideRead(t *testing.T) {
	if !landlockAvailable() {
		t.Skip("landlock unavailable")
	}
	cat, err := lookPath("cat")
	if err != nil {
		t.Skip("cat unavailable")
	}
	ws := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := NewProcessRunner(Policy{
		CommandAllow: []string{cat},
		Landlock:     "require",
	}, Options{
		HelperPath:  os.Args[0],
		GracePeriod: 200 * time.Millisecond,
	}).Run(context.Background(), Spec{
		Argv:          []string{cat, secret},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       time.Second,
		Limits:        Limits{MemoryBytes: 512 << 20},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("landlock allowed reading outside the workspace: %+v", res)
	}
	if strings.Contains(string(res.Stdout), "top secret") {
		t.Fatalf("secret leaked: %q", res.Stdout)
	}
}
