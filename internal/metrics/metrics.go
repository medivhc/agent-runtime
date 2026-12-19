// Package metrics implements the small in-memory Prometheus exposition used by
// the operational /metrics endpoint. It deliberately has no external
// dependencies: the runtime only needs request counters, a latency histogram
// and error classification counters for one process.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DurationBuckets are the default upper bounds for API request latency in
// seconds. They cover local health checks through slow provider-backed turns.
var DurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// BuildInfo is exported as the agent_runtime_build_info gauge.
type BuildInfo struct {
	Version string
	Commit  string
}

type requestKey struct {
	Method string
	Route  string
	Status int
}

type errorKey struct {
	Method string
	Route  string
	Code   string
	Status int
}

type durationKey struct {
	Method string
	Route  string
}

type histogram struct {
	buckets []uint64
	count   uint64
	sum     float64
}

// maxLatencySamples bounds the rolling window used for the standard
// latency_ms_p99 summary gauge.
const maxLatencySamples = 10000

// Summary is the standard integration metrics summary across all routes.
type Summary struct {
	RequestsTotal uint64
	ErrorsTotal   uint64
	LatencyMSP99  float64
}

// Registry is safe for concurrent use by HTTP handlers.
type Registry struct {
	mu        sync.Mutex
	buckets   []float64
	requests  map[requestKey]uint64
	errors    map[errorKey]uint64
	durations map[durationKey]*histogram

	latencyMS   []float64
	latencyNext int
}

// New returns an empty registry with the default latency buckets.
func New() *Registry {
	buckets := append([]float64(nil), DurationBuckets...)
	return &Registry{
		buckets:   buckets,
		requests:  make(map[requestKey]uint64),
		errors:    make(map[errorKey]uint64),
		durations: make(map[durationKey]*histogram),
	}
}

// ObserveRequest records one completed request and its latency.
func (r *Registry) ObserveRequest(method, route string, status int, elapsed time.Duration) {
	seconds := elapsed.Seconds()
	r.mu.Lock()
	defer r.mu.Unlock()

	r.requests[requestKey{Method: method, Route: route, Status: status}]++

	ms := float64(elapsed) / float64(time.Millisecond)
	if ms < 0 {
		ms = 0
	}
	if len(r.latencyMS) < maxLatencySamples {
		r.latencyMS = append(r.latencyMS, ms)
	} else {
		r.latencyMS[r.latencyNext] = ms
		r.latencyNext = (r.latencyNext + 1) % maxLatencySamples
	}

	key := durationKey{Method: method, Route: route}
	h := r.durations[key]
	if h == nil {
		h = &histogram{buckets: make([]uint64, len(r.buckets))}
		r.durations[key] = h
	}
	for i, upper := range r.buckets {
		if seconds <= upper {
			h.buckets[i]++
		}
	}
	h.count++
	h.sum += seconds
}

// ObserveError records one error response classified by its stable API code.
func (r *Registry) ObserveError(method, route, code string, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors[errorKey{Method: method, Route: route, Code: code, Status: status}]++
}

type requestSample struct {
	key   requestKey
	count uint64
}

type errorSample struct {
	key   errorKey
	count uint64
}

type durationSample struct {
	key   durationKey
	value histogram
}

// Summary returns the standard aggregate counters and recent p99 latency in
// milliseconds. It is used by both the Prometheus and JSON /metrics forms.
func (r *Registry) Summary() Summary {
	r.mu.Lock()
	summary := Summary{RequestsTotal: r.requestsTotalLocked(), ErrorsTotal: r.errorsTotalLocked()}
	latencies := append([]float64(nil), r.latencyMS...)
	r.mu.Unlock()
	summary.LatencyMSP99 = p99Milliseconds(latencies)
	return summary
}

func (r *Registry) requestsTotalLocked() uint64 {
	var total uint64
	for _, count := range r.requests {
		total += count
	}
	return total
}

func (r *Registry) errorsTotalLocked() uint64 {
	var total uint64
	for _, count := range r.errors {
		total += count
	}
	return total
}

