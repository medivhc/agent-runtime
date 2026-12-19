// Command bench-regression measures first-token latency and concurrent
// throughput of a running agent-runtime server.
//
// Unlike bench/loadtest (which imports the runtime internals and therefore can
// only be built from one revision), this harness is an external HTTP client:
// it starts any `agent-runtime serve` binary, points its OpenAI-compatible
// provider at a local deterministic SSE mock, and drives the public API. That
// makes the same harness usable for both an old baseline binary and current
// main.
//
// Modes:
//
//	create  concurrent POST /v1/sessions: latency and throughput
//	idem    concurrent POST /v1/sessions sharing one Idempotency-Key;
//	        reports status counts and how many sessions actually landed
//	stream  open SSE, submit one turn per session, and measure
//	        submit -> first message.delta (TTFT) and
//	        submit -> turn.finished, plus turns/second
//	startup measure spawn -> /v1/healthz ready and SIGTERM -> exit
//	cancel  submit one turn, wait for the first delta, then cancel and
//	        measure the cancel request and the time to a terminal state
//	dispatch submit one turn and measure submit -> turn.started(status=running),
//	        i.e. how long the queued turn waits for the dispatcher and worker
//
// One trial = fresh data dir + fresh SQLite + fresh server process + fresh
// mock provider. The JSON output keeps per-trial percentiles and the median of
// those percentiles, so a noisy shared host can be reported honestly.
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
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const providerKey = "bench-provider-key"

type options struct {
	bin           string
	mode          string
	sessions      int
	concurrency   int
	deltas        int
	delayMs       int
	firstDelayMs  int
	trials        int
	capMode       string
	maxConcurrent int
	perClientSess int
	perClientReqs int
	idemMode      string
	idempotency   string
	timeout       time.Duration
	startup       time.Duration
	jsonOut       string
	keep          bool
	quiet         bool
	reuseDir      string
	duration      time.Duration
	workers       int
	createEvery   int
	sampleEvery   time.Duration
	markdownOut   string
	maxRSSGrowth  float64
	maxDBGrowth   float64
}

func main() {
	var o options
	flag.StringVar(&o.bin, "bin", "", "path to the agent-runtime binary under test")
	flag.StringVar(&o.mode, "mode", "stream", "create | idem | stream | cancel | startup | dispatch | soak")
	flag.IntVar(&o.sessions, "sessions", 8, "create: sessions to create; stream: concurrent sessions")
	flag.IntVar(&o.concurrency, "concurrency", 0, "create: parallel creators (0 = sessions)")
	flag.IntVar(&o.deltas, "deltas", 20, "mock provider text deltas per turn")
	flag.IntVar(&o.delayMs, "delay-ms", 2, "mock provider delay between deltas")
	flag.IntVar(&o.firstDelayMs, "first-delay-ms", 10, "mock provider delay before the first delta")
	flag.IntVar(&o.trials, "trials", 5, "independent trials")
	flag.StringVar(&o.capMode, "cap-mode", "legacy", "config profile: legacy (pre-p7) | ga (p7+ cap fields)")
	flag.IntVar(&o.maxConcurrent, "max-concurrent-sessions", 0, "ga profile: limits.max_concurrent_sessions (>0 to set)")
	flag.IntVar(&o.perClientSess, "per-client-sessions", -1, "ga profile: per-client session cap (-1 omit, 0 disable)")
	flag.IntVar(&o.perClientReqs, "per-client-requests", -1, "ga profile: per-client request cap (-1 omit, 0 disable)")
	flag.StringVar(&o.idemMode, "idem-mode", "same", "idem: same | diff (request body per concurrent caller)")
	flag.StringVar(&o.idempotency, "idempotency", "none", "create: none | unique (send a unique Idempotency-Key per request)")
	flag.DurationVar(&o.timeout, "timeout", 60*time.Second, "per-operation timeout")
	flag.DurationVar(&o.startup, "startup", 30*time.Second, "server startup timeout")
	flag.StringVar(&o.jsonOut, "json-out", "", "write aggregate JSON here")
	flag.BoolVar(&o.keep, "keep", false, "keep temporary data directories")
	flag.BoolVar(&o.quiet, "quiet", false, "only print the final summary")
	flag.StringVar(&o.reuseDir, "reuse-dir", "", "reuse one data directory across trials (startup: warm database)")
	flag.DurationVar(&o.duration, "duration", 30*time.Second, "soak: continuous workload duration")
	flag.IntVar(&o.workers, "workers", 4, "soak: concurrent workers")
	flag.IntVar(&o.createEvery, "soak-create-every", 50, "soak: create a new session every N turns (0 = reuse the first session; 1 = every turn)")
	flag.DurationVar(&o.sampleEvery, "sample-interval", time.Second, "soak: resource sampling interval")
	flag.StringVar(&o.markdownOut, "markdown-out", "", "soak: write Markdown report here")
	flag.Float64Var(&o.maxRSSGrowth, "max-rss-growth-mb", 0, "soak: fail if RSS growth exceeds this many MiB (0 disables)")
	flag.Float64Var(&o.maxDBGrowth, "max-db-growth-mb", 0, "soak: fail if agent.db+WAL+SHM growth exceeds this many MiB (0 disables)")
	flag.Parse()

	if o.bin == "" {
		fatalf("-bin is required")
	}
	if o.sessions <= 0 {
		fatalf("-sessions must be > 0")
	}
	if o.mode != "create" && o.mode != "stream" && o.mode != "idem" && o.mode != "startup" && o.mode != "cancel" && o.mode != "dispatch" && o.mode != "soak" {
		fatalf("unknown -mode %q", o.mode)
	}
	if o.mode == "soak" {
		o.trials = 1
		if o.duration <= 0 {
			fatalf("-duration must be > 0")
		}
		if o.workers <= 0 {
			fatalf("-workers must be > 0")
		}
		if o.createEvery < 0 {
			fatalf("-soak-create-every must be >= 0")
		}
		if o.sampleEvery <= 0 {
			fatalf("-sample-interval must be > 0")
		}
		if o.maxRSSGrowth < 0 || o.maxDBGrowth < 0 {
			fatalf("growth thresholds must be >= 0")
		}
	}
	if o.capMode != "legacy" && o.capMode != "ga" {
		fatalf("-cap-mode must be legacy or ga")
	}
	if o.idemMode != "same" && o.idemMode != "diff" {
		fatalf("-idem-mode must be same or diff")
	}
	if o.idempotency != "none" && o.idempotency != "unique" {
		fatalf("-idempotency must be none or unique")
	}
	if o.concurrency <= 0 || o.concurrency > o.sessions {
		o.concurrency = o.sessions
	}

	agg := run(o)
	printAggregate(agg)
	if o.jsonOut != "" {
		if err := writeJSON(o.jsonOut, agg); err != nil {
			fatalf("write %s: %v", o.jsonOut, err)
		}
	}
	if o.mode == "soak" {
		if o.markdownOut != "" {
			if err := writeSoakMarkdown(o.markdownOut, agg); err != nil {
				fatalf("write %s: %v", o.markdownOut, err)
			}
		}
		if failures := soakFailures(agg); len(failures) > 0 {
			fatalf("soak FAILED: %s", strings.Join(failures, "; "))
		}
	}
}

