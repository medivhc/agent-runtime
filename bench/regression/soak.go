package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// soakSample is one point-in-time resource snapshot of the running server.
// ElapsedS is relative to the first workload request, not process start.
type soakSample struct {
	ElapsedS   float64 `json:"elapsed_s"`
	RSSBytes   uint64  `json:"rss_bytes"`
	DBBytes    int64   `json:"db_bytes"`
	WALBytes   int64   `json:"wal_bytes"`
	SHMBytes   int64   `json:"shm_bytes"`
	TotalBytes int64   `json:"total_bytes"`
	OpenFDs    int     `json:"open_fds,omitempty"`
}

// soakSummary turns the time series into start/end/peak/growth values. The
// per-hour values are linear projections from the observed run and are only as
// meaningful as the sample window; the raw samples are always kept in JSON.
type soakSummary struct {
	Samples    int     `json:"samples"`
	DurationS  float64 `json:"duration_s"`
	RSSStart   uint64  `json:"rss_start_bytes"`
	RSSEnd     uint64  `json:"rss_end_bytes"`
	RSSPeak    uint64  `json:"rss_peak_bytes"`
	RSSGrowth  int64   `json:"rss_growth_bytes"`
	RSSMiBHr   float64 `json:"rss_growth_mib_per_hour"`
	DBStart    int64   `json:"db_start_bytes"`
	DBEnd      int64   `json:"db_end_bytes"`
	DBPeak     int64   `json:"db_peak_bytes"`
	DBGrowth   int64   `json:"db_growth_bytes"`
	WALStart   int64   `json:"wal_start_bytes"`
	WALEnd     int64   `json:"wal_end_bytes"`
	WALPeak    int64   `json:"wal_peak_bytes"`
	WALGrowth  int64   `json:"wal_growth_bytes"`
	SHMEnd     int64   `json:"shm_end_bytes"`
	DiskStart  int64   `json:"total_disk_start_bytes"`
	DiskEnd    int64   `json:"total_disk_end_bytes"`
	DiskPeak   int64   `json:"total_disk_peak_bytes"`
	DiskGrowth int64   `json:"total_disk_growth_bytes"`
	DiskMiBHr  float64 `json:"total_disk_growth_mib_per_hour"`
	OpenFDEnd  int     `json:"open_fds_end"`
}

// soakDetails is embedded in the trial result so the JSON report is
// self-contained (raw samples + summary + verdict).
type soakDetails struct {
	Samples        []soakSample `json:"samples"`
	Summary        soakSummary  `json:"summary"`
	AuditOK        bool         `json:"audit_ok"`
	AuditChecked   int          `json:"audit_checked"`
	AuditBrokenSeq int64        `json:"audit_broken_seq"`
	AuditReason    string       `json:"audit_reason,omitempty"`
	MaxRSSGrowthMB float64      `json:"max_rss_growth_mb"`
	MaxDBGrowthMB  float64      `json:"max_db_growth_mb"`
	Pass           bool         `json:"pass"`
	Failures       []string     `json:"failures,omitempty"`
}

const mib = 1024 * 1024

func summarizeSoak(samples []soakSample) soakSummary {
	if len(samples) == 0 {
		return soakSummary{}
	}
	first := samples[0]
	last := samples[len(samples)-1]
	out := soakSummary{
		Samples:   len(samples),
		DurationS: last.ElapsedS,
		RSSStart:  first.RSSBytes,
		RSSEnd:    last.RSSBytes,
		RSSPeak:   first.RSSBytes,
		DBStart:   first.DBBytes,
		DBEnd:     last.DBBytes,
		DBPeak:    first.DBBytes,
		WALStart:  first.WALBytes,
		WALEnd:    last.WALBytes,
		WALPeak:   first.WALBytes,
		SHMEnd:    last.SHMBytes,
		DiskStart: first.TotalBytes,
		DiskEnd:   last.TotalBytes,
		DiskPeak:  first.TotalBytes,
		OpenFDEnd: last.OpenFDs,
	}
	for _, s := range samples {
		if s.RSSBytes > out.RSSPeak {
			out.RSSPeak = s.RSSBytes
		}
		if s.DBBytes > out.DBPeak {
			out.DBPeak = s.DBBytes
		}
		if s.WALBytes > out.WALPeak {
			out.WALPeak = s.WALBytes
		}
		if s.TotalBytes > out.DiskPeak {
			out.DiskPeak = s.TotalBytes
		}
	}
	out.RSSGrowth = int64(out.RSSEnd) - int64(out.RSSStart)
	out.DBGrowth = out.DBEnd - out.DBStart
	out.WALGrowth = out.WALEnd - out.WALStart
	out.DiskGrowth = out.DiskEnd - out.DiskStart
	if out.DurationS > 0 {
		hours := out.DurationS / 3600.0
		out.RSSMiBHr = (float64(out.RSSGrowth) / mib) / hours
		out.DiskMiBHr = (float64(out.DiskGrowth) / mib) / hours
	}
	return out
}

