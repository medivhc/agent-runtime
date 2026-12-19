package api

import (
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

const (
	defaultTraceTailLines = 200
	maxTraceTailLines     = 5000
)

func (s *Server) uptimeSeconds() float64 {
	seconds := time.Since(s.startedAt).Seconds()
	if seconds < 0 {
		return 0
	}
	return math.Round(seconds*1000) / 1000
}

// standardHeaders marks public I2 responses as machine-consumed, uncached and
// non-sniffable. It is applied before error writing too so 405/400 responses
// have the same hardening headers as successful responses.
func standardHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func standardHeadersHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		standardHeaders(w)
		next(w, r)
	}
}

// handleStandardHealthz is the public I2 liveness endpoint. It does not query
// storage or the engine, matching /v1/healthz semantics.
func (s *Server) handleStandardHealthz(w http.ResponseWriter, r *http.Request) {
	standardHeaders(w)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"status":  "ok",
		"uptime":  s.uptimeSeconds(),
		"version": s.deps.Version,
	})
}

// handleStandardVersion is the public I2 version-discovery endpoint.
func (s *Server) handleStandardVersion(w http.ResponseWriter, r *http.Request) {
	standardHeaders(w)
	s.writeJSON(w, http.StatusOK, map[string]any{"version": s.deps.Version})
}

// handleTraceTail serves the tail of tracekit NDJSON segments as text/plain.
// lines (or limit) defaults to 200 and accepts 1..5000. When tracing is off
// the response is still 200 text/plain with an empty body.
func (s *Server) handleTraceTail(w http.ResponseWriter, r *http.Request) {
	standardHeaders(w)
	raw := strings.TrimSpace(r.URL.Query().Get("lines"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("limit"))
	}
	if raw == "" {
		raw = strconv.Itoa(defaultTraceTailLines)
	}
	lines, err := strconv.Atoi(raw)
	if err != nil || lines < 1 || lines > maxTraceTailLines {
		s.writeError(w, http.StatusBadRequest, "invalid_request", "lines must be an integer between 1 and 5000", false)
		return
	}
	text := tracing.Tail(lines)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, text)
}