func run(o options) *Aggregate {
	started := time.Now()
	metadata := map[string]any{
		"tool":        "bench/regression",
		"host":        hostname(),
		"go":          runtime.Version(),
		"go_maxprocs": runtime.GOMAXPROCS(0),
		"num_cpu":     runtime.NumCPU(),
		"started_at":  started.UTC().Format(time.RFC3339),
		"binary":      o.bin,
	}
	if la, ok := hostLoadAvg(); ok {
		metadata["load_avg_start"] = la[:]
	}
	agg := &Aggregate{
		Metadata: metadata,
		Config: map[string]any{
			"mode":                    o.mode,
			"sessions":                o.sessions,
			"concurrency":             o.concurrency,
			"deltas":                  o.deltas,
			"delay_ms":                o.delayMs,
			"first_delay_ms":          o.firstDelayMs,
			"trials":                  o.trials,
			"cap_mode":                o.capMode,
			"max_concurrent_sessions": o.maxConcurrent,
			"per_client_sessions":     o.perClientSess,
			"per_client_requests":     o.perClientReqs,
			"idem_mode":               o.idemMode,
			"idempotency":             o.idempotency,
			"duration_s":              o.duration.Seconds(),
			"workers":                 o.workers,
			"soak_create_every":       o.createEvery,
			"sample_interval_ms":      o.sampleEvery.Milliseconds(),
			"max_rss_growth_mb":       o.maxRSSGrowth,
			"max_db_growth_mb":        o.maxDBGrowth,
		},
		Metrics: make(map[string]Stats),
	}

	for i := 0; i < o.trials; i++ {
		td, err := runTrial(o, i+1)
		if err != nil {
			fatalf("trial %d: %v", i+1, err)
		}
		agg.Trials = append(agg.Trials, td.result)
		agg.TotalErrors += td.errors
		if !o.quiet {
			fmt.Printf("  trial %d/%d: ops=%d errors=%d wall=%.0fms",
				i+1, o.trials, td.result.Ops, td.result.Errors, td.result.WallMS)
			for _, name := range sortedKeys(td.result.Metrics) {
				s := td.result.Metrics[name]
				fmt.Printf(" %s p50=%.1f", name, s.P50)
			}
			fmt.Println()
		}
	}

	agg.finalize()
	agg.Metadata["finished_at"] = time.Now().UTC().Format(time.RFC3339)
	if la, ok := hostLoadAvg(); ok {
		agg.Metadata["load_avg_end"] = la[:]
	}
	return agg
}

