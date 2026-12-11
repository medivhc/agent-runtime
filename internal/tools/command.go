package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/sandbox"
)

const (
	defaultCommandTimeoutMS = 30_000
	maxCommandTimeoutMS     = 600_000
)

const runCommandSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "argv": {
      "type": "array",
      "items": {"type": "string", "minLength": 1, "maxLength": 4096},
      "minItems": 1,
      "maxItems": 64,
      "description": "Command and arguments. No shell; each element is passed to exec directly."
    },
    "cwd": {
      "type": "string",
      "minLength": 1,
      "description": "Working directory relative to the session workspace (default: workspace root)."
    },
    "stdin": {
      "type": "string",
      "description": "Optional UTF-8 data written to the command's stdin."
    },
    "timeout_ms": {
      "type": "integer",
      "minimum": 1,
      "maximum": 600000,
      "description": "Optional timeout in milliseconds, clamped to the configured sandbox maximum."
    }
  },
  "required": ["argv"],
  "additionalProperties": false
}`

// CommandOptions configures the run_command tool.
type CommandOptions struct {
	Runner         sandbox.Runner
	Allowlist      []string
	EnvAllowlist   []string
	MaxOutputBytes int64
	Timeout        time.Duration
	Network        sandbox.NetworkMode
	// Limits are passed to the sandbox runner. The runner may override them
	// with its own policy.
	Limits sandbox.Limits
}

// RunCommand executes an allowlisted argv inside the session workspace.
type RunCommand struct {
	opts CommandOptions
}

// NewRunCommand builds the run_command tool.
func NewRunCommand(opts CommandOptions) *RunCommand {
	return &RunCommand{opts: opts}
}

// RegisterCommandTool registers run_command. Callers should only do this when
// a non-empty allowlist is configured; the tool is off by default.
func RegisterCommandTool(r *Registry, opts CommandOptions) error {
	return r.Register(NewRunCommand(opts))
}

// Spec implements Tool.
func (t *RunCommand) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name: "run_command",
		Description: "Run a command from the configured allowlist inside the workspace. " +
			"argv is an array (no shell); stdout and stderr are captured with a size limit.",
		Parameters: json.RawMessage(runCommandSchema),
	}
}

// Call implements Tool.
func (t *RunCommand) Call(ctx context.Context, call Call) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if t.opts.Runner == nil {
		return Result{}, errors.New("run_command: sandbox runner is not configured")
	}
	var args struct {
		Argv      []string `json:"argv"`
		Cwd       string   `json:"cwd"`
		Stdin     string   `json:"stdin"`
		TimeoutMS int64    `json:"timeout_ms"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return Result{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if len(args.Argv) == 0 {
		return Result{}, errors.New("run_command: argv is required")
	}

	root, err := workspaceRoot(call.Workspace)
	if err != nil {
		return Result{}, err
	}
	policy := sandbox.Policy{
		WorkspaceRoot: root,
		CommandAllow:  t.opts.Allowlist,
		EnvAllow:      t.opts.EnvAllowlist,
	}
	if err := policy.CheckArgv(args.Argv); err != nil {
		return Result{}, mapSandboxDenied(err)
	}

	dir := root
	switch strings.TrimSpace(args.Cwd) {
	case "", ".", "./":
	default:
		dir, err = policy.ResolvePath(args.Cwd, false)
		if err != nil {
			return Result{}, mapSandboxDenied(err)
		}
	}

	timeout := t.opts.Timeout
	if timeout <= 0 {
		timeout = defaultCommandTimeoutMS * time.Millisecond
	}
	if args.TimeoutMS > 0 {
		requested := time.Duration(args.TimeoutMS) * time.Millisecond
		if requested > timeout {
			requested = timeout
		}
		timeout = requested
	}

	limits := t.opts.Limits
	if t.opts.MaxOutputBytes > 0 {
		limits.MaxOutputBytes = t.opts.MaxOutputBytes
	}
	network := t.opts.Network
	if network == "" {
		network = sandbox.NetworkInherit
	}
	res, err := t.opts.Runner.Run(ctx, sandbox.Spec{
		Argv:          append([]string(nil), args.Argv...),
		Dir:           dir,
		WorkspaceRoot: root,
		Env:           envFromAllowlist(t.opts.EnvAllowlist),
		Stdin:         []byte(args.Stdin),
		Timeout:       timeout,
		Limits:        limits,
		Network:       network,
	})
	if err != nil {
		return Result{}, mapSandboxDenied(err)
	}
	return commandResult(res), nil
}

func mapSandboxDenied(err error) error {
	if errors.Is(err, sandbox.ErrDenied) {
		return &DeniedError{Reason: strings.TrimPrefix(err.Error(), sandbox.ErrDenied.Error()+": ")}
	}
	return err
}

func envFromAllowlist(allow []string) []string {
	if len(allow) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(allow))
	for _, key := range allow {
		key = strings.TrimSpace(key)
		if key != "" && !strings.ContainsRune(key, '=') {
			allowed[key] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(allowed))
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, keep := allowed[key]; keep {
			out = append(out, kv)
		}
	}
	return out
}

type commandOutput struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Killed     bool   `json:"killed,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

func commandResult(res sandbox.Result) Result {
	out := commandOutput{
		ExitCode:   res.ExitCode,
		Stdout:     string(res.Stdout),
		Stderr:     string(res.Stderr),
		DurationMS: res.Duration.Milliseconds(),
		TimedOut:   res.TimedOut,
		Killed:     res.Killed,
		Truncated:  res.Truncated,
	}
	payload, _ := json.Marshal(out)

	meta := map[string]string{
		MetaOutcome:   OutcomeOK,
		"exit_code":   strconv.Itoa(res.ExitCode),
		"duration_ms": strconv.FormatInt(out.DurationMS, 10),
	}
	if res.Truncated {
		meta["truncated"] = "true"
	}
	isError := false
	code := ""
	switch {
	case res.TimedOut:
		isError, code = true, "timeout"
		meta["timed_out"] = "true"
	case res.Killed:
		isError, code = true, "killed"
		meta["killed"] = "true"
	case res.ExitCode != 0:
		isError, code = true, "exit_status"
	}
	if code != "" {
		meta[MetaErrorCode] = code
		meta[MetaOutcome] = OutcomeError
	}
	return Result{
		Content:    string(payload),
		IsError:    isError,
		Structured: payload,
		Truncated:  res.Truncated,
		Meta:       meta,
	}
}
