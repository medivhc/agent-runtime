// Command gc-check appends offline data-retention / gc acceptance checks to an
// existing acceptance report. The acceptance server must already be stopped:
// gc is an offline command and writes audit events (session.delete, gc.run).
//
// It seeds one old completed session (the session created by the online
// acceptance client), one recent protected session, an expired idempotency
// key pair and a credential lease row, then drives the real `agent-runtime gc`
// CLI in dry-run and real modes and verifies SQLite state and the audit chain.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

type options struct {
	bin     string
	config  string
	dataDir string
	report  string
	timeout time.Duration
}

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type versionInfo struct {
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	BuildDate     string `json:"build_date,omitempty"`
	SchemaVersion int    `json:"schema_version"`
}

type sseReport struct {
	FirstEventID int64  `json:"first_event_id"`
	LastEventID  int64  `json:"last_event_id"`
	EventsBefore int    `json:"events_before_break"`
	ReplayEvents int    `json:"replayed_events"`
	Truncated    bool   `json:"truncated"`
	Text         string `json:"text"`
}

type report struct {
	GeneratedAt string      `json:"generated_at"`
	Result      string      `json:"result"`
	Error       string      `json:"error,omitempty"`
	Version     versionInfo `json:"version"`
	BaseURL     string      `json:"base_url"`
	SessionID   string      `json:"session_id,omitempty"`
	TurnID      string      `json:"turn_id,omitempty"`
	DurationMS  int64       `json:"duration_ms"`
	SSE         sseReport   `json:"sse"`
	Sandbox     bool        `json:"sandbox"`
	Credential  bool        `json:"credential"`
	MCP         bool        `json:"mcp"`
	GC          bool        `json:"gc"`
	Checks      []check     `json:"checks"`
}

type gcReport struct {
	RanAt                  string   `json:"ran_at"`
	DryRun                 bool     `json:"dry_run"`
	SessionRetention       string   `json:"session_retention,omitempty"`
	SessionsCutoff         string   `json:"sessions_cutoff,omitempty"`
	SessionsRemoved        int      `json:"sessions_removed"`
	SessionIDs             []string `json:"session_ids"`
	TurnsRemoved           int      `json:"turns_removed"`
	MessagesRemoved        int      `json:"messages_removed"`
	ToolCallsRemoved       int      `json:"tool_calls_removed"`
	SandboxRunsRemoved     int      `json:"sandbox_runs_removed"`
	ProviderCallsRemoved   int      `json:"provider_calls_removed"`
	IdempotencyKeysRemoved int      `json:"idempotency_keys_removed"`
}

func main() {
	opts := options{}
	flag.StringVar(&opts.bin, "bin", "", "agent-runtime binary (required)")
	flag.StringVar(&opts.config, "config", "", "acceptance config.json (required)")
	flag.StringVar(&opts.dataDir, "data-dir", "", "acceptance data dir containing agent.db (required)")
	flag.StringVar(&opts.report, "report", "acceptance-report.json", "existing acceptance JSON report")
	flag.DurationVar(&opts.timeout, "timeout", 30*time.Second, "overall timeout")
	flag.Parse()
	if opts.bin == "" || opts.config == "" || opts.dataDir == "" {
		fmt.Fprintln(os.Stderr, "gc-check: -bin, -config and -data-dir are required")
		os.Exit(2)
	}

	rep, err := readReport(opts.report)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gc-check: %v\n", err)
		os.Exit(1)
	}
	start := time.Now()
	runErr := runChecks(opts, rep)
	rep.GC = true
	rep.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	rep.DurationMS += time.Since(start).Milliseconds()
	if runErr != nil {
		rep.Result = "failed"
		rep.Error = runErr.Error()
	}
	if err := writeReport(opts.report, rep); err != nil {
		fmt.Fprintf(os.Stderr, "gc-check: write report: %v\n", err)
		if runErr == nil {
			runErr = err
		}
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "acceptance: FAIL: %v\n", runErr)
		os.Exit(1)
	}
	fmt.Printf("acceptance: PASS (%d checks)\n", len(rep.Checks))
}

