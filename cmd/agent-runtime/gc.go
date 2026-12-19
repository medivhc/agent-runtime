package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// gcReport is the machine-readable result of one gc run. Removed counts
// describe what the run would remove when DryRun is true.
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

// runGC reclaims bounded local state. It is an offline maintenance command:
// stop `serve` first so no live audit logger keeps writing after GC appends its
// session.delete / gc.run events. Audit events and credential lease metadata
// are deliberately retained to preserve the hash chain and compliance history.
func runGC(args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	dataDir := fs.String("data-dir", "", "data directory (default: config data_dir)")
	sessionRetention := fs.Duration("session-retention", 0, "delete idle/terminal sessions without active turns updated at least this long ago (0 keeps all sessions)")
	cleanIdempotency := fs.Bool("idempotency", true, "delete expired idempotency keys")
	dryRun := fs.Bool("dry-run", false, "report what would be removed without deleting or writing audit events")
	jsonOut := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: agent-runtime gc [flags]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("gc: unexpected arguments %v", fs.Args())
	}
	if *sessionRetention < 0 {
		return errors.New("gc: --session-retention must be >= 0")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	dir := config.ExpandHome(cfg.DataDir)
	if strings.TrimSpace(*dataDir) != "" {
		dir = config.ExpandHome(*dataDir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("gc: create data dir: %w", err)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}

	now := time.Now().UTC()
	report := gcReport{
		RanAt:      now.Format(time.RFC3339Nano),
		DryRun:     *dryRun,
		SessionIDs: []string{},
	}
	var logger audit.Logger
	if !*dryRun {
		logger = audit.NewLogger(st, tools.BasicRedactor{})
	}

	if *sessionRetention > 0 {
		cutoff := store.FormatTime(now.Add(-*sessionRetention))
		report.SessionRetention = sessionRetention.String()
		report.SessionsCutoff = cutoff
		candidates, err := st.ListGCSessions(ctx, cutoff)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			if *dryRun {
				counts, err := st.CountSessionData(ctx, candidate.ID)
				if err != nil {
					return err
				}
				report.SessionsRemoved++
				report.SessionIDs = append(report.SessionIDs, candidate.ID)
				addGCCounts(&report, counts)
				continue
			}
			purged, counts, err := st.PurgeSession(ctx, candidate.ID, cutoff)
			if err != nil {
				return err
			}
			if !purged {
				continue
			}
			report.SessionsRemoved++
			report.SessionIDs = append(report.SessionIDs, candidate.ID)
			addGCCounts(&report, counts)
			detail, err := json.Marshal(map[string]any{
				"reason":         "retention",
				"retention":      sessionRetention.String(),
				"cutoff":         cutoff,
				"turns":          counts.Turns,
				"messages":       counts.Messages,
				"tool_calls":     counts.ToolCalls,
				"sandbox_runs":   counts.SandboxRuns,
				"provider_calls": counts.ProviderCalls,
			})
			if err != nil {
				return fmt.Errorf("gc: marshal session.delete detail: %w", err)
			}
			if err := logger.Emit(ctx, audit.Event{
				Time:      now,
				SessionID: candidate.ID,
				Actor:     "cli",
				Action:    "session.delete",
				Outcome:   "ok",
				Target:    candidate.ID,
				Detail:    detail,
			}); err != nil {
				return fmt.Errorf("gc: audit session.delete: %w", err)
			}
		}
	}

	if *cleanIdempotency {
		stamp := store.FormatTime(now)
		if *dryRun {
			n, err := st.CountExpiredIdempotency(ctx, stamp)
			if err != nil {
				return err
			}
			report.IdempotencyKeysRemoved = n
		} else {
			n, err := st.DeleteExpiredIdempotency(ctx, stamp)
			if err != nil {
				return err
			}
			report.IdempotencyKeysRemoved = n
		}
	}

	if !*dryRun {
		detail := map[string]any{
			"dry_run":                    false,
			"sessions_removed":           report.SessionsRemoved,
			"idempotency_keys_removed":   report.IdempotencyKeysRemoved,
			"session_retention":          report.SessionRetention,
			"sessions_cutoff":            report.SessionsCutoff,
			"audit_events_retained":      true,
			"credential_leases_retained": true,
		}
		raw, err := json.Marshal(detail)
		if err != nil {
			return fmt.Errorf("gc: marshal gc.run detail: %w", err)
		}
		if err := logger.Emit(ctx, audit.Event{
			Time:    now,
			Actor:   "cli",
			Action:  "gc.run",
			Outcome: "ok",
			Target:  "gc",
			Detail:  raw,
		}); err != nil {
			return fmt.Errorf("gc: audit gc.run: %w", err)
		}
	}

	if *jsonOut {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return fmt.Errorf("gc: marshal report: %w", err)
		}
		fmt.Println(string(raw))
		return nil
	}

	verb := "removed"
	if report.DryRun {
		verb = "dry-run: would remove"
	}
	fmt.Printf("gc: %s %d session(s) and %d expired idempotency key(s)\n",
		verb, report.SessionsRemoved, report.IdempotencyKeysRemoved)
	if report.SessionsRemoved > 0 {
		fmt.Printf("  session rows: turns=%d messages=%d tool_calls=%d sandbox_runs=%d provider_calls=%d\n",
			report.TurnsRemoved, report.MessagesRemoved, report.ToolCallsRemoved,
			report.SandboxRunsRemoved, report.ProviderCallsRemoved)
		fmt.Printf("  session_ids: %s\n", strings.Join(report.SessionIDs, ", "))
	}
	fmt.Println("  audit: retained (append-only; gc never prunes audit_events or credential_leases)")
	return nil
}

func addGCCounts(report *gcReport, counts store.SessionDataCounts) {
	report.TurnsRemoved += counts.Turns
	report.MessagesRemoved += counts.Messages
	report.ToolCallsRemoved += counts.ToolCalls
	report.SandboxRunsRemoved += counts.SandboxRuns
	report.ProviderCallsRemoved += counts.ProviderCalls
}
