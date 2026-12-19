package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSummarizeSoak(t *testing.T) {
	samples := []soakSample{
		{ElapsedS: 0, RSSBytes: 100 * mib, DBBytes: 10 * mib, WALBytes: 2 * mib, SHMBytes: 1 * mib, TotalBytes: 13 * mib, OpenFDs: 10},
		{ElapsedS: 1800, RSSBytes: 160 * mib, DBBytes: 60 * mib, WALBytes: 29 * mib, SHMBytes: 1 * mib, TotalBytes: 90 * mib, OpenFDs: 20},
		{ElapsedS: 3600, RSSBytes: 140 * mib, DBBytes: 70 * mib, WALBytes: 8 * mib, SHMBytes: 1 * mib, TotalBytes: 79 * mib, OpenFDs: 15},
	}
	s := summarizeSoak(samples)
	if s.Samples != 3 || s.DurationS != 3600 {
		t.Fatalf("samples/duration = %d/%.1f, want 3/3600", s.Samples, s.DurationS)
	}
	if s.RSSStart != 100*mib || s.RSSEnd != 140*mib || s.RSSPeak != 160*mib {
		t.Fatalf("rss start/end/peak = %d/%d/%d", s.RSSStart, s.RSSEnd, s.RSSPeak)
	}
	if s.RSSGrowth != 40*mib || s.RSSMiBHr != 40 {
		t.Fatalf("rss growth = %d (%f MiB/h), want 40 MiB / 40 MiB/h", s.RSSGrowth, s.RSSMiBHr)
	}
	if s.DBStart != 10*mib || s.DBEnd != 70*mib || s.DBPeak != 70*mib || s.DBGrowth != 60*mib {
		t.Fatalf("db start/end/peak/growth = %d/%d/%d/%d", s.DBStart, s.DBEnd, s.DBPeak, s.DBGrowth)
	}
	if s.WALStart != 2*mib || s.WALEnd != 8*mib || s.WALPeak != 29*mib || s.WALGrowth != 6*mib {
		t.Fatalf("wal start/end/peak/growth = %d/%d/%d/%d", s.WALStart, s.WALEnd, s.WALPeak, s.WALGrowth)
	}
	if s.SHMEnd != 1*mib {
		t.Fatalf("shm end = %d, want %d", s.SHMEnd, 1*mib)
	}
	if s.DiskStart != 13*mib || s.DiskEnd != 79*mib || s.DiskPeak != 90*mib || s.DiskGrowth != 66*mib || s.DiskMiBHr != 66 {
		t.Fatalf("disk start/end/peak/growth/rate = %d/%d/%d/%d/%f", s.DiskStart, s.DiskEnd, s.DiskPeak, s.DiskGrowth, s.DiskMiBHr)
	}
	if s.OpenFDEnd != 15 {
		t.Fatalf("open fds end = %d, want 15", s.OpenFDEnd)
	}
	if got := summarizeSoak(nil); got != (soakSummary{}) {
		t.Fatalf("empty summary = %+v, want zero", got)
	}
}

func TestParseVmRSS(t *testing.T) {
	data := []byte("Name:\tagent-runtime\nVmPeak:\t 100000 kB\nVmRSS:\t  12345 kB\nThreads:\t8\n")
	if got, want := parseVmRSS(data), uint64(12345*1024); got != want {
		t.Fatalf("parseVmRSS = %d, want %d", got, want)
	}
	for _, bad := range [][]byte{
		[]byte("Name:\tagent-runtime\n"),
		[]byte("VmRSS:\n"),
		[]byte("VmRSS:\tnot-a-number kB\n"),
	} {
		if got := parseVmRSS(bad); got != 0 {
			t.Fatalf("parseVmRSS(%q) = %d, want 0", bad, got)
		}
	}
}

func TestSoakFailureList(t *testing.T) {
	td := newTrialData()
	td.addOp()
	base := &soakDetails{
		Summary: soakSummary{RSSGrowth: 10 * mib, DiskGrowth: 20 * mib},
		AuditOK: true,
	}
	if failures := soakFailureList(td, base); len(failures) != 0 {
		t.Fatalf("thresholds disabled: failures = %v, want none", failures)
	}

	td.addError(os.ErrClosed)
	base.MaxRSSGrowthMB = 5
	base.MaxDBGrowthMB = 15
	base.AuditOK = false
	failures := soakFailureList(td, base)
	if len(failures) != 4 {
		t.Fatalf("failures = %v, want 4 entries (errors, RSS, disk, audit)", failures)
	}
	joined := strings.Join(failures, " | ")
	for _, want := range []string{"1 errors", "RSS growth 10.0 MiB exceeds 5 MiB", "disk growth 20.0 MiB exceeds 15 MiB", "audit chain verification failed"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("failures = %q, want substring %q", joined, want)
		}
	}

	empty := newTrialData()
	base.MaxRSSGrowthMB = 0
	base.MaxDBGrowthMB = 0
	if failures := soakFailureList(empty, base); len(failures) != 2 {
		t.Fatalf("empty run failures = %v, want no operations + audit failed", failures)
	}
}

func TestWriteSoakMarkdown(t *testing.T) {
	tr := newTrialData()
	tr.record("ttft_ms", 12*1e6)
	tr.record("turn_ms", 60*1e6)
	tr.addOp()
	tr.setCounter("turns_completed", 1)
	agg := &Aggregate{
		Config: map[string]any{
			"workers":            4,
			"soak_create_every":  50,
			"duration_s":         3600.0,
			"sample_interval_ms": 1000.0,
		},
		Trials: []trialResult{{
			Ops:        1,
			Throughput: 1,
			Metrics:    tr.stats(),
			Details:    tr.counterValues(),
			Soak: &soakDetails{
				Samples:      []soakSample{{ElapsedS: 3600, RSSBytes: 50 * mib, DBBytes: 5 * mib, WALBytes: mib, SHMBytes: mib, TotalBytes: 7 * mib}},
				Summary:      summarizeSoak([]soakSample{{ElapsedS: 3600, RSSBytes: 50 * mib, DBBytes: 5 * mib, WALBytes: mib, SHMBytes: mib, TotalBytes: 7 * mib}}),
				AuditOK:      true,
				AuditChecked: 42,
				Pass:         true,
			},
		}},
	}
	path := filepath.Join(t.TempDir(), "soak-report.md")
	if err := writeSoakMarkdown(path, agg); err != nil {
		t.Fatalf("writeSoakMarkdown: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"Result: **PASS**", "Audit verify: ok=true checked=42", "## Latency", "ttft_ms",
		"## Resources", "RSS (MiB)", "`turns_completed`: 1", "thresholds:",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("report missing %q:\n%s", want, body)
		}
	}
}

func TestStreamTrackerFinalStatus(t *testing.T) {
	const body = "event: turn.finished\n" +
		`data: {"turn_id":"t1","status":"completed"}` + "\n\n"
	tr := newStreamTracker()
	tr.setSubmit(time.Now())
	readSSE(strings.NewReader(body), tr)
	if got := tr.finalStatus(); got != "completed" {
		t.Fatalf("final status = %q, want completed", got)
	}
	select {
	case <-tr.done:
	default:
		t.Fatal("turn.finished did not close done")
	}
}