func runChecks(opts options, rep *report) error {
	ctx, cancel := context.WithTimeout(context.Background(), opts.timeout)
	defer cancel()

	target := rep.SessionID
	if target == "" {
		return errors.New("report has no session_id")
	}
	st, err := store.Open(ctx, filepath.Join(opts.dataDir, "agent.db"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	ok := func(name, detail string) {
		rep.Checks = append(rep.Checks, check{Name: name, OK: true, Detail: detail})
	}
	fail := func(name string, err error, detail string) error {
		rep.Checks = append(rep.Checks, check{Name: name, OK: false, Detail: detail})
		return fmt.Errorf("%s: %w", name, err)
	}

	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	oldStamp := store.FormatTime(old)
	nowStamp := store.FormatTime(now)

	sess, err := st.GetSession(ctx, target)
	if err != nil {
		return fail("gc.seed", fmt.Errorf("load acceptance session: %w", err), "")
	}
	switch sess.Status {
	case "idle", "completed", "failed", "cancelled":
	default:
		return fail("gc.seed", fmt.Errorf("acceptance session status = %q, want inactive", sess.Status), "")
	}
	var activeTurns int
	if err := st.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM turns WHERE session_id = ? AND status IN ('queued', 'running')`,
		target).Scan(&activeTurns); err != nil {
		return fail("gc.seed", err, "")
	}
	if activeTurns != 0 {
		return fail("gc.seed", fmt.Errorf("acceptance session has %d active turns", activeTurns), "")
	}

	// Age only the online acceptance session so it qualifies for retention.
	if _, err := st.DB().ExecContext(ctx,
		`UPDATE sessions SET updated_at = ? WHERE id = ?`, oldStamp, target); err != nil {
		return fail("gc.seed", fmt.Errorf("age acceptance session: %w", err), "")
	}
	const protectedID = "ses_gc_protected"
	if err := st.InsertSession(ctx, store.SessionRow{
		ID:           protectedID,
		Title:        "P54 gc protected",
		Status:       "idle",
		Provider:     "openai",
		Model:        "demo-model",
		Workspace:    "/tmp/agent-runtime-gc-protected",
		ClientID:     "default",
		MetadataJSON: "{}",
		CreatedAt:    nowStamp,
		UpdatedAt:    nowStamp,
	}); err != nil {
		return fail("gc.seed", fmt.Errorf("insert protected session: %w", err), "")
	}

	leaseCount := func() (int, error) {
		var n int
		err := st.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM credential_leases WHERE session_id = ?`, target).Scan(&n)
		return n, err
	}
	leasesBefore, err := leaseCount()
	if err != nil {
		return fail("gc.seed", fmt.Errorf("count credential leases: %w", err), "")
	}
	if leasesBefore == 0 {
		if err := st.CreateCredentialLease(ctx, store.CredentialLeaseRow{
			ID:              "lease_acceptance_gc",
			SessionID:       target,
			CredentialID:    "acceptance-api",
			VaultSecretName: "acceptance/api-token",
			Purpose:         "acceptance:gc-retention",
			Status:          "revoked",
			IssuedAt:        oldStamp,
			ExpiresAt:       store.FormatTime(old.Add(time.Minute)),
		}); err != nil {
			return fail("gc.seed", fmt.Errorf("insert credential lease: %w", err), "")
		}
		leasesBefore, err = leaseCount()
		if err != nil {
			return fail("gc.seed", fmt.Errorf("recount credential leases: %w", err), "")
		}
	}
	if leasesBefore == 0 {
		return fail("gc.seed", errors.New("no credential lease rows seeded"), "")
	}

	const (
		expiredComplete = "p54-gc-expired-complete"
		expiredPending  = "p54-gc-expired-pending"
		freshKey        = "p54-gc-fresh"
	)
	for _, row := range []struct {
		key     string
		expires time.Time
		state   string
	}{
		{expiredComplete, now.Add(-time.Minute), store.IdempotencyComplete},
		{expiredPending, now.Add(-10 * time.Second), store.IdempotencyPending},
		{freshKey, now.Add(time.Hour), store.IdempotencyComplete},
	} {
		if _, err := st.DB().ExecContext(ctx, `
			INSERT INTO idempotency_keys
				(key, method, path, request_hash, response_code, response_body, created_at, expires_at, state)
			VALUES (?, 'POST', '/v1/sessions', 'p54', 201, '{}', ?, ?, ?)`,
			row.key, oldStamp, store.FormatTime(row.expires), row.state); err != nil {
			return fail("gc.seed", fmt.Errorf("insert idempotency key %s: %w", row.key, err), "")
		}
	}

	countsBefore, err := st.CountSessionData(ctx, target)
	if err != nil {
		return fail("gc.seed", fmt.Errorf("count session rows: %w", err), "")
	}
	if countsBefore.Turns == 0 || countsBefore.Messages == 0 {
		return fail("gc.seed", fmt.Errorf("acceptance session has no turns/messages: %+v", countsBefore), "")
	}
	var auditBefore int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&auditBefore); err != nil {
		return fail("gc.seed", fmt.Errorf("count audit events: %w", err), "")
	}
	var targetAuditBefore int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events WHERE session_id = ?`, target).Scan(&targetAuditBefore); err != nil {
		return fail("gc.seed", fmt.Errorf("count session audit events: %w", err), "")
	}

	// 1) Dry-run: reports the same candidate/counts without mutating anything.
	dry, stderrText, err := runGCCLI(ctx, opts, "--session-retention", "24h", "--dry-run", "--json")
	if err != nil {
		return fail("gc.dry_run", err, stderrText)
	}
	if !dry.DryRun || dry.SessionsRemoved != 1 || len(dry.SessionIDs) != 1 || dry.SessionIDs[0] != target {
		return fail("gc.dry_run", fmt.Errorf("dry-run report = %+v, want 1 session [%s]", dry, target), "")
	}
	if dry.TurnsRemoved != countsBefore.Turns || dry.MessagesRemoved != countsBefore.Messages ||
		dry.ToolCallsRemoved != countsBefore.ToolCalls || dry.SandboxRunsRemoved != countsBefore.SandboxRuns ||
		dry.ProviderCallsRemoved != countsBefore.ProviderCalls {
		return fail("gc.dry_run", fmt.Errorf("dry-run counts %+v do not match session rows %+v", dry, countsBefore), "")
	}
	if dry.IdempotencyKeysRemoved != 2 {
		return fail("gc.dry_run", fmt.Errorf("dry-run idempotency_keys_removed = %d, want 2", dry.IdempotencyKeysRemoved), "")
	}
	if dry.SessionRetention == "" || dry.SessionsCutoff == "" {
		return fail("gc.dry_run", fmt.Errorf("dry-run missing retention/cutoff: %+v", dry), "")
	}
	if _, err := st.GetSession(ctx, target); err != nil {
		return fail("gc.dry_run", fmt.Errorf("dry-run removed session: %w", err), "")
	}
	countsAfterDry, err := st.CountSessionData(ctx, target)
	if err != nil || countsAfterDry != countsBefore {
		return fail("gc.dry_run", fmt.Errorf("dry-run changed session rows: %+v -> %+v (%v)", countsBefore, countsAfterDry, err), "")
	}
	for _, key := range []string{expiredComplete, expiredPending, freshKey} {
		if _, err := st.GetIdempotency(ctx, key); err != nil {
			return fail("gc.dry_run", fmt.Errorf("dry-run removed idempotency key %s: %w", key, err), "")
		}
	}
	var auditAfterDry int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&auditAfterDry); err != nil {
		return fail("gc.dry_run", fmt.Errorf("count audit events after dry-run: %w", err), "")
	}
	if auditAfterDry != auditBefore {
		return fail("gc.dry_run", fmt.Errorf("dry-run wrote audit events: %d -> %d", auditBefore, auditAfterDry), "")
	}
	if leasesAfterDry, err := leaseCount(); err != nil || leasesAfterDry != leasesBefore {
		return fail("gc.dry_run", fmt.Errorf("dry-run changed credential leases: %d -> %d (%v)", leasesBefore, leasesAfterDry, err), "")
	}
	ok("gc.dry_run", fmt.Sprintf("dry-run reported 1 session (%d turns/%d messages/%d tool calls) + 2 expired keys; no rows or audit changed",
		countsBefore.Turns, countsBefore.Messages, countsBefore.ToolCalls))

	// 2) Real gc: remove the aged session and expired idempotency keys.
	real, stderrText, err := runGCCLI(ctx, opts, "--session-retention", "24h", "--json")
	if err != nil {
		return fail("gc.session_purge", err, stderrText)
	}
	if real.DryRun || real.SessionsRemoved != 1 || len(real.SessionIDs) != 1 || real.SessionIDs[0] != target {
		return fail("gc.session_purge", fmt.Errorf("gc report = %+v, want removed [%s]", real, target), "")
	}
	if real.TurnsRemoved != countsBefore.Turns || real.MessagesRemoved != countsBefore.Messages ||
		real.ToolCallsRemoved != countsBefore.ToolCalls || real.SandboxRunsRemoved != countsBefore.SandboxRuns ||
		real.ProviderCallsRemoved != countsBefore.ProviderCalls {
		return fail("gc.session_purge", fmt.Errorf("gc counts %+v do not match session rows %+v", real, countsBefore), "")
	}
	if _, err := st.GetSession(ctx, target); !errors.Is(err, store.ErrNotFound) {
		return fail("gc.session_purge", fmt.Errorf("deleted session get err = %v, want ErrNotFound", err), "")
	}
	countsAfter, err := st.CountSessionData(ctx, target)
	if err != nil || countsAfter != (store.SessionDataCounts{}) {
		return fail("gc.session_purge", fmt.Errorf("cascade left rows for deleted session: %+v (%v)", countsAfter, err), "")
	}
	if _, err := st.GetSession(ctx, protectedID); err != nil {
		return fail("gc.session_purge", fmt.Errorf("protected recent session was removed: %w", err), "")
	}
	ok("gc.session_purge", fmt.Sprintf("removed %s and cascaded turns=%d messages=%d tool_calls=%d sandbox_runs=%d provider_calls=%d; protected session kept",
		target, real.TurnsRemoved, real.MessagesRemoved, real.ToolCallsRemoved, real.SandboxRunsRemoved, real.ProviderCallsRemoved))

	// 3) Idempotency: expired complete/pending removed, fresh retained.
	if real.IdempotencyKeysRemoved != 2 {
		return fail("gc.idempotency", fmt.Errorf("idempotency_keys_removed = %d, want 2", real.IdempotencyKeysRemoved), "")
	}
	for _, key := range []string{expiredComplete, expiredPending} {
		if _, err := st.GetIdempotency(ctx, key); !errors.Is(err, store.ErrNotFound) {
			return fail("gc.idempotency", fmt.Errorf("expired idempotency key %s err = %v, want ErrNotFound", key, err), "")
		}
	}
	if _, err := st.GetIdempotency(ctx, freshKey); err != nil {
		return fail("gc.idempotency", fmt.Errorf("fresh idempotency key removed: %w", err), "")
	}
	ok("gc.idempotency", "removed 2 expired keys (complete+pending) and kept fresh key")

	// 4) Compliance retention: audit rows, credential leases and delete/run audit.
	leasesAfter, err := leaseCount()
	if err != nil {
		return fail("gc.compliance_retention", fmt.Errorf("count credential leases: %w", err), "")
	}
	if leasesAfter != leasesBefore {
		return fail("gc.compliance_retention", fmt.Errorf("credential leases %d -> %d, want retained", leasesBefore, leasesAfter), "")
	}
	var auditAfter int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&auditAfter); err != nil {
		return fail("gc.compliance_retention", fmt.Errorf("count audit events: %w", err), "")
	}
	if auditAfter != auditBefore+2 {
		return fail("gc.compliance_retention", fmt.Errorf("audit events %d -> %d, want +2 (session.delete + gc.run)", auditBefore, auditAfter), "")
	}
	var targetAuditAfter int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events WHERE session_id = ?`, target).Scan(&targetAuditAfter); err != nil {
		return fail("gc.compliance_retention", fmt.Errorf("count session audit events: %w", err), "")
	}
	if targetAuditAfter != targetAuditBefore+1 {
		return fail("gc.compliance_retention",
			fmt.Errorf("session audit events %d -> %d, want retained + session.delete", targetAuditBefore, targetAuditAfter), "")
	}
	detailByAction, err := gcAuditDetails(ctx, st)
	if err != nil {
		return fail("gc.compliance_retention", err, "")
	}
	if err := checkGCDetails(detailByAction, countsBefore, real.IdempotencyKeysRemoved); err != nil {
		return fail("gc.compliance_retention", err, "")
	}
	ok("gc.compliance_retention", fmt.Sprintf("audit_events %d -> %d (session.delete + gc.run), credential_leases=%d retained, retention details recorded",
		auditBefore, auditAfter, leasesAfter))

	// 5) Audit hash chain remains verifiable after gc appended events.
	logger := audit.NewLogger(st, tools.BasicRedactor{})
	verify, err := logger.Verify(ctx)
	if err != nil {
		return fail("gc.audit_chain", fmt.Errorf("verify audit chain: %w", err), "")
	}
	if !verify.OK || verify.Checked != int64(auditBefore+2) {
		return fail("gc.audit_chain", fmt.Errorf("audit verify = %+v, want ok with %d events", verify, auditBefore+2), "")
	}
	ok("gc.audit_chain", fmt.Sprintf("hash chain ok, %d events checked after gc", verify.Checked))
	return nil
}