type trialOutcome struct {
	result trialResult
	errors int
}

func runTrial(o options, n int) (*trialOutcome, error) {
	root := o.reuseDir
	temporary := false
	if root == "" {
		var err error
		root, err = os.MkdirTemp("", "ar-regression-*")
		if err != nil {
			return nil, err
		}
		temporary = true
	} else if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if !o.keep && temporary {
		defer os.RemoveAll(root)
	}

	delay := time.Duration(o.delayMs) * time.Millisecond
	firstDelay := time.Duration(o.firstDelayMs) * time.Millisecond
	mock := newMockProvider(o.deltas, delay, firstDelay)
	mockSrv := httptest.NewServer(mock)
	defer mockSrv.Close()

	startedAt := time.Now()
	agent, err := startAgent(o, root, mockSrv.URL)
	if err != nil {
		return nil, err
	}
	startup := time.Since(startedAt)
	if o.mode == "startup" {
		td := newTrialData()
		td.record("startup_ms", startup)
		td.addOp()
		shutdown := agent.stopTimed()
		td.record("shutdown_ms", shutdown)
		td.wall = startup + shutdown
		return &trialOutcome{
			result: trialResult{
				Trial:      n,
				WallMS:     float64(td.wall) / float64(time.Millisecond),
				Ops:        td.ops,
				Throughput: td.throughput(),
				Metrics:    td.stats(),
				Details:    td.counterValues(),
			},
		}, nil
	}
	defer agent.stop()

	if o.mode == "soak" {
		td, soak, err := runSoak(o, agent, n)
		if err != nil {
			return nil, err
		}
		return &trialOutcome{
			result: trialResult{
				Trial:        n,
				WallMS:       float64(td.wall) / float64(time.Millisecond),
				Ops:          td.ops,
				Throughput:   td.throughput(),
				Errors:       td.errors,
				ErrorSamples: append([]string(nil), td.samples...),
				Metrics:      td.stats(),
				Details:      td.counterValues(),
				Soak:         soak,
			},
			errors: td.errors,
		}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()

	var td *trialData
	switch o.mode {
	case "create":
		td = runCreate(ctx, o, agent.env)
	case "idem":
		td = runIdem(ctx, o, agent.env)
	case "stream":
		td = runStream(ctx, o, agent.env)
	case "cancel":
		td = runCancel(ctx, o, agent.env)
	case "dispatch":
		td = runDispatch(ctx, agent.env)
	}

	return &trialOutcome{
		result: trialResult{
			Trial:        n,
			WallMS:       float64(td.wall) / float64(time.Millisecond),
			Ops:          td.ops,
			Throughput:   td.throughput(),
			Errors:       td.errors,
			ErrorSamples: append([]string(nil), td.samples...),
			Metrics:      td.stats(),
			Details:      td.counterValues(),
		},
		errors: td.errors,
	}, nil
}

// ---- scenarios ----

func runCreate(ctx context.Context, o options, env *agentEnv) *trialData {
	td := newTrialData()
	jobs := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()

	for i := 0; i < o.concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				key := ""
				if o.idempotency == "unique" {
					key = fmt.Sprintf("bench-create-%d", idx)
				}
				t0 := time.Now()
				status, _, err := env.createSessionStatus(ctx, fmt.Sprintf("bench-%d", idx), key)
				if err != nil {
					td.addError(err)
					continue
				}
				if status != http.StatusCreated {
					td.addError(fmt.Errorf("create status %d", status))
					continue
				}
				td.record("create_ms", time.Since(t0))
				td.addOp()
			}
		}()
	}
submit:
	for i := 0; i < o.sessions; i++ {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break submit
		}
	}
	close(jobs)
	wg.Wait()
	td.wall = time.Since(start)
	return td
}

// runIdem fires o.sessions concurrent creates that share one Idempotency-Key.
// The response status only says what each caller saw; sessions_in_db is the
// ground truth for duplicate side effects.
func runIdem(ctx context.Context, o options, env *agentEnv) *trialData {
	td := newTrialData()
	n := o.sessions
	const key = "bench-idem-shared"

	type result struct {
		status int
		id     string
		err    error
		dur    time.Duration
	}
	results := make(chan result, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			title := "bench-idem"
			if o.idemMode == "diff" {
				title = fmt.Sprintf("bench-idem-%d", idx)
			}
			t0 := time.Now()
			status, id, err := env.createSessionStatus(ctx, title, key)
			results <- result{status: status, id: id, err: err, dur: time.Since(t0)}
		}(i)
	}

	wallStart := time.Now()
	close(start)
	wg.Wait()
	close(results)
	td.wall = time.Since(wallStart)

	statuses := make(map[int]int)
	distinctIDs := make(map[string]struct{})
	for r := range results {
		if r.err != nil {
			td.addError(r.err)
			continue
		}
		td.record("request_ms", r.dur)
		td.addOp()
		statuses[r.status]++
		if r.id != "" {
			distinctIDs[r.id] = struct{}{}
		}
	}
	total, err := env.countSessions(ctx)
	if err != nil {
		td.addError(err)
	}
	duplicates := 0
	if total > 1 {
		duplicates = total - 1
	}
	td.setCounter("distinct_response_sessions", len(distinctIDs))
	td.setCounter("sessions_in_db", total)
	td.setCounter("duplicate_sessions", duplicates)
	td.setCounter("status_201", statuses[http.StatusCreated])
	td.setCounter("status_409", statuses[http.StatusConflict])
	td.setCounter("status_other", n-statuses[http.StatusCreated]-statuses[http.StatusConflict])
	return td
}

