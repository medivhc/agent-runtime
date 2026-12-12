//go:build !windows

package sandbox

// canonicalEnvKey normalizes an environment variable name for comparisons.
// POSIX environment names are case-sensitive.
func canonicalEnvKey(key string) string { return key }
