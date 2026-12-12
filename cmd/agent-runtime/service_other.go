//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
)

// runService is a stub on non-Windows platforms. Linux deployments should use
// systemd/OpenRC units and Android/Termux uses Termux:Boot (see
// docs/PLATFORMS.md).
func runService(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: agent-runtime service <install|uninstall|start|stop|status|run> [flags]")
	}
	return errors.New("service: Windows services are only supported on GOOS=windows")
}
