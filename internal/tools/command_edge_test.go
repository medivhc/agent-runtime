package tools

// Unit tests for the command-result taxonomy and environment filtering. The
// sandbox runner is faked, so these assertions pin the tool-level mapping from
// sandbox.Result to the model-visible Result without depending on a shell.

import (
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/sandbox"
)

func TestCommandResultOutcomes(t *testing.T) {
	cases := []struct {
		name      string
		res       sandbox.Result
		wantError bool
		wantCode  string
		wantOut   string
	}{
		{
			name:    "success",
			res:     sandbox.Result{ExitCode: 0, Stdout: []byte("ok"), Duration: 5 * time.Millisecond},
			wantOut: OutcomeOK,
		},
		{
			name:      "non-zero exit",
			res:       sandbox.Result{ExitCode: 2, Stderr: []byte("boom")},
			wantError: true,
			wantCode:  "exit_status",
			wantOut:   OutcomeError,
		},
		{
			name:      "timeout",
			res:       sandbox.Result{TimedOut: true},
			wantError: true,
			wantCode:  "timeout",
			wantOut:   OutcomeError,
		},
		{
			name:      "killed",
			res:       sandbox.Result{Killed: true},
			wantError: true,
			wantCode:  "killed",
			wantOut:   OutcomeError,
		},
		{
			name:    "truncated output",
			res:     sandbox.Result{Truncated: true, Stdout: []byte("cut")},
			wantOut: OutcomeOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := commandResult(tc.res)
			if got.IsError != tc.wantError {
				t.Fatalf("IsError = %v, want %v", got.IsError, tc.wantError)
			}
			if ResultOutcome(got) != tc.wantOut {
				t.Fatalf("outcome = %q, want %q", ResultOutcome(got), tc.wantOut)
			}
			if code := got.Meta[MetaErrorCode]; code != tc.wantCode {
				t.Fatalf("error code = %q, want %q", code, tc.wantCode)
			}
			if tc.res.Truncated && got.Meta["truncated"] != "true" {
				t.Fatalf("truncated meta = %q", got.Meta["truncated"])
			}
			if len(got.Structured) == 0 || string(got.Content) != string(got.Structured) {
				t.Fatalf("structured payload mismatch: %q / %q", got.Content, got.Structured)
			}
		})
	}
}

func TestEnvFromAllowlistFiltersKeys(t *testing.T) {
	if got := envFromAllowlist(nil); got != nil {
		t.Fatalf("nil allowlist = %v, want nil", got)
	}
	if got := envFromAllowlist([]string{"", "BAD=1", "  "}); got != nil {
		t.Fatalf("invalid allowlist = %v, want nil", got)
	}

	t.Setenv("P40_ALLOWED", "yes")
	got := envFromAllowlist([]string{" P40_ALLOWED ", "P40_MISSING", "BAD=1"})
	if len(got) != 1 || got[0] != "P40_ALLOWED=yes" {
		t.Fatalf("filtered env = %v, want [P40_ALLOWED=yes]", got)
	}
}