// runCancel submits one turn against a deliberately slow mock provider, waits
// for the turn to be running, then cancels it and measures both the cancel
// request and the time until the session leaves the running state.
func runCancel(ctx context.Context, o options, env *agentEnv) *trialData {
	td := newTrialData()
	session, err := env.createSession(ctx, "bench-cancel")
	if err != nil {
		td.addError(err)
		return td
	}
	if err := env.submitTurn(ctx, session, "hello"); err != nil {
		td.addError(err)
		return td
	}
	if err := env.waitSessionLeave(ctx, session, "idle", 10*time.Second); err != nil {
		td.addError(err)
		return td
	}

	start := time.Now()
	var out struct {
		CancelledTurns int `json:"cancelled_turns"`
	}
	if err := env.doJSON(ctx, http.MethodPost, "/v1/sessions/"+session+"/cancel", map[string]any{}, &out); err != nil {
		td.addError(err)
		return td
	}
	td.record("cancel_ms", time.Since(start))
	if err := env.waitSessionLeave(ctx, session, "running", 10*time.Second); err != nil {
		td.addError(err)
		return td
	}
	td.record("cancel_to_idle_ms", time.Since(start))
	td.setCounter("cancelled_turns", out.CancelledTurns)
	td.addOp()
	td.wall = time.Since(start)
	return td
}