type soakMonitor struct {
	mu      sync.Mutex
	root    string
	pid     int
	started time.Time
	samples []soakSample
}

func newSoakMonitor(root string, pid int, started time.Time) *soakMonitor {
	return &soakMonitor{root: root, pid: pid, started: started}
}

func (m *soakMonitor) sample() {
	now := time.Now()
	elapsed := now.Sub(m.started).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	db := fileSize(filepath.Join(m.root, "agent.db"))
	wal := fileSize(filepath.Join(m.root, "agent.db-wal"))
	shm := fileSize(filepath.Join(m.root, "agent.db-shm"))
	s := soakSample{
		ElapsedS:   elapsed,
		RSSBytes:   readRSSBytes(m.pid),
		DBBytes:    db,
		WALBytes:   wal,
		SHMBytes:   shm,
		TotalBytes: db + wal + shm,
		OpenFDs:    openFDCount(m.pid),
	}
	m.mu.Lock()
	m.samples = append(m.samples, s)
	m.mu.Unlock()
}

func (m *soakMonitor) snapshot() []soakSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]soakSample, len(m.samples))
	copy(out, m.samples)
	return out
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func readRSSBytes(pid int) uint64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	return parseVmRSS(data)
}

// parseVmRSS extracts VmRSS (reported in kB by Linux /proc/<pid>/status).
func parseVmRSS(data []byte) uint64 {
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}

func openFDCount(pid int) int {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return 0
	}
	return len(entries)
}

func runSoak(o options, agent *agentProcess, trial int) (*trialData, *soakDetails, error) {
	td := newTrialData()
	runStart := time.Now()
	deadline := runStart.Add(o.duration)
	monitor := newSoakMonitor(agent.root, agent.cmd.Process.Pid, runStart)
	monitor.sample()

	stopSampling := make(chan struct{})
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		ticker := time.NewTicker(o.sampleEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				monitor.sample()
			case <-stopSampling:
				return
			}
		}
	}()

	runID := fmt.Sprintf("soak-%d", time.Now().UnixNano())
	var wg sync.WaitGroup
	for worker := 0; worker < o.workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			soakWorker(o, agent.env, td, worker, runID, deadline)
		}(worker)
	}
	wg.Wait()
	close(stopSampling)
	<-samplerDone

	verifyCtx, cancel := context.WithTimeout(context.Background(), minDuration(o.timeout, 15*time.Second))
	var audit struct {
		OK        bool   `json:"ok"`
		Checked   int    `json:"checked"`
		BrokenSeq int64  `json:"broken_seq"`
		Reason    string `json:"reason"`
	}
	auditErr := agent.env.doJSON(verifyCtx, http.MethodGet, "/v1/audit/verify", nil, &audit)
	cancel()
	if auditErr != nil {
		td.addError(fmt.Errorf("audit verify: %w", auditErr))
	} else if !audit.OK {
		td.addError(fmt.Errorf("audit verify: ok=false broken_seq=%d reason=%s", audit.BrokenSeq, audit.Reason))
	}
	td.setCounter("audit_checked", audit.Checked)
	if audit.OK {
		td.setCounter("audit_ok", 1)
	}

	td.wall = time.Since(runStart)
	monitor.sample()

	details := &soakDetails{
		Samples:        monitor.snapshot(),
		AuditOK:        audit.OK,
		AuditChecked:   audit.Checked,
		AuditBrokenSeq: audit.BrokenSeq,
		AuditReason:    audit.Reason,
		MaxRSSGrowthMB: o.maxRSSGrowth,
		MaxDBGrowthMB:  o.maxDBGrowth,
	}
	details.Summary = summarizeSoak(details.Samples)
	details.Failures = soakFailureList(td, details)
	details.Pass = len(details.Failures) == 0
	return td, details, nil
}

func soakFailureList(td *trialData, d *soakDetails) []string {
	var failures []string
	if td.errors > 0 {
		failures = append(failures, fmt.Sprintf("%d errors", td.errors))
	}
	if td.ops == 0 {
		failures = append(failures, "no operations completed")
	}
	if d.MaxRSSGrowthMB > 0 && d.Summary.RSSGrowth > int64(d.MaxRSSGrowthMB*mib) {
		failures = append(failures, fmt.Sprintf("RSS growth %.1f MiB exceeds %g MiB",
			float64(d.Summary.RSSGrowth)/mib, d.MaxRSSGrowthMB))
	}
	if d.MaxDBGrowthMB > 0 && d.Summary.DiskGrowth > int64(d.MaxDBGrowthMB*mib) {
		failures = append(failures, fmt.Sprintf("disk growth %.1f MiB exceeds %g MiB",
			float64(d.Summary.DiskGrowth)/mib, d.MaxDBGrowthMB))
	}
	if !d.AuditOK {
		failures = append(failures, "audit chain verification failed")
	}
	return failures
}

