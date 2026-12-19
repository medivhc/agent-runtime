package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseStatmRSS(t *testing.T) {
	got, err := parseStatmRSS([]byte("1000 250 10 0 0 0 0\n"), 4096)
	if err != nil {
		t.Fatalf("parseStatmRSS: %v", err)
	}
	if want := uint64(250 * 4096); got != want {
		t.Fatalf("RSS = %d, want %d", got, want)
	}
	for _, bad := range []string{"", "1", "1 nope", "1 -2"} {
		if _, err := parseStatmRSS([]byte(bad), 4096); err == nil {
			t.Errorf("parseStatmRSS(%q) succeeded, want error", bad)
		}
	}
}

func TestPercentile(t *testing.T) {
	vals := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	cases := map[float64]float64{
		0: 1, 50: 5, 95: 10, 99: 10, 100: 10,
	}
	for p, want := range cases {
		if got := percentile(vals, p); got != want {
			t.Errorf("percentile(%v) = %v, want %v", p, got, want)
		}
	}
	if got := percentile(nil, 50); got != 0 {
		t.Errorf("percentile(nil) = %v, want 0", got)
	}
}

func basePassReport() *Report {
	return &Report{
		Result: "fail",
		Config: map[string]any{"tools": true},
		Summary: Summary{
			TargetTurns:         10,
			TurnsCompleted:      10,
			SessionsCreated:     2,
			SessionsCompleted:   2,
			WorkspacesVerified:  2,
			HealthChecks:        5,
			StandardEndpointsOK: true,
			StandardDetail:      "ok",
			AuditVerifyOK:       true,
			AuditDetail:         "ok",
			GracefulShutdown:    true,
			RSSSupported:        true,
			RSSPeakBytes:        100,
			RSSBaselineBytes:    50,
			RSSGrowthBytes:      10,
			WALMaxBytes:         100,
		},
		Thresholds: Thresholds{
			MaxRSSMB:          1,
			MaxRSSGrowthMB:    1,
			MaxWALMB:          1,
			WarmupMS:          5000,
			ShutdownTimeoutMS: 10000,
		},
	}
}

func TestEvaluatePassAndFailures(t *testing.T) {
	rep := basePassReport()
	evaluate(rep)
	if rep.Result != "pass" {
		t.Fatalf("baseline result = %q, checks=%+v", rep.Result, rep.Checks)
	}

	cases := []struct {
		name   string
		mutate func(*Report)
		check  string
	}{
		{"short turns", func(r *Report) { r.Summary.TurnsCompleted = 9 }, "turns"},
		{"failures", func(r *Report) { r.FailureCount = 1 }, "failures"},
		{"sessions incomplete", func(r *Report) { r.Summary.SessionsCompleted = 1 }, "sessions"},
		{"workspace mismatch", func(r *Report) { r.Summary.WorkspacesVerified = 1 }, "workspace_tools"},
		{"health failure", func(r *Report) { r.Summary.HealthFailures = 1 }, "health"},
		{"standard endpoints", func(r *Report) { r.Summary.StandardEndpointsOK = false }, "standard_endpoints"},
		{"audit failure", func(r *Report) { r.Summary.AuditVerifyOK = false }, "audit_verify"},
		{"rss peak", func(r *Report) { r.Summary.RSSPeakBytes = mebibyte + 1 }, "rss_peak"},
		{"rss growth", func(r *Report) { r.Summary.RSSGrowthBytes = mebibyte + 1 }, "rss_growth"},
		{"wal", func(r *Report) { r.Summary.WALMaxBytes = mebibyte + 1 }, "wal_size"},
		{"shutdown", func(r *Report) { r.Summary.GracefulShutdown = false }, "graceful_shutdown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := basePassReport()
			tc.mutate(rep)
			evaluate(rep)
			if rep.Result != "fail" {
				t.Fatalf("result = %q, want fail", rep.Result)
			}
			found := false
			for _, c := range rep.Checks {
				if c.Name == tc.check {
					found = true
					if c.OK {
						t.Errorf("check %s passed, want fail", tc.check)
					}
				}
			}
			if !found {
				t.Errorf("check %s not found in %+v", tc.check, rep.Checks)
			}
		})
	}
}

