// Command soak is a self-contained endurance/soak harness for agent-runtime.
//
// It builds nothing itself: the caller passes -bin (the real agent-runtime
// binary). The harness starts a deterministic local OpenAI-compatible mock
// provider, starts `agent-runtime serve` on an ephemeral loopback port with a
// fresh SQLite data directory, and drives concurrent sessions/turns through the
// public HTTP API. Every turn exercises the streaming provider path, a
// write_file tool call, SQLite persistence and the audit chain.
//
// While the workload runs it periodically samples:
//   - runtime process RSS from /proc/<pid>/statm (Linux; other platforms report
//     RSS unsupported and skip RSS thresholds)
//   - SQLite database / WAL / SHM file sizes
//   - GET /v1/healthz latency/outcome
//
// At the end it verifies the audit hash chain, every session workspace tool
// output, and graceful shutdown on SIGTERM, then writes JSON + Markdown reports.
// The test is deliberately black-box: it only uses the public API and process
// signals, so it can run against any build or deployment binary.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	providerKey     = "soak-provider-key"
	soakModel       = "soak-model"
	toolFile        = "soak.txt"
	toolFileContent = "soak ok\n"
	reportSchema    = 1
	mebibyte        = 1024 * 1024
)

type options struct {
	bin             string
	duration        time.Duration
	turns           int
	turnsPerSession int
	workers         int
	delay           time.Duration
	tools           bool
	sampleInterval  time.Duration
	warmup          time.Duration
	turnTimeout     time.Duration
	maxRSSMB        int
	maxRSSGrowthMB  int
	maxWALMB        int
	shutdownTimeout time.Duration
	jsonOut         string
	mdOut           string
	keep            bool
}

