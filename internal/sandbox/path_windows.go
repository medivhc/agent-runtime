//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
)

// safePathDirs is the fixed PATH used to resolve bare command names on
// Windows. It deliberately excludes the current directory and any user PATH so
// a command cannot be shadowed by a file planted in the workspace.
func safePathDirs() []string {
	root := strings.TrimSpace(os.Getenv("SystemRoot"))
	if root == "" {
		root = `C:\Windows`
	}
	return []string{
		filepath.Join(root, "System32"),
		filepath.Join(root, "System32", "Wbem"),
		filepath.Join(root, "System32", "WindowsPowerShell", "v1.0"),
		root,
	}
}

// pathEnvValue is the ;-separated PATH exposed to sandboxed commands.
func pathEnvValue() string {
	return strings.Join(safePathDirs(), string(os.PathListSeparator))
}

// isExecutableFile reports whether info has a Windows executable extension.
// The Unix executable mode bit is not meaningful on Windows.
func isExecutableFile(info os.FileInfo) bool {
	if info.IsDir() {
		return false
	}
	switch strings.ToLower(filepath.Ext(info.Name())) {
	case ".exe", ".com", ".bat", ".cmd":
		return true
	default:
		return false
	}
}

// samePath compares paths case-insensitively, matching Windows filesystems.
func samePath(a, b string) bool { return strings.EqualFold(a, b) }

// isRootedPath rejects drive-less root paths such as \Windows\System32.
func isRootedPath(rel string) bool {
	return strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "/")
}

// executableCandidates applies PATHEXT-style probing for bare command names.
func executableCandidates(name string) []string {
	if filepath.Ext(name) != "" {
		return []string{name}
	}
	return []string{name + ".exe", name + ".com", name + ".bat", name + ".cmd"}
}
