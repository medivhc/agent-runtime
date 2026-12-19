package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/metrics"
)

const maxCapturedErrorBody = 8 << 10

// metricsRequest is the outermost API middleware: it records one request
// counter, one latency histogram observation and, for error responses, one
// error classified by the stable error code written in the JSON envelope.
//
// The route label uses the ServeMux pattern (for example
// /v1/sessions/{id}), never the raw path, so session IDs do not explode metric
// cardinality.
func (s *Server) metricsRequest(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &metricsWriter{ResponseWriter: w}
		next(rec, r)

		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		s.metrics.ObserveRequest(r.Method, route, status, time.Since(start))
		if status >= http.StatusBadRequest {
			code := errorCode(rec.body.Bytes())
			if code == "" {
				code = "unknown"
			}
			s.metrics.ObserveError(r.Method, route, code, status)
		}
	}
}

// handleMetrics exposes the in-process registry. It is intentionally outside
// /v1 and unauthenticated so a loopback Prometheus scrape needs no bearer
// token; the server still binds to loopback unless --allow-remote is set.
// The default exposition remains Prometheus text for backward compatibility;
// ?format=json returns the same standard summary fields as JSON.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	switch format {
	case "", "prometheus", "text":
		var buf bytes.Buffer
		if err := s.metrics.Render(&buf, metrics.BuildInfo{
			Version: s.deps.Version,
			Commit:  s.deps.Commit,
		}); err != nil {
			s.writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", false)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	case "json":
		summary := s.metrics.Summary()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		s.writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"status":         "ok",
			"uptime":         s.uptimeSeconds(),
			"version":        s.deps.Version,
			"requests_total": summary.RequestsTotal,
			"errors_total":   summary.ErrorsTotal,
			"latency_ms_p99": summary.LatencyMSP99,
		})
	default:
		s.writeError(w, http.StatusBadRequest, "invalid_request", "format must be json or prometheus", false)
	}
}

type metricsWriter struct {
	http.ResponseWriter
	status  int
	wrote   bool
	capture bool
	body    bytes.Buffer
}

func (w *metricsWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	w.status = code
	w.capture = code >= http.StatusBadRequest
	w.ResponseWriter.WriteHeader(code)
}

func (w *metricsWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.capture && w.body.Len() < maxCapturedErrorBody {
		remaining := maxCapturedErrorBody - w.body.Len()
		if remaining > len(p) {
			remaining = len(p)
		}
		_, _ = w.body.Write(p[:remaining])
	}
	return w.ResponseWriter.Write(p)
}

func (w *metricsWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *metricsWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func errorCode(body []byte) string {
	var envelope errorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	return envelope.Error.Code
}
