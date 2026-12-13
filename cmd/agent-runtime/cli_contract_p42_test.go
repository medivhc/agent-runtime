package main

// P42 contract coverage: a golden snapshot of the binary's exit-status surface.
//
// The HTTP error table is pinned by internal/api/contract_p42_test.go; this
// file pins the second public contract of the single binary: what scripts and
// service managers see in $? and on stderr for each class of invocation.
//
// The snapshot records, for every boundary case:
//
//   - the process exit status decided by main via exitCode (0 success, 1 for
//     any run error);
//   - the normalized stdout/stderr text (temp paths become <tmp>, build
//     metadata becomes <buildinfo>, and the usage block becomes <usage>).
//
// It covers success, usage/flag/argument errors, config load and validation
// failures, and the point where "serve" refuses a non-loopback listen before
// touching the data directory. The committed golden file is
// cmd/agent-runtime/testdata/cli-exit-contract.golden.json. Intentional
// changes are accepted with:
//
//	UPDATE_CLI_EXIT_CONTRACT=1 go test ./cmd/agent-runtime -run TestP42ContractCLIExitSnapshot -count=1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/buildinfo"
)

const (
	p42CLIVersion    = 1
	p42CLIGoldenPath = "cmd/agent-runtime/testdata/cli-exit-contract.golden.json"
	p42CLIReportDir  = "out/contract-surface/cli-exit-contract"
)

type cliExitSnapshot struct {
	Version int           `json:"version"`
	Cases   []cliExitCase `json:"cases"`
}

type cliExitCase struct {
	Name     string   `json:"name"`
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout"`
	Stderr   string   `json:"stderr"`
}

func TestP42ContractCLIExitSnapshot(t *testing.T) {
	t.Setenv("AGENT_TRACE", "off")

	dir := t.TempDir()
	_, usageText, _ := runCLICapture(t, "help")
	if usageText == "" {
		t.Fatal("help produced no usage text")
	}

	writeFixture := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
		return path
	}

	nonLoopback := writeFixture("non-loopback.json", `{"listen":"0.0.0.0:0"}`)
	malformed := writeFixture("malformed.json", `{`)
	unknownField := writeFixture("unknown-field.json", `{"bogus":true}`)

	cases := []struct {
		name string
		args []string
	}{
		{"version", []string{"version"}},
		{"version_flag", []string{"-version"}},
		{"version_long_flag", []string{"--version"}},
		{"no_args", nil},
		{"help", []string{"help"}},
		{"help_flag", []string{"-h"}},
		{"help_long_flag", []string{"--help"}},
		{"unknown_subcommand", []string{"bogus"}},
		{"unknown_flag_serve", []string{"serve", "--bogus"}},
		{"unknown_flag_run", []string{"run", "--bogus"}},
		{"unknown_flag_replay", []string{"replay", "--bogus"}},
		{"unknown_flag_doctor", []string{"doctor", "--bogus"}},
		{"unknown_flag_token", []string{"token", "--bogus"}},
		{"run_missing_task", []string{"run", "--workspace", dir}},
		{"replay_unknown_format", []string{"replay", "--format", "bogus"}},
		{"token_missing_action", []string{"token"}},
		{"token_unexpected_args", []string{"token", "list", "a", "b"}},
		{"serve_non_loopback_refused", []string{"serve", "--config", nonLoopback}},
		{"serve_malformed_config", []string{"serve", "--config", malformed}},
		{"serve_unknown_config_field", []string{"serve", "--config", unknownField}},
		{"doctor_malformed_config", []string{"doctor", "--config", malformed}},
		{"doctor_unknown_config_field", []string{"doctor", "--config", unknownField}},
	}

	snapshot := cliExitSnapshot{Version: p42CLIVersion}
	for _, tc := range cases {
		code, stdout, stderr := runCLIExitCapture(t, tc.args...)
		snapshot.Cases = append(snapshot.Cases, cliExitCase{
			Name:     tc.name,
			Args:     normalizeCLIArgs(tc.args, dir),
			ExitCode: code,
			Stdout:   normalizeCLIText(stdout, dir, usageText),
			Stderr:   normalizeCLIText(stderr, dir, usageText),
		})
	}

	got, err := canonicalCLIExitJSON(snapshot)
	if err != nil {
		t.Fatalf("marshal CLI exit snapshot: %v", err)
	}

	root := p42CLIRepoRoot(t)
	goldenPath := filepath.Join(root, p42CLIGoldenPath)
	if os.Getenv("UPDATE_CLI_EXIT_CONTRACT") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("write golden snapshot: %v", err)
		}
		t.Logf("updated CLI exit contract snapshot: %s", goldenPath)
		return
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read CLI exit golden %s: %v\nrun UPDATE_CLI_EXIT_CONTRACT=1 go test ./cmd/agent-runtime -run TestP42ContractCLIExitSnapshot -count=1", goldenPath, err)
	}
	if bytes.Equal(want, got) {
		return
	}

	reportDir := filepath.Join(root, p42CLIReportDir)
	if err := writeCLIExitDriftReport(reportDir, p42CLIGoldenPath, want, got); err != nil {
		t.Fatalf("write CLI exit drift report: %v", err)
	}
	t.Fatalf("CLI exit contract drifted from %s\n%s\nreport: %s\naccept an intentional change with UPDATE_CLI_EXIT_CONTRACT=1 go test ./cmd/agent-runtime -run TestP42ContractCLIExitSnapshot -count=1",
		p42CLIGoldenPath, firstLineDiff(want, got), reportDir)
}

// runCLIExitCapture is runCLICapture plus the exit status mapping used by main:
// exitCode prints the single "agent-runtime: <err>" line to stderr before the
// streams are restored.
func runCLIExitCapture(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}

	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() { b, _ := io.ReadAll(outR); outCh <- string(b) }()
	go func() { b, _ := io.ReadAll(errR); errCh <- string(b) }()

	code = exitCode(run(args))
	_ = outW.Close()
	_ = errW.Close()
	stdout = <-outCh
	stderr = <-errCh
	_ = outR.Close()
	_ = errR.Close()
	return code, stdout, stderr
}

func normalizeCLIArgs(args []string, dir string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = strings.ReplaceAll(arg, dir, "<tmp>")
	}
	return out
}

func normalizeCLIText(s, dir, usageText string) string {
	s = strings.ReplaceAll(s, dir, "<tmp>")
	s = strings.ReplaceAll(s, buildinfo.String(), "<buildinfo>")
	s = strings.ReplaceAll(s, usageText, "<usage>")
	return s
}

func canonicalCLIExitJSON(s cliExitSnapshot) ([]byte, error) {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func firstLineDiff(want, got []byte) string {
	wantLines := strings.Split(string(want), "\n")
	gotLines := strings.Split(string(got), "\n")
	for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			return fmt.Sprintf("first difference at line %d:\n  golden: %q\n  actual: %q", i+1, w, g)
		}
	}
	return "snapshots differ only in trailing bytes"
}

func writeCLIExitDriftReport(dir, golden string, want, got []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "cli-exit-contract-want.json"), want, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "cli-exit-contract-got.json"), got, 0o644); err != nil {
		return err
	}
	md := fmt.Sprintf("# CLI exit contract drift\n\nGolden: `%s`\n\n%s\n", golden, firstLineDiff(want, got))
	return os.WriteFile(filepath.Join(dir, "cli-exit-contract-report.md"), []byte(md), 0o644)
}

func p42CLIRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
