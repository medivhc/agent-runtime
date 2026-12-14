package main

// P43 contract coverage: the exit-status boundaries that P42 did not pin.
//
// P42 records one representative invocation per class (success, usage/flag/
// argument errors, config failures). This snapshot adds the adjacent edges:
//
//   - an explicit subcommand help request (`serve -h`, `run --help`, `token -h`)
//     is a success: exit 0, usage on stderr, and no "agent-runtime:" error line;
//   - a flag that is missing its value fails at the flag layer (exit 1);
//   - the "--" terminator leaves run without a task, so it is still a usage
//     error rather than a task named "--";
//   - replay's --format is case-sensitive ("JSON" is rejected);
//   - top-level "version" ignores trailing arguments and stays exit 0;
//   - token action/keep validation: an unknown action is exit 1, while
//     `rotate --keep=0` and `--keep=-1` clamp to 1 and succeed.
//
// The committed golden file is
// cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json. On drift the test
// writes a report to out/contract-surface/cli-exit-boundaries/ and fails.
// Intentional changes are accepted with:
//
//	UPDATE_CLI_BOUNDARIES=1 go test ./cmd/agent-runtime -run TestP43ContractCLIExitBoundarySnapshot -count=1

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

const (
	p43CLIVersion    = 1
	p43CLIGoldenPath = "cmd/agent-runtime/testdata/cli-exit-boundaries.golden.json"
	p43CLIReportDir  = "out/contract-surface/cli-exit-boundaries"
)

// p43TokenPattern matches the 64-hex tokens printed by `token add`/`rotate`.
var p43TokenPattern = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

func TestP43ContractCLIExitBoundarySnapshot(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")

	dir := t.TempDir()
	_, usageText, _ := runCLICapture(t, "help")
	if usageText == "" {
		t.Fatal("help produced no usage text")
	}

	cases := []struct {
		name string
		args []string
	}{
		{"serve_help_short", []string{"serve", "-h"}},
		{"serve_help_long", []string{"serve", "--help"}},
		{"run_help_short", []string{"run", "-h"}},
		{"token_help_short", []string{"token", "-h"}},
		{"serve_config_missing_value", []string{"serve", "-config"}},
		{"run_double_dash_missing_task", []string{"run", "--"}},
		{"replay_format_case_sensitive", []string{"replay", "--format", "JSON"}},
		{"version_ignores_trailing_args", []string{"version", "--bogus"}},
		{"token_unknown_action", []string{"token", "--data-dir", dir, "bogus"}},
		{"token_rotate_keep_zero", []string{"token", "rotate", "--keep", "0", "--data-dir", dir}},
		{"token_rotate_keep_negative", []string{"token", "rotate", "--keep=-1", "--data-dir", dir}},
	}

	snapshot := cliExitSnapshot{Version: p43CLIVersion}
	for _, tc := range cases {
		code, stdout, stderr := runCLIExitCapture(t, tc.args...)
		snapshot.Cases = append(snapshot.Cases, cliExitCase{
			Name:     tc.name,
			Args:     normalizeCLIArgs(tc.args, dir),
			ExitCode: code,
			Stdout:   normalizeP43Text(stdout, dir, usageText),
			Stderr:   normalizeP43Text(stderr, dir, usageText),
		})
	}

	got, err := canonicalCLIExitJSON(snapshot)
	if err != nil {
		t.Fatalf("marshal CLI exit boundary snapshot: %v", err)
	}

	root := p42CLIRepoRoot(t)
	goldenPath := filepath.Join(root, p43CLIGoldenPath)
	if os.Getenv("UPDATE_CLI_BOUNDARIES") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("write golden snapshot: %v", err)
		}
		t.Logf("updated CLI exit boundary snapshot: %s", goldenPath)
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read CLI exit boundary golden %s: %v\nrun UPDATE_CLI_BOUNDARIES=1 go test ./cmd/agent-runtime -run TestP43ContractCLIExitBoundarySnapshot -count=1", goldenPath, err)
	}
	if bytes.Equal(want, got) {
		return
	}

	reportDir := filepath.Join(root, p43CLIReportDir)
	if err := writeCLIExitDriftReport(reportDir, p43CLIGoldenPath, want, got); err != nil {
		t.Fatalf("write CLI exit boundary drift report: %v", err)
	}
	t.Fatalf("CLI exit boundary contract drifted from %s\n%s\nreport: %s\naccept an intentional change with UPDATE_CLI_BOUNDARIES=1 go test ./cmd/agent-runtime -run TestP43ContractCLIExitBoundarySnapshot -count=1",
		p43CLIGoldenPath, firstLineDiff(want, got), reportDir)
}

// normalizeP43Text applies the P42 path/buildinfo/usage normalization and then
// replaces freshly generated tokens, which are random by design.
func normalizeP43Text(s, dir, usageText string) string {
	s = normalizeCLIText(s, dir, usageText)
	return p43TokenPattern.ReplaceAllString(s, "<token>")
}