func main() {
	var o options
	flag.StringVar(&o.bin, "bin", "", "path to the agent-runtime binary under test")
	flag.DurationVar(&o.duration, "duration", 20*time.Second, "soak duration (ignored after -turns completes)")
	flag.IntVar(&o.turns, "turns", 0, "stop after this many completed turns (0 = run for -duration)")
	flag.IntVar(&o.turnsPerSession, "turns-per-session", 10, "recycle/complete a session after this many turns")
	flag.IntVar(&o.workers, "workers", 2, "concurrent session workers")
	flag.DurationVar(&o.delay, "delay", 20*time.Millisecond, "mock provider delay before/between stream chunks")
	flag.BoolVar(&o.tools, "tools", true, "mock each turn with a write_file tool call before the final answer")
	flag.DurationVar(&o.sampleInterval, "sample-interval", 2*time.Second, "RSS/DB/WAL/health sampling interval")
	flag.DurationVar(&o.warmup, "warmup", 5*time.Second, "RSS growth baseline is taken after this warmup")
	flag.DurationVar(&o.turnTimeout, "turn-timeout", 30*time.Second, "timeout for one session/turn operation")
	flag.IntVar(&o.maxRSSMB, "max-rss-mb", 512, "fail if peak process RSS exceeds this many MiB (0 disables)")
	flag.IntVar(&o.maxRSSGrowthMB, "max-rss-growth-mb", 128, "fail if post-warmup RSS grows more than this many MiB (0 disables)")
	flag.IntVar(&o.maxWALMB, "max-wal-mb", 64, "fail if SQLite WAL exceeds this many MiB (0 disables)")
	flag.DurationVar(&o.shutdownTimeout, "shutdown-timeout", 10*time.Second, "graceful SIGTERM shutdown timeout")
	flag.StringVar(&o.jsonOut, "json-out", "", "write JSON report here")
	flag.StringVar(&o.mdOut, "md-out", "", "write Markdown report here")
	flag.BoolVar(&o.keep, "keep", false, "keep the temporary data/workspace directory")
	flag.Parse()

	if err := validateOptions(&o); err != nil {
		fmt.Fprintf(os.Stderr, "soak: %v\n", err)
		os.Exit(2)
	}

	rep := runSoak(o)
	if rep.FinishedAt == "" {
		rep.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if o.jsonOut != "" {
		if err := writeJSONReport(o.jsonOut, rep); err != nil {
			fmt.Fprintf(os.Stderr, "soak: write report: %v\n", err)
			os.Exit(1)
		}
	}
	if o.mdOut != "" {
		if err := writeMarkdownReport(o.mdOut, rep); err != nil {
			fmt.Fprintf(os.Stderr, "soak: write markdown: %v\n", err)
			os.Exit(1)
		}
	}
	printSummary(rep)
	if rep.Result != "pass" {
		os.Exit(1)
	}
}

func validateOptions(o *options) error {
	if o.bin == "" {
		return errors.New("-bin is required")
	}
	if o.duration <= 0 && o.turns <= 0 {
		return errors.New("-duration must be > 0 when -turns is 0")
	}
	if o.workers <= 0 {
		return errors.New("-workers must be > 0")
	}
	if o.turnsPerSession <= 0 {
		return errors.New("-turns-per-session must be > 0")
	}
	if o.sampleInterval <= 0 {
		return errors.New("-sample-interval must be > 0")
	}
	if o.turnTimeout <= 0 {
		return errors.New("-turn-timeout must be > 0")
	}
	if o.shutdownTimeout <= 0 {
		return errors.New("-shutdown-timeout must be > 0")
	}
	if o.delay < 0 || o.warmup < 0 {
		return errors.New("-delay and -warmup must be >= 0")
	}
	if o.maxRSSMB < 0 || o.maxRSSGrowthMB < 0 || o.maxWALMB < 0 {
		return errors.New("memory/WAL thresholds must be >= 0")
	}
	return nil
}

// ---- report schema ----

type Report struct {
	Schema       int            `json:"schema"`
	Tool         string         `json:"tool"`
	Result       string         `json:"result"`
	Error        string         `json:"error,omitempty"`
	StartedAt    string         `json:"started_at"`
	FinishedAt   string         `json:"finished_at"`
	LoadAvgStart []float64      `json:"load_avg_start,omitempty"`
	LoadAvgEnd   []float64      `json:"load_avg_end,omitempty"`
	Config       map[string]any `json:"config"`
	Summary      Summary        `json:"summary"`
	Thresholds   Thresholds     `json:"thresholds"`
	Checks       []Check        `json:"checks"`
	Samples      []Sample       `json:"samples"`
	Failures     []string       `json:"failures,omitempty"`
	FailureCount int64          `json:"failure_count"`
	WorkDir      string         `json:"work_dir,omitempty"`
}

type Summary struct {
	TargetTurns         int64   `json:"target_turns"`
	DurationMS          int64   `json:"duration_ms"`
	StartupMS           float64 `json:"startup_ms"`
	TurnsCompleted      int64   `json:"turns_completed"`
	SessionsCreated     int64   `json:"sessions_created"`
	SessionsCompleted   int64   `json:"sessions_completed"`
	WorkspacesVerified  int64   `json:"workspaces_verified"`
	ProviderRequests    int64   `json:"provider_requests"`
	TurnsPerSecond      float64 `json:"turns_per_second"`
	LatencyP50MS        float64 `json:"latency_p50_ms"`
	LatencyP95MS        float64 `json:"latency_p95_ms"`
	LatencyP99MS        float64 `json:"latency_p99_ms"`
	LatencyMaxMS        float64 `json:"latency_max_ms"`
	RSSSupported        bool    `json:"rss_supported"`
	RSSInitialBytes     uint64  `json:"rss_initial_bytes"`
	RSSBaselineBytes    uint64  `json:"rss_baseline_bytes"`
	RSSPeakBytes        uint64  `json:"rss_peak_bytes"`
	RSSFinalBytes       uint64  `json:"rss_final_bytes"`
	RSSGrowthBytes      uint64  `json:"rss_growth_bytes"`
	DBMaxBytes          uint64  `json:"db_max_bytes"`
	DBFinalBytes        uint64  `json:"db_final_bytes"`
	WALMaxBytes         uint64  `json:"wal_max_bytes"`
	WALFinalBytes       uint64  `json:"wal_final_bytes"`
	SHMMaxBytes         uint64  `json:"shm_max_bytes"`
	SHMFinalBytes       uint64  `json:"shm_final_bytes"`
	HealthChecks        int     `json:"health_checks"`
	HealthFailures      int     `json:"health_failures"`
	StandardEndpointsOK bool    `json:"standard_endpoints_ok"`
	StandardDetail      string  `json:"standard_detail,omitempty"`
	AuditVerifyOK       bool    `json:"audit_verify_ok"`
	AuditDetail         string  `json:"audit_detail,omitempty"`
	GracefulShutdown    bool    `json:"graceful_shutdown"`
	ShutdownMS          float64 `json:"shutdown_ms"`
	ShutdownError       string  `json:"shutdown_error,omitempty"`
}

type Thresholds struct {
	MaxRSSMB          int   `json:"max_rss_mb"`
	MaxRSSGrowthMB    int   `json:"max_rss_growth_mb"`
	MaxWALMB          int   `json:"max_wal_mb"`
	WarmupMS          int64 `json:"warmup_ms"`
	ShutdownTimeoutMS int64 `json:"shutdown_timeout_ms"`
}

type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type Sample struct {
	AtMS           int64  `json:"at_ms"`
	TurnsCompleted int64  `json:"turns_completed"`
	RSSBytes       uint64 `json:"rss_bytes"`
	DBBytes        uint64 `json:"db_bytes"`
	WALBytes       uint64 `json:"wal_bytes"`
	SHMBytes       uint64 `json:"shm_bytes"`
	HealthOK       bool   `json:"health_ok"`
}

// ---- harness ----

type failureLog struct {
	mu    sync.Mutex
	count atomic.Int64
	items []string
}

func (f *failureLog) add(stop func(), format string, args ...any) {
	f.count.Add(1)
	f.mu.Lock()
	if len(f.items) < 20 {
		f.items = append(f.items, fmt.Sprintf(format, args...))
	}
	f.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (f *failureLog) snapshot() (int64, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.items...)
	return f.count.Load(), out
}

type workerResult struct {
	completed         int64
	sessionsCreated   int64
	sessionsCompleted int64
	workspacesOK      int64
	latencies         []time.Duration
}

func runSoak(o options) *Report {
	rep := &Report{
		Schema:     reportSchema,
		Tool:       "bench/soak",
		Result:     "fail",
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		Config:     configMap(o),
		Thresholds: thresholdsOf(o),
	}
	if la, ok := hostLoadAvg(); ok {
		rep.LoadAvgStart = la[:]
	}
	root, err := os.MkdirTemp("", "ar-soak-*")
	if err != nil {
		rep.Error = fmt.Sprintf("create work dir: %v", err)
		rep.Checks = []Check{{Name: "startup", OK: false, Detail: rep.Error}}
		rep.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		return rep
	}
	if o.keep {
		rep.WorkDir = root
	} else {
		defer os.RemoveAll(root)
	}

	mock := newSoakMock(o.delay, o.tools)
	mockSrv := httptest.NewServer(mock)
	defer mockSrv.Close()

	started := time.Now()
	agent, err := startAgent(o, root, mockSrv.URL)
	if err != nil {
		rep.Error = err.Error()
		rep.Checks = []Check{{Name: "startup", OK: false, Detail: rep.Error}}
		rep.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		return rep
	}
	rep.Summary.StartupMS = ms(time.Since(started))

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopAll := func() { stopOnce.Do(func() { close(stopCh) }) }
	timer := time.AfterFunc(o.duration, stopAll)

	var issued, completed, sessionsCreated, sessionsCompleted, workspacesVerified atomic.Int64
	var failures failureLog

	samples := make([]Sample, 0, 64)
	takeSample := func() Sample {
		s := Sample{
			AtMS:           time.Since(started).Milliseconds(),
			TurnsCompleted: completed.Load(),
		}
		if rss, err := readProcessRSS(agent.cmd.Process.Pid); err == nil {
			s.RSSBytes = rss
		}
		s.DBBytes = fileSize(filepath.Join(root, "data", "agent.db"))
		s.WALBytes = fileSize(filepath.Join(root, "data", "agent.db-wal"))
		s.SHMBytes = fileSize(filepath.Join(root, "data", "agent.db-shm"))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		s.HealthOK = agent.env.health(ctx) == nil
		cancel()
		return s
	}

	samples = append(samples, takeSample())
	start := time.Now()
	samplerStop := make(chan struct{})
	samplerDone := make(chan struct{})
	progressEvery := o.duration / 10
	if progressEvery < o.sampleInterval {
		progressEvery = o.sampleInterval
	}
	if progressEvery < time.Second {
		progressEvery = time.Second
	}
	go func() {
		defer close(samplerDone)
		ticker := time.NewTicker(o.sampleInterval)
		defer ticker.Stop()
		lastPrint := time.Now()
		for {
			select {
			case <-samplerStop:
				return
			case now := <-ticker.C:
				s := takeSample()
				samples = append(samples, s)
				if now.Sub(lastPrint) >= progressEvery {
					lastPrint = now
					fmt.Printf("soak: t=%s turns=%d rss=%s db=%s wal=%s health=%v\n",
						time.Since(start).Round(time.Second), s.TurnsCompleted,
						formatBytes(s.RSSBytes), formatBytes(s.DBBytes),
						formatBytes(s.WALBytes), s.HealthOK)
				}
			}
		}
	}()

	results := make(chan workerResult, o.workers)
	var wg sync.WaitGroup
	for i := 0; i < o.workers; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			results <- runWorker(worker, o, agent.env, &issued, &completed,
				&sessionsCreated, &sessionsCompleted, &workspacesVerified,
				stopCh, &failures, stopAll)
		}(i)
	}
	wg.Wait()
	timer.Stop()
	stopAll()
	close(samplerStop)
	<-samplerDone
	elapsed := time.Since(start)
	samples = append(samples, takeSample())

	// Final consistency checks must happen before SIGTERM stops the server.
	auditOK, auditDetail := verifyAudit(agent.env)
	standardOK, standardDetail := verifyStandardEndpoints(agent.env)

	shutdownStart := time.Now()
	shutdownErr := agent.stop(o.shutdownTimeout)
	shutdownDur := time.Since(shutdownStart)

	var allLatencies []time.Duration
	for i := 0; i < o.workers; i++ {
		wr := <-results
		allLatencies = append(allLatencies, wr.latencies...)
	}
	failCount, failItems := failures.snapshot()

	sum := &rep.Summary
	sum.TargetTurns = int64(o.turns)
	sum.DurationMS = elapsed.Milliseconds()
	sum.TurnsCompleted = completed.Load()
	sum.SessionsCreated = sessionsCreated.Load()
	sum.SessionsCompleted = sessionsCompleted.Load()
	sum.WorkspacesVerified = workspacesVerified.Load()
	sum.ProviderRequests = mock.requests.Load()
	if elapsed > 0 {
		sum.TurnsPerSecond = float64(sum.TurnsCompleted) / elapsed.Seconds()
	}
	fillLatencies(sum, allLatencies)
	fillResourceSummary(sum, samples, o.warmup)
	sum.HealthChecks = len(samples)
	for _, s := range samples {
		if !s.HealthOK {
			sum.HealthFailures++
		}
	}
	sum.StandardEndpointsOK = standardOK
	sum.StandardDetail = standardDetail
	sum.AuditVerifyOK = auditOK
	sum.AuditDetail = auditDetail
	sum.GracefulShutdown = shutdownErr == nil
	sum.ShutdownMS = ms(shutdownDur)
	if shutdownErr != nil {
		sum.ShutdownError = shutdownErr.Error()
	}
	rep.FailureCount = failCount
	rep.Failures = failItems
	rep.Samples = samples
	rep.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if la, ok := hostLoadAvg(); ok {
		rep.LoadAvgEnd = la[:]
	}

	evaluate(rep)
	return rep
}

