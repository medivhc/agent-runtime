// Package sandbox defines process-level execution and its policy boundary.
//
// The policy layer (argv allowlist, workspace path resolution, environment
// filtering) is enforced by both the parent runtime and the helper process.
// The process layer adds an independent process group, a hard timeout, bounded
// output and, on Linux, rlimits applied by the helper before exec.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	maxArgBytes     = 64 << 10
	maxArgs         = 64
	maxCommandBytes = 4096
)

// ErrDenied marks a policy refusal. Callers map it to the audit "denied"
// outcome instead of an execution failure.
var ErrDenied = errors.New("sandbox: denied")

// DeniedError is a policy refusal with a human-readable reason.
type DeniedError struct {
	Reason string
}

// Error implements error.
func (e *DeniedError) Error() string {
	if e == nil || e.Reason == "" {
		return ErrDenied.Error()
	}
	return ErrDenied.Error() + ": " + e.Reason
}

// Unwrap allows errors.Is(err, ErrDenied).
func (e *DeniedError) Unwrap() error { return ErrDenied }

func denied(format string, args ...any) error {
	return &DeniedError{Reason: fmt.Sprintf(format, args...)}
}

// Runner executes one sandboxed command.
type Runner interface {
	Run(ctx context.Context, spec Spec) (Result, error)
}

// NetworkMode is the network policy requested for a command.
type NetworkMode string

const (
	NetworkNone    NetworkMode = "none"
	NetworkInherit NetworkMode = "inherit"
)

// Spec is one sandboxed command invocation.
type Spec struct {
	Argv []string
	Dir  string
	// WorkspaceRoot is the session workspace. Dir and any path arguments must
	// stay inside it. When empty the runner falls back to Policy.WorkspaceRoot.
	WorkspaceRoot string
	Env           []string
	Stdin         []byte
	Timeout       time.Duration
	Limits        Limits
	Network       NetworkMode
}

// Limits bounds one sandboxed process.
type Limits struct {
	MemoryBytes    int64
	CPUSeconds     int64
	MaxProcesses   int
	MaxOpenFiles   uint64
	MaxFileBytes   int64
	MaxOutputBytes int64
}

// Result is the outcome of a sandboxed command.
type Result struct {
	ExitCode  int
	Stdout    []byte
	Stderr    []byte
	Truncated bool
	TimedOut  bool
	Killed    bool
	Duration  time.Duration
}

// Policy is the command/path allowlist applied before execution.
type Policy struct {
	WorkspaceRoot string
	CommandAllow  []string
	EnvAllow      []string
	Landlock      string // "off" | "auto" | "require"
}

// CheckArgv validates a command against the allowlist.
func (p Policy) CheckArgv(argv []string) error {
	if len(argv) == 0 {
		return denied("argv is empty")
	}
	if len(argv) > maxArgs {
		return denied("argv has %d entries; limit is %d", len(argv), maxArgs)
	}
	total := 0
	for i, arg := range argv {
		if i == 0 && arg == "" {
			return denied("command is empty")
		}
		if strings.IndexByte(arg, 0) >= 0 {
			return denied("argument contains NUL")
		}
		total += len(arg) + 1
	}
	if total > maxArgBytes {
		return denied("argv is %d bytes; limit is %d", total, maxArgBytes)
	}
	_, err := p.ResolveCommand(argv[0])
	return err
}

