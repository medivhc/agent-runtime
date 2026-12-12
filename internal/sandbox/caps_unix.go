//go:build !windows

package sandbox

func platformCapabilities() (jobObject, restrictedToken bool) { return false, false }