func configMap(o options) map[string]any {
	return map[string]any{
		"binary":            o.bin,
		"duration":          o.duration.String(),
		"turns":             o.turns,
		"turns_per_session": o.turnsPerSession,
		"workers":           o.workers,
		"delay":             o.delay.String(),
		"tools":             o.tools,
		"sample_interval":   o.sampleInterval.String(),
		"warmup":            o.warmup.String(),
		"turn_timeout":      o.turnTimeout.String(),
		"shutdown_timeout":  o.shutdownTimeout.String(),
	}
}

func thresholdsOf(o options) Thresholds {
	return Thresholds{
		MaxRSSMB:          o.maxRSSMB,
		MaxRSSGrowthMB:    o.maxRSSGrowthMB,
		MaxWALMB:          o.maxWALMB,
		WarmupMS:          o.warmup.Milliseconds(),
		ShutdownTimeoutMS: o.shutdownTimeout.Milliseconds(),
	}
}

func fillLatencies(sum *Summary, latencies []time.Duration) {
	if len(latencies) == 0 {
		return
	}
	vals := make([]float64, len(latencies))
	for i, d := range latencies {
		vals[i] = ms(d)
	}
	sort.Float64s(vals)
	sum.LatencyP50MS = percentile(vals, 50)
	sum.LatencyP95MS = percentile(vals, 95)
	sum.LatencyP99MS = percentile(vals, 99)
	sum.LatencyMaxMS = vals[len(vals)-1]
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func fillResourceSummary(sum *Summary, samples []Sample, warmup time.Duration) {
	if len(samples) == 0 {
		return
	}
	warmupMS := warmup.Milliseconds()
	first := samples[0]
	last := samples[len(samples)-1]
	sum.RSSInitialBytes = first.RSSBytes
	sum.RSSBaselineBytes = first.RSSBytes
	sum.RSSFinalBytes = last.RSSBytes
	sum.RSSPeakBytes = first.RSSBytes
	sum.DBFinalBytes = last.DBBytes
	sum.WALFinalBytes = last.WALBytes
	sum.SHMFinalBytes = last.SHMBytes
	baselineSet := false
	post := make([]uint64, 0, len(samples))
	for _, s := range samples {
		if s.RSSBytes > 0 {
			sum.RSSSupported = true
		}
		if s.RSSBytes > sum.RSSPeakBytes {
			sum.RSSPeakBytes = s.RSSBytes
		}
		if s.DBBytes > sum.DBMaxBytes {
			sum.DBMaxBytes = s.DBBytes
		}
		if s.WALBytes > sum.WALMaxBytes {
			sum.WALMaxBytes = s.WALBytes
		}
		if s.SHMBytes > sum.SHMMaxBytes {
			sum.SHMMaxBytes = s.SHMBytes
		}
		if !baselineSet && s.AtMS >= warmupMS {
			sum.RSSBaselineBytes = s.RSSBytes
			baselineSet = true
		}
		if s.AtMS >= warmupMS {
			post = append(post, s.RSSBytes)
		}
	}
	if !baselineSet || len(post) == 0 {
		// Short runs may finish before warmup; compare against the initial
		// sample instead of silently skipping the memory check.
		sum.RSSBaselineBytes = first.RSSBytes
		post = post[:0]
		for _, s := range samples {
			post = append(post, s.RSSBytes)
		}
	}
	var postPeak uint64
	for _, v := range post {
		if v > postPeak {
			postPeak = v
		}
	}
	if postPeak > sum.RSSBaselineBytes {
		sum.RSSGrowthBytes = postPeak - sum.RSSBaselineBytes
	}
}

// evaluate turns the collected summary into pass/fail checks. It is pure so
// unit tests can exercise each threshold boundary without starting a server.
func evaluate(rep *Report) {
	s := &rep.Summary
	th := &rep.Thresholds
	checks := make([]Check, 0, 10)
	add := func(name string, ok bool, detail string) {
		checks = append(checks, Check{Name: name, OK: ok, Detail: detail})
	}

	add("startup", true, fmt.Sprintf("server ready in %.1fms", s.StartupMS))

	turnTarget := int64(1)
	if s.TargetTurns > 0 {
		turnTarget = s.TargetTurns
	}
	add("turns", s.TurnsCompleted >= turnTarget,
		fmt.Sprintf("completed=%d target=%d rate=%.1f/s", s.TurnsCompleted, turnTarget, s.TurnsPerSecond))
	add("failures", rep.FailureCount == 0,
		fmt.Sprintf("failures=%d", rep.FailureCount))
	add("sessions", s.SessionsCreated > 0 && s.SessionsCompleted == s.SessionsCreated,
		fmt.Sprintf("completed=%d created=%d", s.SessionsCompleted, s.SessionsCreated))
	toolsEnabled, _ := rep.Config["tools"].(bool)
	if toolsEnabled {
		add("workspace_tools", s.SessionsCreated > 0 && s.WorkspacesVerified == s.SessionsCreated,
			fmt.Sprintf("verified=%d sessions=%d", s.WorkspacesVerified, s.SessionsCreated))
	}
	add("health", s.HealthChecks > 0 && s.HealthFailures == 0,
		fmt.Sprintf("checks=%d failures=%d", s.HealthChecks, s.HealthFailures))
	add("standard_endpoints", s.StandardEndpointsOK, s.StandardDetail)
	add("audit_verify", s.AuditVerifyOK, s.AuditDetail)
	if s.RSSSupported && th.MaxRSSMB > 0 {
		limit := uint64(th.MaxRSSMB) * mebibyte
		add("rss_peak", s.RSSPeakBytes <= limit,
			fmt.Sprintf("peak=%s limit=%s", formatBytes(s.RSSPeakBytes), formatBytes(limit)))
	}
	if s.RSSSupported && th.MaxRSSGrowthMB > 0 {
		limit := uint64(th.MaxRSSGrowthMB) * mebibyte
		add("rss_growth", s.RSSGrowthBytes <= limit,
			fmt.Sprintf("baseline=%s peak=%s growth=%s limit=%s",
				formatBytes(s.RSSBaselineBytes), formatBytes(s.RSSPeakBytes),
				formatBytes(s.RSSGrowthBytes), formatBytes(limit)))
	}
	if th.MaxWALMB > 0 {
		limit := uint64(th.MaxWALMB) * mebibyte
		add("wal_size", s.WALMaxBytes <= limit,
			fmt.Sprintf("max=%s limit=%s", formatBytes(s.WALMaxBytes), formatBytes(limit)))
	}
	add("graceful_shutdown", s.GracefulShutdown,
		fmt.Sprintf("duration=%.1fms error=%q", s.ShutdownMS, s.ShutdownError))

	pass := rep.Error == ""
	for _, c := range checks {
		if !c.OK {
			pass = false
		}
	}
	rep.Checks = checks
	if pass {
		rep.Result = "pass"
	} else {
		rep.Result = "fail"
	}
}

// ---- workload ----

func runWorker(worker int, o options, env *soakEnv, issued, completed,
	sessionsCreated, sessionsCompleted, workspacesVerified *atomic.Int64,
	stopCh <-chan struct{}, failures *failureLog, stopAll func()) workerResult {
	var out workerResult
	var sessionID, workspace string
	turnsInSession := 0
	var localTurn int

	stopped := func() bool {
		select {
		case <-stopCh:
			return true
		default:
			return false
		}
	}
	fail := func(format string, args ...any) {
		failures.add(stopAll, "worker %d: "+format, append([]any{worker}, args...)...)
	}
	verifyWorkspace := func() bool {
		if !o.tools || workspace == "" {
			return true
		}
		data, err := os.ReadFile(filepath.Join(workspace, toolFile))
		if err != nil {
			fail("workspace %s: %v", workspace, err)
			return false
		}
		if string(data) != toolFileContent {
			fail("workspace %s: %s content = %q, want %q",
				workspace, toolFile, string(data), toolFileContent)
			return false
		}
		workspacesVerified.Add(1)
		out.workspacesOK++
		return true
	}
	finalizeSession := func() bool {
		if sessionID == "" {
			return true
		}
		if !verifyWorkspace() {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), o.turnTimeout)
		err := env.completeSession(ctx, sessionID)
		cancel()
		if err != nil {
			fail("complete session %s: %v", sessionID, err)
			return false
		}
		sessionsCompleted.Add(1)
		out.sessionsCompleted++
		sessionID = ""
		return true
	}

	for {
		if stopped() {
			break
		}
		if o.turns > 0 {
			ticket := issued.Add(1)
			if ticket > int64(o.turns) {
				break
			}
		}
		if sessionID == "" || turnsInSession >= o.turnsPerSession {
			if sessionID != "" && !finalizeSession() {
				break
			}
			workspace = filepath.Join(env.workspaceRoot,
				fmt.Sprintf("w%d-s%d", worker, out.sessionsCreated))
			if err := os.MkdirAll(workspace, 0o755); err != nil {
				fail("mkdir workspace: %v", err)
				break
			}
			ctx, cancel := context.WithTimeout(context.Background(), o.turnTimeout)
			id, err := env.createSession(ctx, fmt.Sprintf("soak w%d s%d", worker, out.sessionsCreated), workspace)
			cancel()
			if err != nil {
				fail("create session: %v", err)
				break
			}
			sessionID = id
			sessionsCreated.Add(1)
			out.sessionsCreated++
			turnsInSession = 0
		}

		localTurn++
		begin := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), o.turnTimeout)
		turnID, err := env.submitTurn(ctx, sessionID, fmt.Sprintf("soak worker %d turn %d", worker, localTurn))
		cancel()
		if err != nil {
			fail("submit turn: %v", err)
			break
		}
		status, err := env.waitTurn(sessionID, turnID, o.turnTimeout)
		if err != nil {
			fail("wait turn %s: %v", turnID, err)
			break
		}
		if status != "completed" {
			fail("turn %s status = %q, want completed", turnID, status)
			break
		}
		latency := time.Since(begin)
		out.latencies = append(out.latencies, latency)
		completed.Add(1)
		out.completed++
		turnsInSession++
	}
	if failures.count.Load() == 0 {
		// Time/target deadline: still verify and complete the last active
		// session so every created session has a terminal lifecycle.
		_ = finalizeSession()
	}
	return out
}