func runGCCLI(ctx context.Context, opts options, args ...string) (gcReport, string, error) {
	argv := append([]string{"gc", "--config", opts.config}, args...)
	cmd := exec.CommandContext(ctx, opts.bin, argv...)
	cmd.Env = append(os.Environ(), "AGENT_TRACE=off")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return gcReport{}, strings.TrimSpace(stderr.String()),
			fmt.Errorf("run gc %s: %w (stderr=%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	var report gcReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return gcReport{}, strings.TrimSpace(stderr.String()),
			fmt.Errorf("decode gc JSON: %w (stdout=%s)", err, strings.TrimSpace(stdout.String()))
	}
	return report, strings.TrimSpace(stderr.String()), nil
}

func gcAuditDetails(ctx context.Context, st *store.Store) (map[string]map[string]any, error) {
	rows, err := st.DB().QueryContext(ctx, `
		SELECT action, detail_json FROM audit_events
		WHERE action IN ('session.delete', 'gc.run') AND outcome = 'ok'
		ORDER BY seq DESC`)
	if err != nil {
		return nil, fmt.Errorf("query gc audit events: %w", err)
	}
	defer rows.Close()
	out := make(map[string]map[string]any)
	for rows.Next() {
		var action, raw string
		if err := rows.Scan(&action, &raw); err != nil {
			return nil, fmt.Errorf("scan gc audit event: %w", err)
		}
		if _, exists := out[action]; exists {
			return nil, fmt.Errorf("duplicate %s audit event", action)
		}
		detail := make(map[string]any)
		if err := json.Unmarshal([]byte(raw), &detail); err != nil {
			return nil, fmt.Errorf("decode %s audit detail: %w", action, err)
		}
		out[action] = detail
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate gc audit events: %w", err)
	}
	return out, nil
}

