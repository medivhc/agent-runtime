package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// workspaceRoot resolves and validates the workspace root.
func workspaceRoot(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("workspace is required")
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("workspace unavailable: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("stat workspace: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("workspace is not a directory")
	}
	return real, nil
}

// cleanRelPath normalizes a workspace-relative path and rejects escapes.
func cleanRelPath(rel string, allowRoot bool) (string, error) {
	if rel == "" {
		return "", errors.New("path is required")
	}
	if strings.IndexByte(rel, 0) >= 0 {
		return "", errors.New("path contains NUL")
	}
	if len(rel) > 4096 {
		return "", errors.New("path is too long")
	}
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return "", &DeniedError{Reason: "absolute paths are not allowed"}
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == string(filepath.Separator) {
		if allowRoot {
			return ".", nil
		}
		return "", &DeniedError{Reason: "path must name a file inside the workspace"}
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", &DeniedError{Reason: "path escapes the workspace"}
	}
	return clean, nil
}

func displayOf(clean string) string {
	if clean == "." {
		return "."
	}
	return filepath.ToSlash(clean)
}

// withinRoot reports whether path is inside root (after symlink resolution).
func withinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveExisting resolves a path that must already exist and stay inside the
// workspace after symlink resolution.
func resolveExisting(root, rel string, allowRoot bool) (abs, display string, err error) {
	clean, err := cleanRelPath(rel, allowRoot)
	if err != nil {
		return "", "", err
	}
	display = displayOf(clean)
	joined := filepath.Join(root, clean)
	real, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", "", fmt.Errorf("resolve %s: %w", display, err)
	}
	if !withinRoot(root, real) {
		return "", "", &DeniedError{Reason: "path resolves outside the workspace"}
	}
	return real, display, nil
}

// prepareWriteTarget validates a write destination, optionally creating parent
// directories without following symlinks, and returns the absolute path.
func prepareWriteTarget(root, rel string, createDirs bool) (abs, display string, err error) {
	clean, err := cleanRelPath(rel, false)
	if err != nil {
		return "", "", err
	}
	display = displayOf(clean)
	joined := filepath.Join(root, clean)

	if info, lerr := os.Lstat(joined); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", &DeniedError{Reason: "refusing to write through an existing symlink"}
		}
		if info.IsDir() {
			return "", "", fmt.Errorf("%s is a directory", display)
		}
	} else if !os.IsNotExist(lerr) {
		return "", "", fmt.Errorf("stat %s: %w", display, lerr)
	}

	parentRel := filepath.Dir(clean)
	if parentRel == "." {
		return joined, display, nil
	}
	if createDirs {
		if err := ensureDir(root, parentRel); err != nil {
			return "", "", err
		}
	}
	parentAbs := filepath.Join(root, parentRel)
	realParent, err := filepath.EvalSymlinks(parentAbs)
	if err != nil {
		return "", "", fmt.Errorf("parent directory unavailable: %w", err)
	}
	if !withinRoot(root, realParent) {
		return "", "", &DeniedError{Reason: "parent resolves outside the workspace"}
	}
	return filepath.Join(realParent, filepath.Base(clean)), display, nil
}

// ensureDir creates relDir under root one component at a time, refusing to
// traverse existing symlinks.
func ensureDir(root, relDir string) error {
	if relDir == "." || relDir == "" {
		return nil
	}
	cur := root
	for _, part := range strings.Split(relDir, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return &DeniedError{Reason: "path escapes the workspace"}
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			if err := os.Mkdir(cur, 0o755); err != nil {
				return fmt.Errorf("create directory: %w", err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("stat directory: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &DeniedError{Reason: "refusing to follow a symlinked directory"}
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", part)
		}
	}
	return nil
}

// atomicWrite writes data to a temporary file in the destination directory and
// renames it into place.
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".agent-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}

var artifactNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// writeArtifact stores the full tool output under .agent/artifacts and returns
// the workspace-relative path.
func writeArtifact(workspace, callID string, data []byte) (string, error) {
	root, err := workspaceRoot(workspace)
	if err != nil {
		return "", err
	}
	dirRel := filepath.Join(".agent", "artifacts")
	if err := ensureDir(root, dirRel); err != nil {
		return "", err
	}
	dirAbs := filepath.Join(root, dirRel)
	_ = os.Chmod(dirAbs, 0o700)

	name := artifactName(callID)
	rel := filepath.ToSlash(filepath.Join(dirRel, name))
	if err := atomicWrite(filepath.Join(dirAbs, name), data, 0o600); err != nil {
		return "", fmt.Errorf("write artifact: %w", err)
	}
	return rel, nil
}

func artifactName(callID string) string {
	if artifactNamePattern.MatchString(callID) {
		return callID
	}
	sum := sha256.Sum256([]byte(callID))
	return "call_" + hex.EncodeToString(sum[:8])
}