// ResolveCommand validates argv[0] against the allowlist and returns the
// absolute executable path. Bare names are resolved through a fixed safe PATH;
// paths containing a separator must match an absolute allowlist entry exactly.
func (p Policy) ResolveCommand(name string) (string, error) {
	if name == "" {
		return "", denied("command is empty")
	}
	if strings.IndexByte(name, 0) >= 0 || len(name) > maxCommandBytes {
		return "", denied("invalid command path")
	}
	if len(p.CommandAllow) == 0 {
		return "", denied("command allowlist is empty")
	}

	if hasPathSeparator(name) || filepath.VolumeName(name) != "" {
		if !filepath.IsAbs(name) {
			return "", denied("command path must be absolute")
		}
		clean := filepath.Clean(name)
		for _, allow := range p.CommandAllow {
			if !filepath.IsAbs(allow) {
				continue
			}
			if samePath(filepath.Clean(allow), clean) {
				if err := checkExecutable(clean); err != nil {
					return "", err
				}
				return clean, nil
			}
		}
		return "", denied("command %q is not allowed", name)
	}

	allowed := false
	for _, allow := range p.CommandAllow {
		if !hasPathSeparator(allow) && filepath.VolumeName(allow) == "" && allow == name {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", denied("command %q is not allowed", name)
	}
	resolved, err := lookupSafe(name)
	if err != nil {
		return "", denied("command %q was not found in the safe PATH", name)
	}
	return resolved, nil
}

// ResolvePath resolves a workspace-relative path and rejects escapes.
func (p Policy) ResolvePath(rel string, forWrite bool) (string, error) {
	root, err := p.workspaceRoot()
	if err != nil {
		return "", err
	}
	clean, err := cleanRelPath(rel, false)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(root, clean)
	if forWrite {
		if err := checkWriteTarget(root, joined); err != nil {
			return "", err
		}
		return joined, nil
	}
	real, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", fmt.Errorf("sandbox: resolve %s: %w", clean, err)
	}
	if !withinRoot(root, real) {
		return "", denied("path resolves outside the workspace")
	}
	return real, nil
}

// resolvedAllowlist expands every allowlist entry to an absolute executable
// path. Entries that cannot be resolved are skipped. The helper process uses
// this list to re-validate argv[0].
func (p Policy) resolvedAllowlist() []string {
	seen := make(map[string]struct{}, len(p.CommandAllow))
	out := make([]string, 0, len(p.CommandAllow))
	for _, allow := range p.CommandAllow {
		var resolved string
		if filepath.IsAbs(allow) {
			if err := checkExecutable(allow); err != nil {
				continue
			}
			resolved = filepath.Clean(allow)
		} else {
			r, err := lookupSafe(allow)
			if err != nil {
				continue
			}
			resolved = r
		}
		if _, dup := seen[pathKey(resolved)]; dup {
			continue
		}
		seen[pathKey(resolved)] = struct{}{}
		out = append(out, resolved)
	}
	return out
}

// filterEnv keeps only variables explicitly allowed by the policy. HOME,
// PATH, TMPDIR and LANG are always set by the runner to workspace-safe values.
func (p Policy) filterEnv(env []string) []string {
	if len(env) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(p.EnvAllow))
	for _, key := range p.EnvAllow {
		key = strings.TrimSpace(key)
		if key == "" || strings.ContainsRune(key, '=') {
			continue
		}
		allowed[canonicalEnvKey(key)] = struct{}{}
	}
	if len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, keep := allowed[canonicalEnvKey(key)]; keep {
			out = append(out, kv)
		}
	}
	return out
}

func (p Policy) buildEnv(dir string, env []string) []string {
	out := make([]string, 0, len(env)+6)
	seen := make(map[string]struct{}, len(env)+6)
	add := func(k, v string) {
		key := canonicalEnvKey(k)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, k+"="+v)
	}
	add("PATH", pathEnvValue())
	add("HOME", dir)
	add("USERPROFILE", dir)
	tmp := dir
	tmpDir := filepath.Join(dir, ".tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err == nil {
		tmp = tmpDir
	}
	add("TMPDIR", tmp)
	add("TEMP", tmp)
	add("TMP", tmp)
	add("LANG", "C.UTF-8")
	for _, kv := range p.filterEnv(env) {
		key, _, _ := strings.Cut(kv, "=")
		if _, dup := seen[canonicalEnvKey(key)]; dup {
			continue
		}
		seen[canonicalEnvKey(key)] = struct{}{}
		out = append(out, kv)
	}
	return out
}