// runDispatch measures the queue -> worker handoff for a single turn. The
// submit timestamp is taken immediately before POST /turns; dispatch_ms is the
// gap to the turn.started SSE event whose status is "running". The trial then
// waits for turn.finished so the next trial starts from an idle dispatcher.
func runDispatch(ctx context.Context, env *agentEnv) *trialData {
	td := newTrialData()
	session, err := env.createSession(ctx, "bench-dispatch")
	if err != nil {
		td.addError(err)
		return td
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		env.baseURL+"/v1/sessions/"+session+"/events", nil)
	if err != nil {
		td.addError(err)
		return td
	}
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := env.client.Do(req)
	if err != nil {
		td.addError(fmt.Errorf("open SSE: %w", err))
		return td
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		td.addError(fmt.Errorf("open SSE: %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
		return td
	}

	tracker := newStreamTracker()
	go readSSE(resp.Body, tracker)

	submitAt := time.Now()
	tracker.setSubmit(submitAt)
	if err := env.submitTurn(ctx, session, "hello"); err != nil {
		td.addError(err)
		tracker.fail(err)
		return td
	}

	select {
	case <-tracker.done:
	case <-ctx.Done():
		td.addError(ctx.Err())
		return td
	}
	if d, ok := tracker.dispatchLatency(); ok {
		td.record("dispatch_ms", d)
		td.addOp()
	} else {
		td.addError(errors.New("dispatch: turn.finished without a running event"))
	}
	if err := tracker.errValue(); err != nil {
		td.addError(err)
	}
	td.wall = time.Since(submitAt)
	return td
}

type streamWorker struct {
	idx     int
	env     *agentEnv
	session string
	sse     io.ReadCloser
	tracker *streamTracker
	err     error
}

func runStream(ctx context.Context, o options, env *agentEnv) *trialData {
	td := newTrialData()
	n := o.sessions
	workers := make([]*streamWorker, n)
	ready := make(chan struct{}, n)
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := 0; i < n; i++ {
		w := &streamWorker{idx: i, env: env, tracker: newStreamTracker()}
		workers[i] = w
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.setup(ctx, i); err != nil {
				w.err = err
				w.tracker.fail(err)
			}
			ready <- struct{}{}
			<-start
			w.run(ctx, td)
		}()
	}

	for i := 0; i < n; i++ {
		select {
		case <-ready:
		case <-ctx.Done():
			close(start)
			wg.Wait()
			td.addError(ctx.Err())
			return td
		}
	}

	wallStart := time.Now()
	close(start)
	wg.Wait()
	td.wall = time.Since(wallStart)
	return td
}

func (w *streamWorker) setup(ctx context.Context, idx int) error {
	session, err := w.env.createSession(ctx, fmt.Sprintf("bench-%d", idx))
	if err != nil {
		return err
	}
	w.session = session

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		w.env.baseURL+"/v1/sessions/"+session+"/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.env.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := w.env.client.Do(req)
	if err != nil {
		return fmt.Errorf("open SSE: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return fmt.Errorf("open SSE: %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	w.sse = resp.Body
	go readSSE(resp.Body, w.tracker)
	return nil
}

func (w *streamWorker) run(ctx context.Context, td *trialData) {
	if w.err != nil {
		td.addError(w.err)
		return
	}
	defer w.sse.Close()

	submitAt := time.Now()
	w.tracker.setSubmit(submitAt)
	if err := w.env.submitTurn(ctx, w.session, "hello"); err != nil {
		td.addError(err)
		w.tracker.fail(err)
		return
	}

	select {
	case <-w.tracker.done:
	case <-ctx.Done():
		td.addError(ctx.Err())
		return
	}
	ttft, total, err := w.tracker.result()
	if err != nil {
		td.addError(err)
		return
	}
	if ttft != 0 {
		td.record("ttft_ms", ttft)
	}
	if total != 0 {
		td.record("turn_ms", total)
		td.addOp()
	}
}

type streamTracker struct {
	mu           sync.Mutex
	submit       time.Time
	running      *time.Duration
	first        *time.Duration
	total        *time.Duration
	finishStatus string
	err          error
	once         sync.Once
	done         chan struct{}
}

func newStreamTracker() *streamTracker {
	return &streamTracker{done: make(chan struct{})}
}

func (t *streamTracker) setSubmit(at time.Time) {
	t.mu.Lock()
	t.submit = at
	t.mu.Unlock()
}

// event consumes one SSE event and its raw data payload. Stream mode only
// needs the event names; dispatch mode parses turn.started to find the
// queued -> running transition.
func (t *streamTracker) event(name, data string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.submit.IsZero() {
		return
	}
	switch name {
	case "turn.started":
		if t.running != nil {
			return
		}
		var payload struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(data), &payload) != nil || payload.Status != "running" {
			return
		}
		d := at.Sub(t.submit)
		t.running = &d
	case "message.delta":
		if t.first == nil {
			d := at.Sub(t.submit)
			t.first = &d
		}
	case "turn.finished":
		if t.total == nil {
			d := at.Sub(t.submit)
			t.total = &d
			var payload struct {
				Status string `json:"status"`
			}
			if json.Unmarshal([]byte(data), &payload) == nil {
				t.finishStatus = payload.Status
			}
			t.once.Do(func() { close(t.done) })
		}
	}
}

func (t *streamTracker) dispatchLatency() (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running == nil {
		return 0, false
	}
	return *t.running, true
}

func (t *streamTracker) errValue() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

func (t *streamTracker) fail(err error) {
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.mu.Unlock()
	t.once.Do(func() { close(t.done) })
}

func (t *streamTracker) result() (ttft, total time.Duration, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	err = t.err
	if t.first != nil {
		ttft = *t.first
	}
	if t.total != nil {
		total = *t.total
	}
	return ttft, total, err
}

func (t *streamTracker) finalStatus() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.finishStatus
}

func readSSE(r io.Reader, t *streamTracker) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	var event, data string
	flush := func() {
		if event != "" {
			t.event(event, data, time.Now())
		}
		event, data = "", ""
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			part := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" {
				data = part
			} else {
				data += "\n" + part
			}
		case strings.HasPrefix(line, ":"):
			// SSE comment / keepalive.
		}
	}
	flush()
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		t.fail(err)
	}
}

// ---- mock provider ----

type mockProvider struct {
	deltas     int
	delay      time.Duration
	firstDelay time.Duration
}

func newMockProvider(deltas int, delay, firstDelay time.Duration) *mockProvider {
	return &mockProvider{deltas: deltas, delay: delay, firstDelay: firstDelay}
}

func (m *mockProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	// Drain the request body; the adapter sends a full chat completion request.
	_, _ = io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()

	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	id := "chatcmpl-bench"
	if !sleepCtx(r.Context(), m.firstDelay) {
		return
	}
	for i := 0; i < m.deltas; i++ {
		if i > 0 && !sleepCtx(r.Context(), m.delay) {
			return
		}
		writeSSE(w, fl, map[string]any{
			"id":     id,
			"object": "chat.completion.chunk",
			"model":  "bench-model",
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         map[string]any{"content": "tok"},
				"finish_reason": nil,
			}},
		})
	}
	writeSSE(w, fl, map[string]any{
		"id":     id,
		"object": "chat.completion.chunk",
		"model":  "bench-model",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "stop",
		}},
	})
	writeSSE(w, fl, map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"model":   "bench-model",
		"choices": []any{},
		"usage": map[string]any{
			"prompt_tokens":     10,
			"completion_tokens": m.deltas,
			"total_tokens":      10 + m.deltas,
		},
	})
	fmt.Fprint(w, "data: [DONE]\n\n")
	fl.Flush()
}