func soakWorker(o options, env *agentEnv, td *trialData, worker int, runID string, deadline time.Time) {
	session := ""
	sessionsCreated := 0
	turns := 0
	for time.Now().Before(deadline) {
		create := session == "" || (o.createEvery > 0 && turns > 0 && turns%o.createEvery == 0)
		if create {
			sessionsCreated++
			key := ""
			if o.idempotency == "unique" {
				key = fmt.Sprintf("%s-w%d-s%d", runID, worker, sessionsCreated)
			}
			opCtx, cancel := context.WithTimeout(context.Background(), o.timeout)
			start := time.Now()
			status, id, err := env.createSessionStatus(opCtx,
				fmt.Sprintf("soak-%d-%d", worker, sessionsCreated), key)
			cancel()
			if err != nil {
				td.addError(fmt.Errorf("worker %d create: %w", worker, err))
				soakBackoff(deadline, 100*time.Millisecond)
				continue
			}
			if status != http.StatusCreated || id == "" {
				td.addError(fmt.Errorf("worker %d create: status=%d id=%q", worker, status, id))
				soakBackoff(deadline, 100*time.Millisecond)
				continue
			}
			td.record("create_ms", time.Since(start))
			td.addOp()
			td.incCounter("sessions_created")
			session = id
		}
		if !time.Now().Before(deadline) {
			return
		}
		if err := soakTurn(o, env, td, session); err != nil {
			td.addError(fmt.Errorf("worker %d turn: %w", worker, err))
			soakBackoff(deadline, 100*time.Millisecond)
			continue
		}
		turns++
		td.addOp()
		td.incCounter("turns_completed")
	}
}