func (p Policy) workspaceRoot() (string, error) {
	if strings.TrimSpace(p.WorkspaceRoot) == "" {
		return "", errors.New("sandbox: workspace root is required")
	}
	abs, err := filepath.Abs(p.WorkspaceRoot)
	if err != nil {
		return "", fmt.Errorf("sandbox: resolve workspace root: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("sandbox: workspace root unavailable: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("sandbox: stat workspace root: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("sandbox: workspace root is not a directory")
	}
	return real, nil
}

// Options configures the process runner.
type Options struct {
	HelperPath     string
	MaxOutputBytes int64
	GracePeriod    time.Duration
	DefaultTimeout time.Duration
}

// Capabilities reports platform isolation features.
type Capabilities struct {
	Platform     string
	ProcessGroup bool
	Rlimits      bool
	Landlock     bool
	// JobObject reports Windows Job Object containment (process tree, memory,
	// CPU and process-count limits).
	JobObject bool
	// RestrictedToken reports that Windows commands run under a restricted
	// token with privileges disabled.
	RestrictedToken bool
}

// String formats capabilities for doctor output.
func (c Capabilities) String() string {
	return fmt.Sprintf("platform=%s process_group=%t rlimits=%t landlock=%t job_object=%t restricted_token=%t",
		c.Platform, c.ProcessGroup, c.Rlimits, c.Landlock, c.JobObject, c.RestrictedToken)
}

// DetectCapabilities reports what this build/platform can enforce.
func DetectCapabilities() Capabilities {
	job, restricted := platformCapabilities()
	return Capabilities{
		Platform:        runtime.GOOS,
		ProcessGroup:    supportsProcessGroup(),
		Rlimits:         runtime.GOOS == "linux",
		Landlock:        landlockAvailable(),
		JobObject:       job,
		RestrictedToken: restricted,
	}
}

// ProcessRunner is the process-level Runner implementation.
type ProcessRunner struct {
	policy Policy
	opts   Options
}

// NewProcessRunner builds a process runner.
func NewProcessRunner(p Policy, opts Options) *ProcessRunner {
	return &ProcessRunner{policy: p, opts: opts}
}

var _ Runner = (*ProcessRunner)(nil)

func hasPathSeparator(s string) bool {
	return strings.ContainsRune(s, filepath.Separator) || strings.ContainsRune(s, '/')
}

func checkExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return denied("command %q is unavailable", path)
	}
	if !isExecutableFile(info) {
		return denied("command %q is not executable", path)
	}
	return nil
}

func lookupSafe(name string) (string, error) {
	for _, dir := range safePathDirs() {
		for _, candidate := range executableCandidates(name) {
			path := filepath.Join(dir, candidate)
			if info, err := os.Stat(path); err == nil && isExecutableFile(info) {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found", name)
}

func pathKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.Clean(p))
	}
	return filepath.Clean(p)
}

func cleanRelPath(rel string, allowRoot bool) (string, error) {
	if rel == "" {
		return "", denied("path is required")
	}
	if strings.IndexByte(rel, 0) >= 0 {
		return "", denied("path contains NUL")
	}
	if len(rel) > 4096 {
		return "", denied("path is too long")
	}
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" || isRootedPath(rel) {
		return "", denied("absolute paths are not allowed")
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == string(filepath.Separator) {
		if allowRoot {
			return ".", nil
		}
		return "", denied("path must name a file inside the workspace")
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", denied("path escapes the workspace")
	}
	return clean, nil
}

func withinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func checkWriteTarget(root, joined string) error {
	if info, err := os.Lstat(joined); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return denied("refusing to write through an existing symlink")
		}
		if info.IsDir() {
			return denied("write target is a directory")
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("sandbox: stat write target: %w", err)
	}
	parent := filepath.Dir(joined)
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("sandbox: parent directory unavailable: %w", err)
	}
	if !withinRoot(root, realParent) {
		return denied("parent resolves outside the workspace")
	}
	return nil
}