func writeSSE(w io.Writer, fl http.Flusher, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(w, "data: %s\n\n", b)
	fl.Flush()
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

type agentEnv struct {
	baseURL   string
	token     string
	workspace string
	client    *http.Client
}

type agentProcess struct {
	cmd    *exec.Cmd
	env    *agentEnv
	root   string
	waitCh chan error
	diag   *lineBuffer
}

func startAgent(o options, root, mockURL string) (*agentProcess, error) {
	cfg := buildConfig(o, root, mockURL)
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		return nil, err
	}

	cmd := exec.Command(o.bin, "serve", "-config", cfgPath)
	cmd.Env = append(os.Environ(), "BENCH_PROVIDER_KEY="+providerKey)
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
	case <-time.After(o.startup):
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, fmt.Errorf("timeout waiting for server to listen\n%s", diag.String())
	}

	token, err := readToken(root)
	if err != nil {
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, err
	}

	transport := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   1024,
		MaxConnsPerHost:       0,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
	}
	workspace := filepath.Join(root, "workspaces")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		_ = cmd.Process.Kill()
		<-waitCh
		return nil, err
	}
	env := &agentEnv{
		baseURL:   "http://" + addr,
		token:     token,
		workspace: workspace,
		client:    &http.Client{Transport: transport},
	}
	proc := &agentProcess{cmd: cmd, env: env, root: root, waitCh: waitCh, diag: diag}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := proc.waitHealthy(ctx); err != nil {
		proc.stop()
		return nil, fmt.Errorf("health check: %w", err)
	}
	return proc, nil
}

func (p *agentProcess) waitHealthy(ctx context.Context) error {
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.env.baseURL+"/v1/healthz", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+p.env.token)
		resp, err := p.env.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (p *agentProcess) stop() {
	_ = p.stopTimed()
}

// stopTimed sends SIGTERM and returns how long the process took to exit.
func (p *agentProcess) stopTimed() time.Duration {
	start := time.Now()
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-p.waitCh:
	case <-time.After(5 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.waitCh
	}
	if p.env != nil && p.env.client != nil {
		if tr, ok := p.env.client.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
	return time.Since(start)
}

func buildConfig(o options, root, mockURL string) map[string]any {
	limits := map[string]any{
		"max_turns_per_session":  1000000,
		"max_context_bytes":      1 << 20,
		"max_tool_result_bytes":  64 << 10,
		"max_request_body_bytes": 1 << 20,
	}
	if o.capMode == "ga" {
		if o.maxConcurrent > 0 {
			limits["max_concurrent_sessions"] = o.maxConcurrent
		}
		if o.perClientSess >= 0 {
			limits["max_concurrent_sessions_per_client"] = o.perClientSess
		}
		if o.perClientReqs >= 0 {
			limits["max_concurrent_requests_per_client"] = o.perClientReqs
		}
	}
	return map[string]any{
		"listen":         "127.0.0.1:0",
		"data_dir":       root,
		"workspace_root": filepath.Join(root, "workspaces"),
		"provider": map[string]any{
			"type":        "openai",
			"base_url":    mockURL + "/v1",
			"model":       "bench-model",
			"api_key":     map[string]any{"source": "env", "env": "BENCH_PROVIDER_KEY"},
			"timeout":     "30s",
			"max_retries": 0,
		},
		"sandbox": map[string]any{"enabled": false},
		"limits":  limits,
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

func readToken(root string) (string, error) {
	path := filepath.Join(root, "api-token")
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if i := strings.IndexByte(line, ':'); i >= 0 {
					return strings.TrimSpace(line[i+1:]), nil
				}
				return line, nil
			}
			last = errors.New("token file is empty")
		} else {
			last = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return "", fmt.Errorf("read %s: %w", path, last)
}

// ---- HTTP API helpers ----

func (e *agentEnv) createSession(ctx context.Context, title string) (string, error) {
	status, id, err := e.createSessionStatus(ctx, title, "")
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("create session: status %d", status)
	}
	if id == "" {
		return "", errors.New("create session: empty id")
	}
	return id, nil
}

// createSessionStatus returns the HTTP status even for 4xx responses. A
// non-nil error is reserved for transport/decoding failures.
func (e *agentEnv) createSessionStatus(ctx context.Context, title, idemKey string) (int, string, error) {
	raw, err := json.Marshal(map[string]any{
		"title":     title,
		"provider":  "openai",
		"model":     "bench-model",
		"workspace": e.workspace,
	})
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/v1/sessions", bytes.NewReader(raw))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		ID string `json:"id"`
	}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return resp.StatusCode, out.ID, nil
}