func soakTurn(o options, env *agentEnv, td *trialData, session string) error {
	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		env.baseURL+"/v1/sessions/"+session+"/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := env.client.Do(req)
	if err != nil {
		return fmt.Errorf("open SSE: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return fmt.Errorf("open SSE: status %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	tracker := newStreamTracker()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readSSE(resp.Body, tracker)
	}()
	cleanup := func() {
		cancel()
		_ = resp.Body.Close()
		<-readerDone
	}

	tracker.setSubmit(time.Now())
	if err := env.submitTurn(ctx, session, "hello"); err != nil {
		cleanup()
		return fmt.Errorf("submit turn: %w", err)
	}
	select {
	case <-tracker.done:
	case <-ctx.Done():
		cleanup()
		return fmt.Errorf("wait turn: %w", ctx.Err())
	}
	ttft, total, err := tracker.result()
	status := tracker.finalStatus()
	cleanup()
	if err != nil {
		return err
	}
	if status != "" && status != "completed" {
		return fmt.Errorf("turn finished with status %q", status)
	}
	if ttft > 0 {
		td.record("ttft_ms", ttft)
	}
	if total > 0 {
		td.record("turn_ms", total)
	}
	return nil
}

func soakBackoff(deadline time.Time, d time.Duration) {
	if time.Until(deadline) <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-time.After(time.Until(deadline)):
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 || a > b {
		return b
	}
	return a
}

func soakFailures(a *Aggregate) []string {
	if len(a.Trials) == 0 || a.Trials[0].Soak == nil {
		return []string{"missing soak result"}
	}
	return append([]string(nil), a.Trials[0].Soak.Failures...)
}

func printSoakSummary(d *soakDetails) {
	s := d.Summary
	fmt.Printf("  soak: duration=%.1fs samples=%d pass=%v\n", s.DurationS, s.Samples, d.Pass)
	fmt.Printf("  rss:  start=%.1fMiB end=%.1fMiB peak=%.1fMiB delta=%+.1fMiB (%+.2f MiB/h) fds_end=%d\n",
		float64(s.RSSStart)/mib, float64(s.RSSEnd)/mib, float64(s.RSSPeak)/mib,
		float64(s.RSSGrowth)/mib, s.RSSMiBHr, s.OpenFDEnd)
	fmt.Printf("  disk: start=%.1fMiB end=%.1fMiB peak=%.1fMiB delta=%+.1fMiB (%+.2f MiB/h) db=%.1fMiB wal=%.1fMiB shm=%.1fMiB\n",
		float64(s.DiskStart)/mib, float64(s.DiskEnd)/mib, float64(s.DiskPeak)/mib,
		float64(s.DiskGrowth)/mib, s.DiskMiBHr,
		float64(s.DBEnd)/mib, float64(s.WALEnd)/mib, float64(s.SHMEnd)/mib)
	fmt.Printf("  audit: ok=%v checked=%d broken_seq=%d\n", d.AuditOK, d.AuditChecked, d.AuditBrokenSeq)
	if len(d.Failures) > 0 {
		fmt.Printf("  failures: %s\n", strings.Join(d.Failures, "; "))
	}
}

func writeSoakMarkdown(path string, a *Aggregate) error {
	if len(a.Trials) == 0 || a.Trials[0].Soak == nil {
		return fmt.Errorf("missing soak result")
	}
	tr := a.Trials[0]
	d := tr.Soak
	s := d.Summary
	result := "PASS"
	if !d.Pass {
		result = "FAIL"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# agent-runtime soak report\n\n")
	fmt.Fprintf(&b, "- Result: **%s**\n", result)
	if len(d.Failures) > 0 {
		fmt.Fprintf(&b, "- Failures: %s\n", strings.Join(d.Failures, "; "))
	}
	fmt.Fprintf(&b, "- Mode: `soak` (workers=%v, create_every=%v, duration=%vs, sample_interval=%vms)\n",
		a.Config["workers"], a.Config["soak_create_every"], a.Config["duration_s"], a.Config["sample_interval_ms"])
	fmt.Fprintf(&b, "- Observed duration: %.1fs (%d samples)\n", s.DurationS, s.Samples)
	fmt.Fprintf(&b, "- Completed operations: %d (%.2f ops/s), errors: %d\n", tr.Ops, tr.Throughput, tr.Errors)
	fmt.Fprintf(&b, "- Audit verify: ok=%v checked=%d broken_seq=%d", d.AuditOK, d.AuditChecked, d.AuditBrokenSeq)
	if d.AuditReason != "" {
		fmt.Fprintf(&b, " reason=%q", d.AuditReason)
	}
	fmt.Fprintf(&b, "\n\n")

	fmt.Fprintf(&b, "## Latency\n\n")
	fmt.Fprintf(&b, "| metric | count | p50 (ms) | p95 (ms) | p99 (ms) | max (ms) |\n")
	fmt.Fprintf(&b, "|---|---:|---:|---:|---:|---:|\n")
	for _, name := range []string{"create_ms", "ttft_ms", "turn_ms"} {
		st, ok := tr.Metrics[name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "| %s | %d | %.2f | %.2f | %.2f | %.2f |\n",
			name, st.Count, st.P50, st.P95, st.P99, st.Max)
	}

	fmt.Fprintf(&b, "\n## Resources\n\n")
	fmt.Fprintf(&b, "| metric | start | end | peak | delta | projected MiB/h |\n")
	fmt.Fprintf(&b, "|---|---:|---:|---:|---:|---:|\n")
	fmt.Fprintf(&b, "| RSS (MiB) | %.2f | %.2f | %.2f | %+.2f | %+.2f |\n",
		float64(s.RSSStart)/mib, float64(s.RSSEnd)/mib, float64(s.RSSPeak)/mib,
		float64(s.RSSGrowth)/mib, s.RSSMiBHr)
	fmt.Fprintf(&b, "| agent.db (MiB) | %.2f | %.2f | %.2f | %+.2f | - |\n",
		float64(s.DBStart)/mib, float64(s.DBEnd)/mib, float64(s.DBPeak)/mib, float64(s.DBGrowth)/mib)
	fmt.Fprintf(&b, "| agent.db-wal (MiB) | %.2f | %.2f | %.2f | %+.2f | - |\n",
		float64(s.WALStart)/mib, float64(s.WALEnd)/mib, float64(s.WALPeak)/mib, float64(s.WALGrowth)/mib)
	fmt.Fprintf(&b, "| total disk (MiB) | %.2f | %.2f | %.2f | %+.2f | %+.2f |\n",
		float64(s.DiskStart)/mib, float64(s.DiskEnd)/mib, float64(s.DiskPeak)/mib,
		float64(s.DiskGrowth)/mib, s.DiskMiBHr)
	fmt.Fprintf(&b, "| open fds (end) | - | %d | - | - | - |\n", s.OpenFDEnd)

	fmt.Fprintf(&b, "\n## Details\n\n")
	for _, name := range sortedKeys(tr.Details) {
		fmt.Fprintf(&b, "- `%s`: %.0f\n", name, tr.Details[name])
	}
	fmt.Fprintf(&b, "- thresholds: max_rss_growth_mb=%.1f (0=disabled), max_db_growth_mb=%.1f (0=disabled)\n",
		d.MaxRSSGrowthMB, d.MaxDBGrowthMB)
	if len(tr.ErrorSamples) > 0 {
		fmt.Fprintf(&b, "\n## Error samples\n\n")
		for _, sample := range tr.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", sample)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
