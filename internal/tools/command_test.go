package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/sandbox"
)

type fakeSandbox struct {
	spec sandbox.Spec
	res  sandbox.Result
	err  error
	ran  bool
}

func (f *fakeSandbox) Run(_ context.Context, spec sandbox.Spec) (sandbox.Result, error) {
	f.ran = true
	f.spec = spec
	return f.res, f.err
}

func newCommandRegistry(t *testing.T, runner sandbox.Runner, allow []string) *Registry {
	t.Helper()
	r := newTestRegistry(t)
	if err := RegisterCommandTool(r, CommandOptions{
		Runner:       runner,
		Allowlist:    allow,
		EnvAllowlist: []string{"DEMO_ALLOWED"},
		Timeout:      2 * time.Second,
	}); err != nil {
		t.Fatalf("RegisterCommandTool: %v", err)
	}
	return r
}

func TestRunCommandDeniedWithoutAllowlist(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{}
	r := newCommandRegistry(t, run, nil)

	res := invokeFile(t, r, ws, "run_command", `{"argv":["echo","hi"]}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("result = %+v outcome=%s", res, ResultOutcome(res))
	}
	if run.ran {
		t.Fatal("denied command must not reach the runner")
	}
}

func TestRunCommandSuccess(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{res: sandbox.Result{ExitCode: 0, Stdout: []byte("hello\n")}}
	r := newCommandRegistry(t, run, []string{"echo"})

	res := invokeFile(t, r, ws, "run_command", `{"argv":["echo","hello"],"cwd":".","timeout_ms":1000}`)
	if res.IsError || ResultOutcome(res) != OutcomeOK {
		t.Fatalf("result = %+v outcome=%s", res, ResultOutcome(res))
	}
	if !run.ran {
		t.Fatal("runner was not called")
	}
	if run.spec.Dir != ws {
		t.Fatalf("spec.Dir = %q, want %q", run.spec.Dir, ws)
	}
	if run.spec.WorkspaceRoot != ws {
		t.Fatalf("spec.WorkspaceRoot = %q, want %q", run.spec.WorkspaceRoot, ws)
	}
	if run.spec.Timeout != time.Second {
		t.Fatalf("spec.Timeout = %v, want 1s", run.spec.Timeout)
	}

	var out struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("decode content %q: %v", res.Content, err)
	}
	if out.ExitCode != 0 || out.Stdout != "hello\n" {
		t.Fatalf("content = %+v", out)
	}
}

func TestRunCommandNonZeroExitIsErrorResult(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{res: sandbox.Result{ExitCode: 2, Stderr: []byte("boom")}}
	r := newCommandRegistry(t, run, []string{"echo"})

	res := invokeFile(t, r, ws, "run_command", `{"argv":["echo"]}`)
	if !res.IsError || ResultOutcome(res) != OutcomeError {
		t.Fatalf("result = %+v outcome=%s", res, ResultOutcome(res))
	}
	if res.Meta["exit_code"] != "2" || res.Meta[MetaErrorCode] != "exit_status" {
		t.Fatalf("meta = %+v", res.Meta)
	}
	if !strings.Contains(res.Content, `"stderr":"boom"`) {
		t.Fatalf("content = %q", res.Content)
	}
}

func TestRunCommandTimeout(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{res: sandbox.Result{ExitCode: -1, TimedOut: true}}
	r := newCommandRegistry(t, run, []string{"sleep"})

	res := invokeFile(t, r, ws, "run_command", `{"argv":["sleep","10"],"timeout_ms":50}`)
	if !res.IsError || res.Meta[MetaErrorCode] != "timeout" || res.Meta["timed_out"] != "true" {
		t.Fatalf("result = %+v", res)
	}
	if run.spec.Timeout != 50*time.Millisecond {
		t.Fatalf("spec.Timeout = %v, want 50ms", run.spec.Timeout)
	}
}

func TestRunCommandRejectsCwdEscape(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{}
	r := newCommandRegistry(t, run, []string{"echo"})

	res := invokeFile(t, r, ws, "run_command", `{"argv":["echo","hi"],"cwd":"../.."}`)
	if !res.IsError || ResultOutcome(res) != OutcomeDenied {
		t.Fatalf("result = %+v outcome=%s", res, ResultOutcome(res))
	}
	if run.ran {
		t.Fatal("escaped cwd must not reach the runner")
	}
}

func TestRunCommandFiltersEnvironment(t *testing.T) {
	t.Setenv("DEMO_ALLOWED", "yes")
	t.Setenv("DEMO_SECRET", "leak")
	ws := t.TempDir()
	run := &fakeSandbox{res: sandbox.Result{ExitCode: 0}}
	r := newCommandRegistry(t, run, []string{"echo"})

	_ = invokeFile(t, r, ws, "run_command", `{"argv":["echo"]}`)
	joined := strings.Join(run.spec.Env, "\n")
	if !strings.Contains(joined, "DEMO_ALLOWED=yes") {
		t.Fatalf("allowed env missing: %q", joined)
	}
	if strings.Contains(joined, "DEMO_SECRET") || strings.Contains(joined, "leak") {
		t.Fatalf("secret env leaked: %q", joined)
	}
}

func TestRunCommandPropagatesRunnerError(t *testing.T) {
	ws := t.TempDir()
	run := &fakeSandbox{err: errors.New("sandbox exploded")}
	r := newCommandRegistry(t, run, []string{"echo"})

	res := invokeFile(t, r, ws, "run_command", `{"argv":["echo"]}`)
	if !res.IsError || !strings.Contains(res.Content, "sandbox exploded") {
		t.Fatalf("result = %+v", res)
	}
}

func TestRunCommandWritesArtifactForLargeOutput(t *testing.T) {
	ws := t.TempDir()
	big := strings.Repeat("z", 4096)
	run := &fakeSandbox{res: sandbox.Result{ExitCode: 0, Stdout: []byte(big)}}
	r := newCommandRegistry(t, run, []string{"echo"})

	res := r.Invoke(context.Background(), Call{
		ID:        "call_big",
		Name:      "run_command",
		Arguments: json.RawMessage(`{"argv":["echo"]}`),
		Workspace: ws,
	}, InvokeOptions{MaxResultBytes: 512})
	if res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if !res.Truncated {
		t.Fatalf("Truncated = false")
	}
	artifact := filepath.Join(ws, ".agent", "artifacts", "call_big")
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("artifact missing: %v", err)
	}
}

func TestCommandSpecIsStable(t *testing.T) {
	tool := NewRunCommand(CommandOptions{})
	spec := tool.Spec()
	if spec.Name != "run_command" {
		t.Fatalf("name = %q", spec.Name)
	}
	if !strings.Contains(string(spec.Parameters), `"argv"`) {
		t.Fatalf("schema = %s", spec.Parameters)
	}
	var doc map[string]any
	if err := json.Unmarshal(spec.Parameters, &doc); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	if doc["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", doc["additionalProperties"])
	}
}

var _ sandbox.Runner = (*fakeSandbox)(nil)

func ExampleNewRunCommand() {
	tool := NewRunCommand(CommandOptions{Allowlist: []string{"echo"}})
	fmt.Println(tool.Spec().Name)
	// Output: run_command
}
