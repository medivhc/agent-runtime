//go:build windows

package sandbox

// platformCapabilities reports the Windows-specific containment mechanisms
// implemented by process_windows.go.
func platformCapabilities() (jobObject, restrictedToken bool) { return true, true }
