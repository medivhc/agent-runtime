// Package sandbox defines process-level execution and its policy boundary.
package sandbox

import (
	"context"
	"time"

	"github.com/medivhc/agent-runtime/internal/errs"
)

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
	Argv    []string
	Dir     string
	Env     []string
	Stdin   []byte
	Timeout time.Duration
	Limits  Limits
	Network NetworkMode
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
	WorkspaceRoot   string
	CommandAllow    []string
	EnvAllow        []string
	RequireLandlock bool
}

// CheckArgv validates a command against the allowlist.
func (p Policy) CheckArgv(argv []string) error {
	return errs.ErrNotImplemented
}

// ResolvePath resolves a workspace-relative path and rejects escapes.
func (p Policy) ResolvePath(rel string, forWrite bool) (string, error) {
	return "", errs.ErrNotImplemented
}

// Options configures the process runner.
type Options struct {
	HelperPath     string
	MaxOutputBytes int64
	GracePeriod    time.Duration
}

// Capabilities reports platform isolation features.
type Capabilities struct {
	Platform     string
	ProcessGroup bool
	Rlimits      bool
	Landlock     bool
	JobObject    bool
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

// Run executes one command under the process policy.
func (r *ProcessRunner) Run(ctx context.Context, spec Spec) (Result, error) {
	return Result{}, errs.ErrNotImplemented
}

var _ Runner = (*ProcessRunner)(nil)
