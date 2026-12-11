//go:build linux

package sandbox

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func landlockAvailable() bool {
	if data, err := os.ReadFile("/sys/kernel/security/lsm"); err == nil {
		if strings.Contains(string(data), "landlock") {
			return true
		}
	}
	// Probe the ABI directly when securityfs is unavailable.
	_, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0,
		unix.LANDLOCK_CREATE_RULESET_VERSION)
	return errno == 0
}
