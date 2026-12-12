//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package sandbox

import (
	"os"
	"os/exec"
	"time"
)

// basicProcessTree is the fallback for platforms without a process group or
// Job Object implementation. It can only terminate the direct child.
type basicProcessTree struct {
	cmd *exec.Cmd
}

func newProcessTree(Limits) (processTree, error) {
	return &basicProcessTree{}, nil
}

func (t *basicProcessTree) configure(cmd *exec.Cmd) { t.cmd = cmd }

func (t *basicProcessTree) attach(*os.Process) error { return nil }

func (t *basicProcessTree) stop(_ time.Duration, _ <-chan struct{}) {
	if t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
}

func (t *basicProcessTree) cleanup() {}

func (t *basicProcessTree) close() {}

func supportsProcessGroup() bool { return false }
