//go:build !linux

package sandbox

import "fmt"

func runHelper(int, int) error {
	return fmt.Errorf("sandbox helper is only supported on linux")
}