func TestFillResourceSummaryWarmup(t *testing.T) {
	samples := []Sample{
		{AtMS: 0, RSSBytes: 10, DBBytes: 1, WALBytes: 5},
		{AtMS: 1000, RSSBytes: 30, DBBytes: 2, WALBytes: 7},
		{AtMS: 2000, RSSBytes: 20, DBBytes: 3, WALBytes: 6},
		{AtMS: 3000, RSSBytes: 40, DBBytes: 4, WALBytes: 8},
	}
	var sum Summary
	fillResourceSummary(&sum, samples, 2000_000_000) // 2s
	if !sum.RSSSupported {
		t.Fatal("RSSSupported = false, want true")
	}
	if sum.RSSInitialBytes != 10 || sum.RSSBaselineBytes != 20 ||
		sum.RSSPeakBytes != 40 || sum.RSSFinalBytes != 40 || sum.RSSGrowthBytes != 20 {
		t.Fatalf("unexpected RSS summary: %+v", sum)
	}
	if sum.DBMaxBytes != 4 || sum.DBFinalBytes != 4 ||
		sum.WALMaxBytes != 8 || sum.WALFinalBytes != 8 {
		t.Fatalf("unexpected storage summary: %+v", sum)
	}

	// A run that ends before warmup falls back to the first sample as baseline.
	short := []Sample{{AtMS: 0, RSSBytes: 10}, {AtMS: 500, RSSBytes: 15}}
	var shortSum Summary
	fillResourceSummary(&shortSum, short, 5_000_000_000)
	if shortSum.RSSBaselineBytes != 10 || shortSum.RSSGrowthBytes != 5 {
		t.Fatalf("short-run summary = %+v, want baseline=10 growth=5", shortSum)
	}
}

func TestSoakMockToolThenFinal(t *testing.T) {
	mock := newSoakMock(0, true)

	do := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		rr := httptest.NewRecorder()
		mock.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
		}
		return rr
	}

	first := do(`{"stream":true,"messages":[{"role":"user"}]}`).Body.String()
	if !strings.Contains(first, `"tool_calls"`) || !strings.Contains(first, `write_file`) ||
		!strings.Contains(first, "data: [DONE]") {
		t.Fatalf("first provider response missing tool call: %s", first)
	}
	second := do(`{"stream":true,"messages":[{"role":"user"},{"role":"assistant"},{"role":"tool"}]}`).Body.String()
	if strings.Contains(second, `"tool_calls"`) || strings.Contains(second, `write_file`) {
		t.Fatalf("second provider response unexpectedly asks for a tool: %s", second)
	}
	if !strings.Contains(second, `"content":"soak "`) ||
		!strings.Contains(second, `"finish_reason":"stop"`) ||
		!strings.Contains(second, "data: [DONE]") {
		t.Fatalf("second provider response missing final text: %s", second)
	}
	if mock.requests.Load() != 2 || mock.toolCalls.Load() != 1 {
		t.Fatalf("requests=%d toolCalls=%d, want 2/1", mock.requests.Load(), mock.toolCalls.Load())
	}

	// -tools=false must stream text without any tool call.
	textOnly := newSoakMock(0, false)
	rr := httptest.NewRecorder()
	textOnly.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		bytes.NewBufferString(`{"stream":true,"messages":[{"role":"user"}]}`)))
	if strings.Contains(rr.Body.String(), `"tool_calls"`) ||
		!strings.Contains(rr.Body.String(), `"finish_reason":"stop"`) {
		t.Fatalf("text-only response = %s", rr.Body.String())
	}
}

func TestRenderMarkdownContainsChecks(t *testing.T) {
	rep := basePassReport()
	evaluate(rep)
	md := renderMarkdown(rep)
	for _, want := range []string{"# agent-runtime soak report", "**PASS**", "| turns | PASS |", "graceful_shutdown"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
}