func checkGCDetails(details map[string]map[string]any, counts store.SessionDataCounts, idemRemoved int) error {
	del, ok := details["session.delete"]
	if !ok {
		return errors.New("missing session.delete audit event")
	}
	if del["reason"] != "retention" {
		return fmt.Errorf("session.delete reason = %v, want retention", del["reason"])
	}
	if del["retention"] != "24h0m0s" || del["cutoff"] == "" {
		return fmt.Errorf("session.delete retention/cutoff = %v/%v", del["retention"], del["cutoff"])
	}
	for field, want := range map[string]int{
		"turns":          counts.Turns,
		"messages":       counts.Messages,
		"tool_calls":     counts.ToolCalls,
		"sandbox_runs":   counts.SandboxRuns,
		"provider_calls": counts.ProviderCalls,
	} {
		if got, _ := del[field].(float64); int(got) != want {
			return fmt.Errorf("session.delete detail.%s = %v, want %d", field, del[field], want)
		}
	}
	run, ok := details["gc.run"]
	if !ok {
		return errors.New("missing gc.run audit event")
	}
	if run["dry_run"] != false {
		return fmt.Errorf("gc.run dry_run = %v, want false", run["dry_run"])
	}
	if got, _ := run["sessions_removed"].(float64); int(got) != 1 {
		return fmt.Errorf("gc.run sessions_removed = %v, want 1", run["sessions_removed"])
	}
	if got, _ := run["idempotency_keys_removed"].(float64); int(got) != idemRemoved {
		return fmt.Errorf("gc.run idempotency_keys_removed = %v, want %d", run["idempotency_keys_removed"], idemRemoved)
	}
	if run["audit_events_retained"] != true || run["credential_leases_retained"] != true {
		return fmt.Errorf("gc.run retention flags = audit:%v leases:%v, want true/true",
			run["audit_events_retained"], run["credential_leases_retained"])
	}
	return nil
}

