//go:build windows

package sandbox

import "strings"

// canonicalEnvKey normalizes an environment variable name for comparisons.
// Windows environment names are case-insensitive (Path == PATH).
func canonicalEnvKey(key string) string { return strings.ToUpper(key) }