// waitSessionLeave polls a session until its status is no longer `from`.
func (e *agentEnv) waitSessionLeave(ctx context.Context, session, from string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var out struct {
			Status string `json:"status"`
		}
		if err := e.doJSON(ctx, http.MethodGet, "/v1/sessions/"+session, nil, &out); err == nil && out.Status != from {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("session %s stayed in status %q", session, from)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (e *agentEnv) countSessions(ctx context.Context) (int, error) {
	total := 0
	after := ""
	for {
		path := "/v1/sessions?limit=200"
		if after != "" {
			path += "&after=" + url.QueryEscape(after)
		}
		var out struct {
			Sessions []struct {
				ID string `json:"id"`
			} `json:"sessions"`
			NextAfter string `json:"next_after"`
		}
		if err := e.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
			return total, err
		}
		total += len(out.Sessions)
		if out.NextAfter == "" || len(out.Sessions) == 0 {
			return total, nil
		}
		after = out.NextAfter
	}
}

func (e *agentEnv) submitTurn(ctx context.Context, session, input string) error {
	return e.doJSON(ctx, http.MethodPost, "/v1/sessions/"+session+"/turns", map[string]any{"input": input}, nil)
}

func (e *agentEnv) doJSON(ctx context.Context, method, path string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d: %s", method, path, resp.StatusCode, truncate(string(data), 300))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// ---- aggregation ----

type trialData struct {
	mu       sync.Mutex
	lat      map[string][]float64
	counters map[string]float64
	ops      int
	errors   int
	samples  []string
	wall     time.Duration
}

func newTrialData() *trialData {
	return &trialData{lat: make(map[string][]float64), counters: make(map[string]float64)}
}

func (t *trialData) record(name string, d time.Duration) {
	t.mu.Lock()
	t.lat[name] = append(t.lat[name], float64(d)/float64(time.Millisecond))
	t.mu.Unlock()
}

func (t *trialData) addOp() {
	t.mu.Lock()
	t.ops++
	t.mu.Unlock()
}

func (t *trialData) setCounter(name string, v int) {
	t.mu.Lock()
	t.counters[name] = float64(v)
	t.mu.Unlock()
}

func (t *trialData) incCounter(name string) {
	t.mu.Lock()
	t.counters[name]++
	t.mu.Unlock()
}

func (t *trialData) counterValues() map[string]float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]float64, len(t.counters))
	for name, v := range t.counters {
		out[name] = v
	}
	return out
}

func (t *trialData) addError(err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	t.errors++
	if len(t.samples) < 8 {
		t.samples = append(t.samples, truncate(err.Error(), 240))
	}
	t.mu.Unlock()
}

func (t *trialData) throughput() float64 {
	if t.wall <= 0 || t.ops == 0 {
		return 0
	}
	return float64(t.ops) / t.wall.Seconds()
}

func (t *trialData) stats() map[string]Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]Stats, len(t.lat))
	for name, vals := range t.lat {
		out[name] = computeStats(vals)
	}
	return out
}