// ---- deterministic mock provider ----

type soakMock struct {
	delay     time.Duration
	tools     bool
	requests  atomic.Int64
	toolCalls atomic.Int64
}

func newSoakMock(delay time.Duration, tools bool) *soakMock {
	return &soakMock{delay: delay, tools: tools}
}

type mockChatRequest struct {
	Stream   bool `json:"stream"`
	Messages []struct {
		Role string `json:"role"`
	} `json:"messages"`
}

func (m *soakMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	m.requests.Add(1)
	var req mockChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":{"message":"invalid JSON request"}}`, http.StatusBadRequest)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !sleepCtx(r.Context(), m.delay) {
		return
	}
	emit := func(choice map[string]any) bool {
		return sseChunk(w, fl, map[string]any{
			"id":      "chatcmpl-soak",
			"object":  "chat.completion.chunk",
			"model":   soakModel,
			"choices": []any{choice},
		})
	}
	if !emit(map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}}) {
		return
	}
	toolCount := 0
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			break
		}
		if req.Messages[i].Role == "tool" {
			toolCount++
		}
	}
	if m.tools && toolCount == 0 {
		callID := fmt.Sprintf("call_soak_%d", m.toolCalls.Add(1))
		args, _ := json.Marshal(map[string]string{"path": toolFile, "content": toolFileContent})
		arg := string(args)
		half := len(arg) / 2
		if !emit(map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"id": callID, "type": "function",
				"function": map[string]any{"name": "write_file", "arguments": arg[:half]},
			}},
		}}) {
			return
		}
		if !sleepCtx(r.Context(), m.delay) {
			return
		}
		if !emit(map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"id": "", "type": "function",
				"function": map[string]any{"name": "", "arguments": arg[half:]},
			}},
		}}) {
			return
		}
		if !emit(map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}) {
			return
		}
	} else {
		for _, part := range []string{"soak ", "ok"} {
			if !sleepCtx(r.Context(), m.delay) {
				return
			}
			if !emit(map[string]any{"index": 0, "delta": map[string]any{"content": part}}) {
				return
			}
		}
		if !emit(map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}) {
			return
		}
		if !sseChunk(w, fl, map[string]any{
			"id":      "chatcmpl-soak",
			"object":  "chat.completion.chunk",
			"model":   soakModel,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens": 16, "completion_tokens": 2, "total_tokens": 18,
			},
		}) {
			return
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	fl.Flush()
}

