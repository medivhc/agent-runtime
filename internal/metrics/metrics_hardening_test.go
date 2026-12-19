package metrics

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestSummaryP99NearestRankAndMillisecondRounding(t *testing.T) {
	registry := New()
	for i := 1; i <= 100; i++ {
		registry.ObserveRequest("GET", "/v1/healthz", 200, time.Duration(i)*time.Millisecond)
	}
	summary := registry.Summary()
	if summary.RequestsTotal != 100 || summary.ErrorsTotal != 0 {
		t.Fatalf("summary totals = %+v, want 100 requests / 0 errors", summary)
	}
	if summary.LatencyMSP99 != 99 {
		t.Fatalf("p99 = %v ms, want 99", summary.LatencyMSP99)
	}

	// Fractional milliseconds are rounded to three decimal places, matching
	// the other I2 standard services (1.2346ms -> 1.235ms).
	fractional := New()
	for i := 0; i < 10; i++ {
		fractional.ObserveRequest("GET", "/version", 200, 1234*time.Microsecond+600*time.Nanosecond)
	}
	if got := fractional.Summary().LatencyMSP99; got != 1.235 {
		t.Fatalf("rounded p99 = %v ms, want 1.235", got)
	}
}

func TestSummaryUsesBoundedRollingWindow(t *testing.T) {
	registry := New()
	for i := 0; i < maxLatencySamples; i++ {
		registry.ObserveRequest("GET", "/old", 200, time.Millisecond)
	}
	// The 10001st sample replaces the oldest slot; one slow sample out of
	// 10000 is still below the p99 rank, so p99 remains 1ms.
	registry.ObserveRequest("GET", "/slow", 200, 500*time.Millisecond)
	if got := registry.Summary().LatencyMSP99; got != 1 {
		t.Fatalf("p99 with one slow sample = %v ms, want 1", got)
	}
	// Push 100 slow samples into the window: p99 must move to 500ms.
	for i := 0; i < 100; i++ {
		registry.ObserveRequest("GET", "/slow", 200, 500*time.Millisecond)
	}
	summary := registry.Summary()
	if summary.LatencyMSP99 != 500 {
		t.Fatalf("p99 with 101 slow samples = %v ms, want 500", summary.LatencyMSP99)
	}
	if summary.RequestsTotal != maxLatencySamples+101 {
		t.Fatalf("requests_total = %d, want %d", summary.RequestsTotal, maxLatencySamples+101)
	}
}

func TestMetricsConcurrentObserveSummaryAndRender(t *testing.T) {
	registry := New()
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				status := 200
				if i%7 == 0 {
					status = 400
					registry.ObserveError("GET", "/v1/sessions", "invalid_request", status)
				}
				registry.ObserveRequest("GET", "/v1/sessions", status, time.Duration(i+1)*time.Microsecond)
				_ = registry.Summary()
				var buf bytes.Buffer
				if err := registry.Render(&buf, BuildInfo{Version: fmt.Sprintf("v%d", id), Commit: "test"}); err != nil {
					t.Errorf("Render: %v", err)
				}
			}
		}(worker)
	}
	wg.Wait()
	summary := registry.Summary()
	if summary.RequestsTotal != 800 {
		t.Fatalf("requests_total = %d, want 800", summary.RequestsTotal)
	}
	if summary.ErrorsTotal != 116 {
		t.Fatalf("errors_total = %d, want 116", summary.ErrorsTotal)
	}
}
