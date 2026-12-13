package main

import (
	"strings"
	"testing"
	"time"
)

// TestStreamTrackerDispatch verifies that dispatch mode ignores the queued
// turn.started event and records only the queued -> running transition, while
// stream mode still gets TTFT and turn completion from the same stream.
func TestStreamTrackerDispatch(t *testing.T) {
	const body = "event: turn.started\n" +
		`data: {"turn_id":"t1","status":"queued"}` + "\n\n" +
		"event: turn.started\n" +
		`data: {"turn_id":"t1","status":"running"}` + "\n\n" +
		"event: message.delta\n" +
		`data: {"turn_id":"t1","text":"tok"}` + "\n\n" +
		"event: turn.finished\n" +
		`data: {"turn_id":"t1","status":"completed"}` + "\n\n"

	tr := newStreamTracker()
	submit := time.Now()
	tr.setSubmit(submit)
	readSSE(strings.NewReader(body), tr)

	if d, ok := tr.dispatchLatency(); !ok || d < 0 {
		t.Fatalf("dispatch latency = %v, ok = %v; want a non-negative duration", d, ok)
	}
	ttft, total, err := tr.result()
	if err != nil {
		t.Fatalf("result error: %v", err)
	}
	if ttft < 0 || total < 0 {
		t.Fatalf("ttft = %v, total = %v; want non-negative", ttft, total)
	}
	if total < ttft {
		t.Fatalf("total = %v < ttft = %v", total, ttft)
	}
	select {
	case <-tr.done:
	default:
		t.Fatal("turn.finished did not close the done channel")
	}
}

// TestStreamTrackerIgnoresQueuedOnly ensures an event stream that never reaches
// running does not fabricate a dispatch sample.
func TestStreamTrackerIgnoresQueuedOnly(t *testing.T) {
	const body = "event: turn.started\n" +
		`data: {"turn_id":"t1","status":"queued"}` + "\n\n"

	tr := newStreamTracker()
	tr.setSubmit(time.Now())
	readSSE(strings.NewReader(body), tr)

	if d, ok := tr.dispatchLatency(); ok {
		t.Fatalf("dispatch latency = %v, ok = true; want ok = false", d)
	}
}

// TestReadSSEMultiLineData keeps the parser honest about concatenated data
// lines; the turn.started payload must still decode.
func TestReadSSEMultiLineData(t *testing.T) {
	const body = "event: turn.started\n" +
		"data: {\"turn_id\":\"t1\",\n" +
		"data: \"status\":\"running\"}\n\n"

	tr := newStreamTracker()
	tr.setSubmit(time.Now())
	readSSE(strings.NewReader(body), tr)

	if _, ok := tr.dispatchLatency(); !ok {
		t.Fatal("multi-line data payload was not tracked as running")
	}
}