func sseChunk(w io.Writer, fl http.Flusher, v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
		return false
	}
	fl.Flush()
	return true
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ---- agent process ----

type soakEnv struct {
	baseURL       string
	token         string
	workspaceRoot string
	client        *http.Client
}

type agentProcess struct {
	cmd    *exec.Cmd
	env    *soakEnv
	root   string
	waitCh chan error
	diag   *lineBuffer
}

func startAgent(o options, root, mockURL string) (*agentProcess, error) {
	dataDir := filepath.Join(root, "data")
	workspaceRoot := filepath.Join(root, "workspaces")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workspaceRoot, 0o755); err != nil {
		return nil, err
	}
	cfg := buildConfig(o, root, mockURL)
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		return nil, err
	}

	cmd := exec.Command(o.bin, "serve", "--config", cfgPath)
	cmd.Env = append(os.Environ(), "SOAK_PROVIDER_KEY="+providerKey)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", o.bin, err)
	}

	diag := newLineBuffer(80)
	addrCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 4096), 1<<20)
		sent := false
		for sc.Scan() {
			line := sc.Text()
			diag.add(line)
			if !sent && strings.Contains(line, "listening on ") {
				if addr := parseListenAddr(line); addr != "" {
					addrCh <- addr
					sent = true
				}
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-waitCh:
		return nil, fmt.Errorf("server exited before listening (%v)\n%s", err, diag.String())
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, fmt.Errorf("timeout waiting for server to listen\n%s", diag.String())
	}

	token, err := readToken(dataDir)
	if err != nil {
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, err
	}
	transport := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        o.workers*4 + 16,
		MaxIdleConnsPerHost: o.workers*4 + 16,
		MaxConnsPerHost:     0,
		IdleConnTimeout:     90 * time.Second,
	}
	env := &soakEnv{
		baseURL:       "http://" + addr,
		token:         token,
		workspaceRoot: workspaceRoot,
		client:        &http.Client{Transport: transport},
	}
	proc := &agentProcess{cmd: cmd, env: env, root: root, waitCh: waitCh, diag: diag}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := proc.waitHealthy(ctx); err != nil {
		_ = proc.stop(5 * time.Second)
		return nil, fmt.Errorf("health check: %w\n%s", err, diag.String())
	}
	return proc, nil
}

func buildConfig(o options, root, mockURL string) map[string]any {
	maxSessions := o.workers * 2
	if maxSessions < 8 {
		maxSessions = 8
	}
	return map[string]any{
		"listen":         "127.0.0.1:0",
		"data_dir":       filepath.Join(root, "data"),
		"workspace_root": filepath.Join(root, "workspaces"),
		"provider": map[string]any{
			"type":        "openai",
			"base_url":    mockURL + "/v1",
			"model":       soakModel,
			"api_key":     map[string]any{"source": "env", "env": "SOAK_PROVIDER_KEY"},
			"timeout":     "30s",
			"max_retries": 0,
		},
		"sandbox": map[string]any{"enabled": false},
		"limits": map[string]any{
			"max_turns_per_session":              1000000,
			"max_context_bytes":                  1 << 20,
			"max_tool_result_bytes":              64 << 10,
			"max_request_body_bytes":             1 << 20,
			"max_concurrent_sessions":            maxSessions,
			"max_concurrent_sessions_per_client": 0,
			"max_concurrent_requests_per_client": 0,
		},
	}
}

