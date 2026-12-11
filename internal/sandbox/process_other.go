//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package sandbox

import (
	"os/exec"
	"time"
)

func setSysProcAttr(*exec.Cmd) {}

func stopGroup(cmd *exec.Cmd, _ time.Duration, _ <-chan struct{}) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func cleanupGroup(*exec.Cmd) {}

func supportsProcessGroup() bool { return false }
