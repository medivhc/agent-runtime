//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package sandbox

import (
	"os/exec"
	"syscall"
	"time"
)

func setSysProcAttr(cmd *exec.Cmd) {
	// Put the child in its own process group so a timeout kills the whole
	// tree (including background children), not just the direct process.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stopGroup(cmd *exec.Cmd, grace time.Duration, done <-chan struct{}) {
	if cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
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

func cleanupGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	// Kill any background children left in the group after the leader exits.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func supportsProcessGroup() bool { return true }