func parseListenAddr(line string) string {
	const marker = "listening on "
	i := strings.Index(line, marker)
	if i < 0 {
		return ""
	}
	rest := line[i+len(marker):]
	if j := strings.IndexByte(rest, ';'); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}

func readToken(dataDir string) (string, error) {
	path := filepath.Join(dataDir, "api-token")
	var last error
	for i := 0; i < 100; i++ {
		b, err := os.ReadFile(path)
		if err == nil {
			tok := strings.TrimSpace(string(b))
			if tok != "" {
				return tok, nil
			}
			last = errors.New("api-token is empty")
		} else {
			last = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return "", fmt.Errorf("read %s: %w", path, last)
}

func (p *agentProcess) waitHealthy(ctx context.Context) error {
	var last error
	for {
		if err := p.env.health(ctx); err == nil {
			return nil
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (p *agentProcess) stop(timeout time.Duration) error {
	start := time.Now()
	var sigErr error
	if p.cmd.Process != nil {
		sigErr = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	var waitErr error
	select {
	case waitErr = <-p.waitCh:
	case <-time.After(timeout):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		waitErr = <-p.waitCh
		if p.env != nil && p.env.client != nil {
			if tr, ok := p.env.client.Transport.(*http.Transport); ok {
				tr.CloseIdleConnections()
			}
		}
		return fmt.Errorf("graceful shutdown timed out after %s and was killed (wait: %v)",
			timeout, waitErr)
	}
	if p.env != nil && p.env.client != nil {
		if tr, ok := p.env.client.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
	if sigErr != nil {
		return fmt.Errorf("SIGTERM after %s: %w", time.Since(start), sigErr)
	}
	if waitErr != nil {
		return fmt.Errorf("serve exited with error after %s: %w\n%s",
			time.Since(start), waitErr, p.diag.String())
	}
	return nil
}

// ---- HTTP helpers ----

func (e *soakEnv) health(ctx context.Context) error {
	status, body, err := e.request(ctx, http.MethodGet, "/v1/healthz", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("healthz: status %d: %s", status, truncate(string(body), 200))
	}
	return nil
}

func (e *soakEnv) createSession(ctx context.Context, title, workspace string) (string, error) {
	status, body, err := e.request(ctx, http.MethodPost, "/v1/sessions", map[string]any{
		"title":     title,
		"provider":  "openai",
		"model":     soakModel,
		"workspace": workspace,
	})
	if err != nil {
		return "", err
	}
	if status != http.StatusCreated {
		return "", fmt.Errorf("status %d: %s", status, truncate(string(body), 300))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("decode create response: %v: %s", err, truncate(string(body), 300))
	}
	return out.ID, nil
}

func (e *soakEnv) submitTurn(ctx context.Context, sessionID, input string) (string, error) {
	status, body, err := e.request(ctx, http.MethodPost,
		"/v1/sessions/"+sessionID+"/turns", map[string]any{"input": input})
	if err != nil {
		return "", err
	}
	if status != http.StatusAccepted {
		return "", fmt.Errorf("status %d: %s", status, truncate(string(body), 300))
	}
	var out struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.TurnID == "" {
		return "", fmt.Errorf("decode submit response: %v: %s", err, truncate(string(body), 300))
	}
	return out.TurnID, nil
}

func (e *soakEnv) waitTurn(sessionID, turnID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	lastStatus := ""
	for {
		if time.Now().After(deadline) {
			return lastStatus, fmt.Errorf("timeout after %s (last status %q)", timeout, lastStatus)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		status, body, err := e.request(ctx, http.MethodGet,
			"/v1/sessions/"+sessionID+"/turns?limit=100", nil)
		cancel()
		if err != nil {
			return lastStatus, err
		}
		if status != http.StatusOK {
			return lastStatus, fmt.Errorf("list turns: status %d: %s", status, truncate(string(body), 300))
		}
		var out struct {
			Turns []struct {
				ID        string `json:"id"`
				Status    string `json:"status"`
				ErrorCode string `json:"error_code"`
			} `json:"turns"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return lastStatus, fmt.Errorf("decode turns: %w", err)
		}
		for _, t := range out.Turns {
			if t.ID != turnID {
				continue
			}
			lastStatus = t.Status
			switch t.Status {
			case "completed":
				return "completed", nil
			case "failed", "cancelled", "interrupted":
				return t.Status, fmt.Errorf("turn ended as %s (error_code=%s)", t.Status, t.ErrorCode)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *soakEnv) completeSession(ctx context.Context, sessionID string) error {
	status, body, err := e.request(ctx, http.MethodPost,
		"/v1/sessions/"+sessionID+"/complete", nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("status %d: %s", status, truncate(string(body), 300))
	}
	return nil
}

func (e *soakEnv) request(ctx context.Context, method, path string, payload any) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func (e *soakEnv) publicRequest(ctx context.Context, method, path string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	// Deliberately no Authorization header: I2 public endpoints must not need it.
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, data, nil
}

// verifyStandardEndpoints checks the public I2 endpoints once at the end of a
// soak run without a bearer token: liveness, version discovery, metrics JSON
// summary, trace tail NDJSON validity, hardened headers and 405 semantics.
func verifyStandardEndpoints(env *soakEnv) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	checkHeaders := func(label string, hdr http.Header) string {
		if got := hdr.Get("Cache-Control"); got != "no-store" {
			return fmt.Sprintf("%s: Cache-Control = %q, want no-store", label, got)
		}
		if got := hdr.Get("X-Content-Type-Options"); got != "nosniff" {
			return fmt.Sprintf("%s: X-Content-Type-Options = %q, want nosniff", label, got)
		}
		return ""
	}

	status, hdr, body, err := env.publicRequest(ctx, http.MethodGet, "/healthz")
	if err != nil {
		return false, "GET /healthz: " + err.Error()
	}
	if status != http.StatusOK {
		return false, fmt.Sprintf("GET /healthz: status %d: %s", status, truncate(string(body), 200))
	}
	if detail := checkHeaders("GET /healthz", hdr); detail != "" {
		return false, detail
	}
	var health map[string]any
	if err := json.Unmarshal(body, &health); err != nil {
		return false, fmt.Sprintf("GET /healthz: decode: %v", err)
	}
	if len(health) != 4 || health["ok"] != true || health["status"] != "ok" {
		return false, fmt.Sprintf("GET /healthz: unexpected body %s", truncate(string(body), 200))
	}
	if up, ok := health["uptime"].(float64); !ok || up < 0 {
		return false, fmt.Sprintf("GET /healthz: uptime = %#v", health["uptime"])
	}

	status, hdr, body, err = env.publicRequest(ctx, http.MethodGet, "/version")
	if err != nil {
		return false, "GET /version: " + err.Error()
	}
	if status != http.StatusOK || health["version"] == nil {
		return false, fmt.Sprintf("GET /version: status %d: %s", status, truncate(string(body), 200))
	}
	if detail := checkHeaders("GET /version", hdr); detail != "" {
		return false, detail
	}
	var ver struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &ver); err != nil || ver.Version == "" {
		return false, fmt.Sprintf("GET /version: invalid body %s", truncate(string(body), 200))
	}
	if ver.Version != health["version"] {
		return false, fmt.Sprintf("GET /version = %q, /healthz version = %v", ver.Version, health["version"])
	}

	status, hdr, body, err = env.publicRequest(ctx, http.MethodGet, "/metrics?format=json")
	if err != nil {
		return false, "GET /metrics?format=json: " + err.Error()
	}
	if status != http.StatusOK {
		return false, fmt.Sprintf("GET /metrics?format=json: status %d: %s", status, truncate(string(body), 200))
	}
	if detail := checkHeaders("GET /metrics?format=json", hdr); detail != "" {
		return false, detail
	}
	var summary map[string]any
	if err := json.Unmarshal(body, &summary); err != nil {
		return false, fmt.Sprintf("GET /metrics?format=json: decode: %v", err)
	}
	for _, field := range []string{"ok", "status", "uptime", "version", "requests_total", "errors_total", "latency_ms_p99"} {
		if _, present := summary[field]; !present {
			return false, fmt.Sprintf("GET /metrics?format=json: missing %s", field)
		}
	}
	if reqs, ok := summary["requests_total"].(float64); !ok || reqs < 1 {
		return false, fmt.Sprintf("GET /metrics?format=json: requests_total = %#v", summary["requests_total"])
	}

	status, hdr, body, err = env.publicRequest(ctx, http.MethodGet, "/api/trace/tail?lines=5")
	if err != nil {
		return false, "GET /api/trace/tail: " + err.Error()
	}
	if status != http.StatusOK {
		return false, fmt.Sprintf("GET /api/trace/tail: status %d: %s", status, truncate(string(body), 200))
	}
	if detail := checkHeaders("GET /api/trace/tail", hdr); detail != "" {
		return false, detail
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		return false, fmt.Sprintf("GET /api/trace/tail: Content-Type = %q", ct)
	}
	if len(body) > 0 {
		if body[len(body)-1] != '\n' {
			return false, "GET /api/trace/tail: response does not end with newline"
		}
		lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
		if len(lines) > 5 {
			return false, fmt.Sprintf("GET /api/trace/tail: %d lines, want <= 5", len(lines))
		}
		for i, line := range lines {
			if !json.Valid([]byte(line)) {
				return false, fmt.Sprintf("GET /api/trace/tail: line %d is not valid JSON", i+1)
			}
		}
	}

	for _, path := range []string{"/healthz", "/version", "/api/trace/tail", "/metrics"} {
		status, hdr, body, err := env.publicRequest(ctx, http.MethodPost, path)
		if err != nil {
			return false, fmt.Sprintf("POST %s: %v", path, err)
		}
		if status != http.StatusMethodNotAllowed {
			return false, fmt.Sprintf("POST %s: status %d, want 405", path, status)
		}
		if detail := checkHeaders("POST "+path, hdr); detail != "" {
			return false, detail
		}
		if got := hdr.Get("Allow"); got != "GET" {
			return false, fmt.Sprintf("POST %s: Allow = %q, want GET", path, got)
		}
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil || env.Error.Code != "method_not_allowed" {
			return false, fmt.Sprintf("POST %s: error.code = %q, want method_not_allowed", path, env.Error.Code)
		}
	}
	return true, "GET /healthz, /version, /metrics?format=json, /api/trace/tail + hardening/405 ok"
}

func verifyAudit(env *soakEnv) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status, body, err := env.request(ctx, http.MethodGet, "/v1/audit/verify", nil)
	if err != nil {
		return false, err.Error()
	}
	if status != http.StatusOK {
		return false, fmt.Sprintf("status %d: %s", status, truncate(string(body), 300))
	}
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false, fmt.Sprintf("decode: %v: %s", err, truncate(string(body), 300))
	}
	if !out.OK {
		return false, fmt.Sprintf("ok=false error=%q body=%s", out.Error, truncate(string(body), 300))
	}
	return true, "GET /v1/audit/verify ok=true"
}

// ---- sampling helpers ----

func readProcessRSS(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0, err
	}
	return parseStatmRSS(data, uint64(os.Getpagesize()))
}

// parseStatmRSS extracts the resident-set field (field #2) from /proc/<pid>/statm.
func parseStatmRSS(data []byte, pageSize uint64) (uint64, error) {
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, fmt.Errorf("statm has %d fields, want >= 2", len(fields))
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse resident pages %q: %w", fields[1], err)
	}
	return pages * pageSize, nil
}

func fileSize(path string) uint64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if info.Size() < 0 {
		return 0
	}
	return uint64(info.Size())
}

func ms(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func formatBytes(v uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
	)
	switch {
	case v >= mib:
		return fmt.Sprintf("%.1fMiB", float64(v)/float64(mib))
	case v >= kib:
		return fmt.Sprintf("%.1fKiB", float64(v)/float64(kib))
	default:
		return fmt.Sprintf("%dB", v)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ---- output ----

func writeJSONReport(path string, rep *Report) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

func writeMarkdownReport(path string, rep *Report) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	body := renderMarkdown(rep)
	return os.WriteFile(path, []byte(body), 0o644)
}

func renderMarkdown(rep *Report) string {
	s := rep.Summary
	th := rep.Thresholds
	var b strings.Builder
	fmt.Fprintf(&b, "# agent-runtime soak report\n\n")
	fmt.Fprintf(&b, "- result: **%s**\n", strings.ToUpper(rep.Result))
	if rep.Error != "" {
		fmt.Fprintf(&b, "- error: `%s`\n", rep.Error)
	}
	fmt.Fprintf(&b, "- started: `%s`\n", rep.StartedAt)
	fmt.Fprintf(&b, "- finished: `%s`\n", rep.FinishedAt)
	if len(rep.LoadAvgStart) == 3 {
		fmt.Fprintf(&b, "- load avg start / end: `%.2f/%.2f/%.2f` / ", rep.LoadAvgStart[0], rep.LoadAvgStart[1], rep.LoadAvgStart[2])
		if len(rep.LoadAvgEnd) == 3 {
			fmt.Fprintf(&b, "`%.2f/%.2f/%.2f`\n", rep.LoadAvgEnd[0], rep.LoadAvgEnd[1], rep.LoadAvgEnd[2])
		} else {
			fmt.Fprintf(&b, "n/a\n")
		}
	}
	fmt.Fprintf(&b, "- duration: `%d ms` (startup `%.1f ms`)\n", s.DurationMS, s.StartupMS)
	fmt.Fprintf(&b, "- target turns: `%d` (0 = duration)\n", s.TargetTurns)
	fmt.Fprintf(&b, "\n## Workload\n\n")
	fmt.Fprintf(&b, "| metric | value |\n|---|---|\n")
	fmt.Fprintf(&b, "| turns completed | %d |\n", s.TurnsCompleted)
	fmt.Fprintf(&b, "| throughput | %.1f turns/s |\n", s.TurnsPerSecond)
	fmt.Fprintf(&b, "| turn latency P50 / P95 / P99 / max | %.1f / %.1f / %.1f / %.1f ms |\n",
		s.LatencyP50MS, s.LatencyP95MS, s.LatencyP99MS, s.LatencyMaxMS)
	fmt.Fprintf(&b, "| sessions created / completed | %d / %d |\n", s.SessionsCreated, s.SessionsCompleted)
	fmt.Fprintf(&b, "| tool workspaces verified | %d |\n", s.WorkspacesVerified)
	fmt.Fprintf(&b, "| provider requests | %d |\n", s.ProviderRequests)
	fmt.Fprintf(&b, "| health samples / failures | %d / %d |\n", s.HealthChecks, s.HealthFailures)
	fmt.Fprintf(&b, "| I2 standard endpoints | %t (%s) |\n", s.StandardEndpointsOK, s.StandardDetail)
	fmt.Fprintf(&b, "| audit verify | %t (%s) |\n", s.AuditVerifyOK, s.AuditDetail)
	fmt.Fprintf(&b, "| graceful shutdown | %t (%.1f ms, error=%q) |\n",
		s.GracefulShutdown, s.ShutdownMS, s.ShutdownError)
	fmt.Fprintf(&b, "\n## Resources\n\n")
	fmt.Fprintf(&b, "| metric | value | limit |\n|---|---|---|\n")
	fmt.Fprintf(&b, "| RSS peak | %s | %d MiB |\n", formatBytes(s.RSSPeakBytes), th.MaxRSSMB)
	fmt.Fprintf(&b, "| RSS baseline (warmup %d ms) | %s | — |\n", th.WarmupMS, formatBytes(s.RSSBaselineBytes))
	fmt.Fprintf(&b, "| RSS growth after warmup | %s | %d MiB |\n", formatBytes(s.RSSGrowthBytes), th.MaxRSSGrowthMB)
	fmt.Fprintf(&b, "| SQLite DB final / max | %s / %s | — |\n", formatBytes(s.DBFinalBytes), formatBytes(s.DBMaxBytes))
	fmt.Fprintf(&b, "| SQLite WAL final / max | %s / %s | %d MiB |\n", formatBytes(s.WALFinalBytes), formatBytes(s.WALMaxBytes), th.MaxWALMB)
	fmt.Fprintf(&b, "| SQLite SHM final / max | %s / %s | — |\n", formatBytes(s.SHMFinalBytes), formatBytes(s.SHMMaxBytes))
	if !s.RSSSupported {
		fmt.Fprintf(&b, "\n_RSS sampling is unavailable on this platform; RSS checks were skipped._\n")
	}
	fmt.Fprintf(&b, "\n## Checks\n\n")
	fmt.Fprintf(&b, "| check | result | detail |\n|---|---|---|\n")
	for _, c := range rep.Checks {
		status := "PASS"
		if !c.OK {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", c.Name, status, c.Detail)
	}
	if len(rep.Failures) > 0 {
		fmt.Fprintf(&b, "\n## Failures\n\n")
		for _, f := range rep.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	fmt.Fprintf(&b, "\n## Configuration\n\n```json\n")
	raw, _ := json.MarshalIndent(rep.Config, "", "  ")
	b.Write(raw)
	b.WriteString("\n```\n")
	return b.String()
}

func printSummary(rep *Report) {
	s := rep.Summary
	fmt.Printf("soak: %s turns=%d sessions=%d/%d duration=%.1fs rate=%.1f/s p50=%.1fms p95=%.1fms\n",
		strings.ToUpper(rep.Result), s.TurnsCompleted, s.SessionsCompleted,
		s.SessionsCreated, float64(s.DurationMS)/1000.0, s.TurnsPerSecond,
		s.LatencyP50MS, s.LatencyP95MS)
	fmt.Printf("soak: rss baseline=%s peak=%s growth=%s; db=%s max=%s; wal max=%s; health=%d/%d; shutdown=%.1fms\n",
		formatBytes(s.RSSBaselineBytes), formatBytes(s.RSSPeakBytes),
		formatBytes(s.RSSGrowthBytes), formatBytes(s.DBFinalBytes),
		formatBytes(s.DBMaxBytes), formatBytes(s.WALMaxBytes),
		s.HealthChecks, s.HealthFailures, s.ShutdownMS)
	if rep.Error != "" {
		fmt.Printf("soak: error: %s\n", rep.Error)
	}
	for _, c := range rep.Checks {
		if !c.OK {
			fmt.Printf("soak: FAIL %s: %s\n", c.Name, c.Detail)
		}
	}
	for _, f := range rep.Failures {
		fmt.Printf("soak: failure: %s\n", f)
	}
	if rep.WorkDir != "" {
		fmt.Printf("soak: work dir kept at %s\n", rep.WorkDir)
	}
	if runtime.GOOS != "linux" && !s.RSSSupported {
		fmt.Printf("soak: note: RSS sampling uses /proc and is skipped on %s\n", runtime.GOOS)
	}
}

// ---- small process log buffer ----

type lineBuffer struct {
	mu    sync.Mutex
	max   int
	lines []string
}

func newLineBuffer(max int) *lineBuffer { return &lineBuffer{max: max} }

func (b *lineBuffer) add(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, line)
	if len(b.lines) > b.max {
		b.lines = b.lines[len(b.lines)-b.max:]
	}
}

func (b *lineBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, "\n")
}
