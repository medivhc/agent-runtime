//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package sandbox

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// unixProcessTree keeps the whole command in its own process group so a
// timeout or cancellation kills background children too.
type unixProcessTree struct {
	cmd *exec.Cmd
}

func newProcessTree(Limits) (processTree, error) {
	return &unixProcessTree{}, nil
}

func (t *unixProcessTree) configure(cmd *exec.Cmd) {
	t.cmd = cmd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func (t *unixProcessTree) attach(*os.Process) error { return nil }

func (t *unixProcessTree) stop(grace time.Duration, done <-chan struct{}) {
	if t.cmd == nil || t.cmd.Process == nil {
		return
	}
	pgid := t.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

func (t *unixProcessTree) cleanup() {
	if t.cmd == nil || t.cmd.Process == nil {
		return
	}
	// Kill any background children left in the group after the leader exits.
	_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
}

func (t *unixProcessTree) close() {}

func supportsProcessGroup() bool { return true }