type Stats struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Mean  float64 `json:"mean"`
	P50   float64 `json:"p50"`
	P90   float64 `json:"p90"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

type trialResult struct {
	Trial        int                `json:"trial"`
	WallMS       float64            `json:"wall_ms"`
	Ops          int                `json:"ops"`
	Throughput   float64            `json:"throughput_per_s"`
	Errors       int                `json:"errors"`
	ErrorSamples []string           `json:"error_samples,omitempty"`
	Metrics      map[string]Stats   `json:"metrics"`
	Details      map[string]float64 `json:"details,omitempty"`
	Soak         *soakDetails       `json:"soak,omitempty"`
}

type Aggregate struct {
	Metadata    map[string]any   `json:"metadata"`
	Config      map[string]any   `json:"config"`
	Trials      []trialResult    `json:"trials"`
	Metrics     map[string]Stats `json:"metrics_median"`
	Details     map[string]Stats `json:"details_median,omitempty"`
	Throughput  Stats            `json:"throughput_per_s"`
	TotalErrors int              `json:"total_errors"`
}

func (a *Aggregate) finalize() {
	a.Metrics = make(map[string]Stats)
	metricNames := make(map[string]bool)
	for _, tr := range a.Trials {
		for name := range tr.Metrics {
			metricNames[name] = true
		}
	}
	for name := range metricNames {
		list := make([]Stats, 0, len(a.Trials))
		for _, tr := range a.Trials {
			if s, ok := tr.Metrics[name]; ok {
				list = append(list, s)
			}
		}
		a.Metrics[name] = medianStats(list)
	}
	a.Details = make(map[string]Stats)
	detailNames := make(map[string]bool)
	for _, tr := range a.Trials {
		for name := range tr.Details {
			detailNames[name] = true
		}
	}
	for name := range detailNames {
		vals := make([]float64, 0, len(a.Trials))
		for _, tr := range a.Trials {
			if v, ok := tr.Details[name]; ok {
				vals = append(vals, v)
			}
		}
		a.Details[name] = computeStats(vals)
	}
	thr := make([]float64, 0, len(a.Trials))
	for _, tr := range a.Trials {
		thr = append(thr, tr.Throughput)
	}
	a.Throughput = computeStats(thr)
}

func computeStats(vals []float64) Stats {
	if len(vals) == 0 {
		return Stats{}
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	sum := 0.0
	for _, v := range s {
		sum += v
	}
	return Stats{
		Count: len(s),
		Min:   s[0],
		Mean:  sum / float64(len(s)),
		P50:   percentile(s, 50),
		P90:   percentile(s, 90),
		P95:   percentile(s, 95),
		P99:   percentile(s, 99),
		Max:   s[len(s)-1],
	}
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := (p / 100) * float64(len(sorted)-1)
	lo := int(pos)
	hi := lo + 1
	if hi >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func medianStats(list []Stats) Stats {
	if len(list) == 0 {
		return Stats{}
	}
	get := func(f func(Stats) float64) float64 {
		vals := make([]float64, len(list))
		for i, s := range list {
			vals[i] = f(s)
		}
		sort.Float64s(vals)
		return percentile(vals, 50)
	}
	counts := make([]float64, len(list))
	for i, s := range list {
		counts[i] = float64(s.Count)
	}
	sort.Float64s(counts)
	return Stats{
		Count: int(percentile(counts, 50)),
		Min:   get(func(s Stats) float64 { return s.Min }),
		Mean:  get(func(s Stats) float64 { return s.Mean }),
		P50:   get(func(s Stats) float64 { return s.P50 }),
		P90:   get(func(s Stats) float64 { return s.P90 }),
		P95:   get(func(s Stats) float64 { return s.P95 }),
		P99:   get(func(s Stats) float64 { return s.P99 }),
		Max:   get(func(s Stats) float64 { return s.Max }),
	}
}

func printAggregate(a *Aggregate) {
	mode, _ := a.Config["mode"].(string)
	fmt.Printf("%s sessions=%v concurrency=%v cap=%v trials=%d errors=%d\n",
		mode, a.Config["sessions"], a.Config["concurrency"], a.Config["cap_mode"],
		a.Config["trials"], a.TotalErrors)
	for _, name := range sortedKeys(a.Metrics) {
		s := a.Metrics[name]
		fmt.Printf("  %-10s p50=%8.2f  p90=%8.2f  p95=%8.2f  p99=%8.2f  min=%8.2f  max=%8.2f  (n=%d, ms)\n",
			name, s.P50, s.P90, s.P95, s.P99, s.Min, s.Max, s.Count)
	}
	for _, name := range sortedKeys(a.Details) {
		s := a.Details[name]
		fmt.Printf("  %-24s median=%8.1f  min=%8.1f  max=%8.1f\n", name, s.P50, s.Min, s.Max)
	}
	t := a.Throughput
	fmt.Printf("  %-10s p50=%8.2f  p90=%8.2f  p95=%8.2f  min=%8.2f  max=%8.2f  (ops/s)\n",
		"throughput", t.P50, t.P90, t.P95, t.Min, t.Max)
	if len(a.Trials) > 0 && a.Trials[0].Soak != nil {
		printSoakSummary(a.Trials[0].Soak)
	}
	if a.TotalErrors > 0 && len(a.Trials) > 0 {
		for _, s := range a.Trials[0].ErrorSamples {
			fmt.Printf("  error: %s\n", s)
		}
	}
}

// ---- small helpers ----

// lineBuffer keeps the last N stderr lines for startup diagnostics. It is only
// touched by the single goroutine that drains the child's stderr.
type lineBuffer struct {
	max   int
	lines []string
}

func newLineBuffer(max int) *lineBuffer {
	if max <= 0 {
		max = 40
	}
	return &lineBuffer{max: max}
}

func (b *lineBuffer) add(line string) {
	b.lines = append(b.lines, line)
	if len(b.lines) > b.max {
		b.lines = b.lines[len(b.lines)-b.max:]
	}
}

func (b *lineBuffer) String() string {
	return strings.Join(b.lines, "\n")
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

// parseLoadAvg parses the 1/5/15-minute load averages from the first line of
// Linux /proc/loadavg. Trailing runnable/total and pid fields are ignored.
func parseLoadAvg(raw []byte) ([3]float64, bool) {
	var out [3]float64
	line := strings.SplitN(string(raw), "\n", 2)[0]
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return [3]float64{}, false
		}
		out[i] = v
	}
	return out, true
}

func readLoadAvg(path string) ([3]float64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return [3]float64{}, false
	}
	return parseLoadAvg(raw)
}

func hostLoadAvg() ([3]float64, bool) {
	return readLoadAvg("/proc/loadavg")
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "bench-regression: "+format+"\n", args...)
	os.Exit(1)
}
