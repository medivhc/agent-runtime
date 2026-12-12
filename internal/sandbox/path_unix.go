//go:build !windows

package sandbox

import (
	"os"
	"strings"
)

const safePATH = "/usr/local/bin:/usr/bin:/bin"

// safePathDirs is the fixed PATH used to resolve bare command names. It never
// inherits the parent process PATH.
func safePathDirs() []string { return strings.Split(safePATH, ":") }

// pathEnvValue is the PATH value exposed to sandboxed commands.
func pathEnvValue() string { return safePATH }

// isExecutableFile reports whether info can be executed on this platform.
func isExecutableFile(info os.FileInfo) bool {
	return !info.IsDir() && info.Mode()&0o111 != 0
}

// samePath compares two absolute paths using the platform's case rules.
func samePath(a, b string) bool { return a == b }

// isRootedPath reports whether rel is rooted at the filesystem root, even if
// it has no volume name. POSIX absolute paths are already rooted.
func isRootedPath(rel string) bool { return strings.HasPrefix(rel, "/") }

// executableCandidates lists the file names to probe for a bare command name.
func executableCandidates(name string) []string { return []string{name} }
