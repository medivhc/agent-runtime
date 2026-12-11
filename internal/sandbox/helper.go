package sandbox

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	helperCommand = "__sandbox-exec"
	helperSpecFD  = 3
	helperErrFD   = 4
)

// helperSpec is the only input the sandbox helper accepts. It is passed over
// an inherited pipe (fd 3), never argv, so it cannot be spoofed on the command
// line.
type helperSpec struct {
	Argv          []string `json:"argv"`
	Dir           string   `json:"dir"`
	Env           []string `json:"env"`
	Limits        Limits   `json:"limits"`
	WorkspaceRoot string   `json:"workspace_root"`
	Landlock      string   `json:"landlock"`
	// Allowed is the parent's resolved allowlist. The helper re-checks argv[0]
	// against it before exec (defense in depth).
	Allowed []string `json:"allowed"`
}

// RunHelperFromArgs is the hidden `agent-runtime __sandbox-exec` entry point.
// It reads the spec from an inherited fd and either execs the target or writes
// a failure report to the error fd. It never returns on success.
func RunHelperFromArgs(args []string) error {
	specFD, errFD := helperSpecFD, helperErrFD
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--spec-fd="):
			n, err := strconv.Atoi(strings.TrimPrefix(arg, "--spec-fd="))
			if err != nil || n < 0 {
				return fmt.Errorf("sandbox helper: invalid --spec-fd %q", arg)
			}
			specFD = n
		case strings.HasPrefix(arg, "--error-fd="):
			n, err := strconv.Atoi(strings.TrimPrefix(arg, "--error-fd="))
			if err != nil || n < 0 {
				return fmt.Errorf("sandbox helper: invalid --error-fd %q", arg)
			}
			errFD = n
		}
	}
	if err := runHelper(specFD, errFD); err != nil {
		if f := os.NewFile(uintptr(errFD), "sandbox-helper-error"); f != nil {
			_, _ = fmt.Fprintf(f, "sandbox helper: %v", err)
			_ = f.Close()
		}
		return err
	}
	return nil
}

func readHelperSpec(fd int) (helperSpec, error) {
	f := os.NewFile(uintptr(fd), "sandbox-spec")
	if f == nil {
		return helperSpec{}, fmt.Errorf("invalid spec fd %d", fd)
	}
	defer f.Close()
	var spec helperSpec
	dec := json.NewDecoder(io.LimitReader(f, 1<<20))
	if err := dec.Decode(&spec); err != nil {
		return helperSpec{}, fmt.Errorf("decode spec: %w", err)
	}
	return spec, nil
}

func validateHelperSpec(spec helperSpec) error {
	if len(spec.Argv) == 0 {
		return fmt.Errorf("argv is empty")
	}
	if !filepath.IsAbs(spec.Argv[0]) {
		return fmt.Errorf("argv[0] must be absolute")
	}
	if !filepath.IsAbs(spec.Dir) || !filepath.IsAbs(spec.WorkspaceRoot) {
		return fmt.Errorf("dir and workspace root must be absolute")
	}
	dir, err := filepath.EvalSymlinks(spec.Dir)
	if err != nil {
		return fmt.Errorf("resolve dir: %w", err)
	}
	root, err := filepath.EvalSymlinks(spec.WorkspaceRoot)
	if err != nil {
		return fmt.Errorf("resolve workspace root: %w", err)
	}
	if !withinRoot(root, dir) {
		return fmt.Errorf("dir is outside workspace")
	}
	allowed := false
	for _, p := range spec.Allowed {
		if filepath.Clean(p) == filepath.Clean(spec.Argv[0]) {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("command is not in the resolved allowlist")
	}
	for _, kv := range spec.Env {
		if !strings.ContainsRune(kv, '=') {
			return fmt.Errorf("invalid environment entry %q", kv)
		}
	}
	if spec.Limits.MemoryBytes < 0 || spec.Limits.CPUSeconds < 0 ||
		spec.Limits.MaxProcesses < 0 || spec.Limits.MaxFileBytes < 0 ||
		spec.Limits.MaxOutputBytes < 0 {
		return fmt.Errorf("negative limit")
	}
	switch spec.Landlock {
	case "", "off", "auto", "require":
	default:
		return fmt.Errorf("unsupported landlock mode %q", spec.Landlock)
	}
	return nil
}
