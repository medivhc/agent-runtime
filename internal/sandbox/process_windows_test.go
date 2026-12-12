//go:build windows

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func system32(name string) string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", name)
}

func TestWindowsResolveBareCommand(t *testing.T) {
	p := Policy{CommandAllow: []string{"cmd"}}
	got, err := p.ResolveCommand("cmd")
	if err != nil {
		t.Fatalf("ResolveCommand(cmd): %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(got), `\system32\cmd.exe`) {
		t.Fatalf("resolved = %q, want System32\\cmd.exe", got)
	}
}

func TestWindowsJobObjectTimesOut(t *testing.T) {
	cmd := system32("cmd.exe")
	if _, err := os.Stat(cmd); err != nil {
		t.Skipf("cmd.exe unavailable: %v", err)
	}
	ws := t.TempDir()
	start := time.Now()
	res, err := NewProcessRunner(Policy{CommandAllow: []string{cmd}}, Options{
		GracePeriod: 200 * time.Millisecond,
	}).Run(context.Background(), Spec{
		Argv:          []string{cmd, "/c", "ping -n 30 127.0.0.1 > nul"},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       250 * time.Millisecond,
		Limits: Limits{
			MemoryBytes:    256 << 20,
			CPUSeconds:     5,
			MaxProcesses:   8,
			MaxOutputBytes: 4096,
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut || !res.Killed {
		t.Fatalf("result = %+v, want timed out and killed", res)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestWindowsRestrictedTokenDropsPrivileges(t *testing.T) {
	whoami := system32("whoami.exe")
	if _, err := os.Stat(whoami); err != nil {
		t.Skipf("whoami.exe unavailable: %v", err)
	}
	ws := t.TempDir()
	res, err := NewProcessRunner(Policy{CommandAllow: []string{whoami}}, Options{
		GracePeriod: 200 * time.Millisecond,
	}).Run(context.Background(), Spec{
		Argv:          []string{whoami, "/priv"},
		Dir:           ws,
		WorkspaceRoot: ws,
		Timeout:       5 * time.Second,
		Limits:        Limits{MemoryBytes: 256 << 20, MaxProcesses: 8},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d stderr=%s", res.ExitCode, res.Stderr)
	}
	out := strings.ToLower(string(res.Stdout))
	// DISABLE_MAX_PRIVILEGE disables every privilege except
	// SeChangeNotifyPrivilege. whoami /priv still lists disabled privileges,
	// so assert that none of the sensitive ones is in the Enabled state
	// rather than that the names are absent.
	sensitive := []string{
		"sedebugprivilege",
		"sebackupprivilege",
		"serestoreprivilege",
		"setcbprivilege",
		"seassignprimarytokenprivilege",
		"seloaddriverprivilege",
		"setakeownershipprivilege",
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		for _, privilege := range sensitive {
			if strings.Contains(line, privilege) && strings.HasSuffix(line, "enabled") {
				t.Fatalf("%s is enabled under the restricted token:\n%s", privilege, res.Stdout)
			}
		}
	}
}

func TestWindowsCapabilities(t *testing.T) {
	c := DetectCapabilities()
	if !c.JobObject || !c.RestrictedToken {
		t.Fatalf("capabilities = %+v, want job object and restricted token", c)
	}
	if c.Rlimits || c.Landlock {
		t.Fatalf("capabilities = %+v, Windows must not claim rlimits/landlock", c)
	}
}