// p99Milliseconds computes nearest-rank p99 over a copy of the recent latency
// samples, rounded to three decimal places like the other I2 services.
func p99Milliseconds(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sort.Float64s(samples)
	idx := int(math.Ceil(0.99*float64(len(samples)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(samples) {
		idx = len(samples) - 1
	}
	return math.Round(samples[idx]*1000) / 1000
}

// Render writes the registry in Prometheus text exposition format 0.0.4.
func (r *Registry) Render(w io.Writer, build BuildInfo) error {
	// Take one lock for the summary and per-route samples so a scrape never
	// mixes totals from one instant with histograms from another.
	r.mu.Lock()
	summary := Summary{RequestsTotal: r.requestsTotalLocked(), ErrorsTotal: r.errorsTotalLocked()}
	latencies := append([]float64(nil), r.latencyMS...)
	requests := make([]requestSample, 0, len(r.requests))
	for key, count := range r.requests {
		requests = append(requests, requestSample{key: key, count: count})
	}
	errors := make([]errorSample, 0, len(r.errors))
	for key, count := range r.errors {
		errors = append(errors, errorSample{key: key, count: count})
	}
	durations := make([]durationSample, 0, len(r.durations))
	for key, value := range r.durations {
		durations = append(durations, durationSample{
			key: key,
			value: histogram{
				buckets: append([]uint64(nil), value.buckets...),
				count:   value.count,
				sum:     value.sum,
			},
		})
	}
	buckets := append([]float64(nil), r.buckets...)
	r.mu.Unlock()
	summary.LatencyMSP99 = p99Milliseconds(latencies)

	sort.Slice(requests, func(i, j int) bool {
		return requestLess(requests[i].key, requests[j].key)
	})
	sort.Slice(errors, func(i, j int) bool {
		return errorLess(errors[i].key, errors[j].key)
	})
	sort.Slice(durations, func(i, j int) bool {
		return durationLess(durations[i].key, durations[j].key)
	})

	var b strings.Builder
	b.WriteString("# HELP agent_runtime_api_requests_total Total HTTP API requests by method, route and status.\n")
	b.WriteString("# TYPE agent_runtime_api_requests_total counter\n")
	for _, sample := range requests {
		fmt.Fprintf(&b, "agent_runtime_api_requests_total{%s,%s,%s} %d\n",
			label("method", sample.key.Method), label("route", sample.key.Route),
			label("status", strconv.Itoa(sample.key.Status)), sample.count)
	}

	b.WriteString("# HELP agent_runtime_api_request_duration_seconds API request latency in seconds.\n")
	b.WriteString("# TYPE agent_runtime_api_request_duration_seconds histogram\n")
	for _, sample := range durations {
		labels := label("method", sample.key.Method) + "," + label("route", sample.key.Route)
		for i, upper := range buckets {
			fmt.Fprintf(&b, "agent_runtime_api_request_duration_seconds_bucket{%s,%s} %d\n",
				labels, label("le", formatFloat(upper)), sample.value.buckets[i])
		}
		fmt.Fprintf(&b, "agent_runtime_api_request_duration_seconds_bucket{%s,%s} %d\n",
			labels, label("le", "+Inf"), sample.value.count)
		fmt.Fprintf(&b, "agent_runtime_api_request_duration_seconds_sum{%s} %s\n",
			labels, formatFloat(sample.value.sum))
		fmt.Fprintf(&b, "agent_runtime_api_request_duration_seconds_count{%s} %d\n",
			labels, sample.value.count)
	}

	b.WriteString("# HELP agent_runtime_api_errors_total API error responses by stable error code.\n")
	b.WriteString("# TYPE agent_runtime_api_errors_total counter\n")
	for _, sample := range errors {
		fmt.Fprintf(&b, "agent_runtime_api_errors_total{%s,%s,%s,%s} %d\n",
			label("code", sample.key.Code), label("method", sample.key.Method),
			label("route", sample.key.Route), label("status", strconv.Itoa(sample.key.Status)), sample.count)
	}

	b.WriteString("# HELP agent_runtime_build_info Build version and commit of the running binary.\n")
	b.WriteString("# TYPE agent_runtime_build_info gauge\n")
	fmt.Fprintf(&b, "agent_runtime_build_info{%s,%s} 1\n",
		label("version", build.Version), label("commit", build.Commit))

	b.WriteString("# HELP agent_runtime_requests_total Total completed HTTP API requests.\n")
	b.WriteString("# TYPE agent_runtime_requests_total counter\n")
	fmt.Fprintf(&b, "agent_runtime_requests_total %d\n", summary.RequestsTotal)

	b.WriteString("# HELP agent_runtime_errors_total Total HTTP API error responses.\n")
	b.WriteString("# TYPE agent_runtime_errors_total counter\n")
	fmt.Fprintf(&b, "agent_runtime_errors_total %d\n", summary.ErrorsTotal)

	b.WriteString("# HELP agent_runtime_latency_ms_p99 HTTP API request p99 latency in milliseconds over recent requests.\n")
	b.WriteString("# TYPE agent_runtime_latency_ms_p99 gauge\n")
	fmt.Fprintf(&b, "agent_runtime_latency_ms_p99 %s\n", formatFloat(summary.LatencyMSP99))

	_, err := io.WriteString(w, b.String())
	return err
}

func requestLess(a, b requestKey) bool {
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	if a.Route != b.Route {
		return a.Route < b.Route
	}
	return a.Status < b.Status
}

func errorLess(a, b errorKey) bool {
	if a.Code != b.Code {
		return a.Code < b.Code
	}
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	if a.Route != b.Route {
		return a.Route < b.Route
	}
	return a.Status < b.Status
}

func durationLess(a, b durationKey) bool {
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	return a.Route < b.Route
}

func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func label(name, value string) string {
	return name + `="` + escapeLabel(value) + `"`
}

func escapeLabel(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	return strings.ReplaceAll(v, "\n", `\n`)
}