func readReport(path string) (*report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var rep report
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if rep.Result != "passed" {
		return nil, fmt.Errorf("%s result = %q, want passed before gc phase", path, rep.Result)
	}
	return &rep, nil
}

func markdownPath(jsonPath string) string {
	ext := filepath.Ext(jsonPath)
	return strings.TrimSuffix(jsonPath, ext) + ".md"
}

func writeReport(path string, rep *report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# agent-runtime acceptance report\n\n")
	fmt.Fprintf(&b, "- **Result**: %s\n", strings.ToUpper(rep.Result))
	if rep.Error != "" {
		fmt.Fprintf(&b, "- **Error**: %s\n", rep.Error)
	}
	fmt.Fprintf(&b, "- **Generated**: %s\n", rep.GeneratedAt)
	fmt.Fprintf(&b, "- **Version**: %s (%s), schema v%d\n",
		rep.Version.Version, rep.Version.Commit, rep.Version.SchemaVersion)
	fmt.Fprintf(&b, "- **Base URL**: %s\n", rep.BaseURL)
	fmt.Fprintf(&b, "- **Session**: %s\n", rep.SessionID)
	fmt.Fprintf(&b, "- **Turn**: %s\n", rep.TurnID)
	fmt.Fprintf(&b, "- **Sandbox**: %t\n", rep.Sandbox)
	fmt.Fprintf(&b, "- **Credential proxy**: %t\n", rep.Credential)
	fmt.Fprintf(&b, "- **MCP adapter**: %t\n", rep.MCP)
	fmt.Fprintf(&b, "- **Data retention / gc**: %t\n", rep.GC)
	fmt.Fprintf(&b, "- **Duration**: %d ms\n\n", rep.DurationMS)
	fmt.Fprintf(&b, "## SSE reconnect\n\n")
	fmt.Fprintf(&b, "- First event id: %d\n", rep.SSE.FirstEventID)
	fmt.Fprintf(&b, "- Last event id: %d\n", rep.SSE.LastEventID)
	fmt.Fprintf(&b, "- Events before break: %d\n", rep.SSE.EventsBefore)
	fmt.Fprintf(&b, "- Replayed events: %d\n", rep.SSE.ReplayEvents)
	fmt.Fprintf(&b, "- Replay truncated: %t\n", rep.SSE.Truncated)
	fmt.Fprintf(&b, "- Reconstructed text: `%s`\n\n", rep.SSE.Text)
	fmt.Fprintf(&b, "## Checks\n\n")
	fmt.Fprintf(&b, "| Check | Result | Detail |\n|---|---|---|\n")
	for _, c := range rep.Checks {
		state := "PASS"
		if !c.OK {
			state = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", c.Name, state, strings.ReplaceAll(c.Detail, "|", "\\|"))
	}
	return os.WriteFile(markdownPath(path), []byte(b.String()), 0o644)
}
