// Package api exposes the loopback HTTP/SSE interface.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/auth"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/metrics"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

const defaultMaxBody = 1 << 20

// Audit is the API-facing audit seam: request auditing plus read/verify.
type Audit interface {
	audit.Logger
	audit.Reader
}

// Deps are the API's collaborators.
type Deps struct {
	Engine      *engine.Engine
	Sessions    *session.Manager
	Audit       Audit
	Idempotency IdempotencyStore
	// Token is the legacy single-token credential. Auth, when set, supports
	// multiple client identities and hot rotation.
	Token                string
	Auth                 *auth.Manager
	MaxRequestsPerClient int
	MaxBody              int64
	Version              string
	Commit               string
	BuildDate            string
	SchemaVersion        int
	Now                  func() time.Time
}

// Server is the HTTP API server.
type Server struct {
	deps      Deps
	mux       *http.ServeMux
	events    *eventHub
	metrics   *metrics.Registry
	startedAt time.Time

	quotaMu      sync.Mutex
	clientActive map[string]int

	// idemFlights coalesces identical in-flight idempotent requests in this
	// process. Cross-process correctness comes from the storage reservation.
	idemFlights idemFlights
}

// New builds the API server and registers the DESIGN §8.2 routes.
func New(d Deps) *Server {
	if d.MaxBody <= 0 {
		d.MaxBody = defaultMaxBody
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Version == "" {
		d.Version = "0.8.0-dev"
	}
	s := &Server{
		deps:         d,
		mux:          http.NewServeMux(),
		events:       newEventHub(),
		metrics:      metrics.New(),
		startedAt:    time.Now(),
		clientActive: make(map[string]int),
	}
	if d.Engine != nil {
		d.Engine.SetEventSink(s.events)
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.routeMethods("/v1/healthz", map[string]http.HandlerFunc{
		http.MethodGet: s.handleHealthz,
	})
	s.routeMethods("/v1/version", map[string]http.HandlerFunc{
		http.MethodGet: s.handleVersion,
	})

	s.routeMethods("/v1/sessions", map[string]http.HandlerFunc{
		http.MethodPost: s.idempotent(s.handleCreateSession),
		http.MethodGet:  s.handleListSessions,
	})
	s.routeMethods("/v1/sessions/{id}", map[string]http.HandlerFunc{
		http.MethodGet: s.handleGetSession,
	})
	s.routeMethods("/v1/sessions/{id}/turns", map[string]http.HandlerFunc{
		http.MethodPost: s.idempotent(s.handleSubmitTurn),
		http.MethodGet:  s.handleListTurns,
	})
	s.routeMethods("/v1/sessions/{id}/messages", map[string]http.HandlerFunc{
		http.MethodGet: s.handleListMessages,
	})
	s.routeMethods("/v1/sessions/{id}/events", map[string]http.HandlerFunc{
		http.MethodGet: s.handleEvents,
	})
	s.routeMethods("/v1/sessions/{id}/cancel", map[string]http.HandlerFunc{
		http.MethodPost: s.handleCancel,
	})
	s.routeMethods("/v1/sessions/{id}/complete", map[string]http.HandlerFunc{
		http.MethodPost: s.handleComplete,
	})
	s.routeMethods("/v1/sessions/{id}/audit", map[string]http.HandlerFunc{
		http.MethodGet: s.handleSessionAudit,
	})
	s.routeMethods("/v1/audit/verify", map[string]http.HandlerFunc{
		http.MethodGet: s.handleAuditVerify,
	})

	// Operational metrics are intentionally outside /v1 and unauthenticated:
	// Prometheus scrapes locally and the server binds to loopback by default.
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("/metrics", standardHeadersHandler(s.methodNotAllowed("GET")))

	// Standard fleet integration interfaces (I2): public liveness, version and
	// trace tail endpoints. They are outside /v1 so nexus-ui / watchtower can
	// probe them without an API token. They are counted in /metrics but skip
	// auth, audit and request tracing; /metrics itself is never self-counted.
	s.mux.HandleFunc("GET /healthz", s.metricsRequest("/healthz", s.handleStandardHealthz))
	s.mux.HandleFunc("/healthz", s.metricsRequest("/healthz", standardHeadersHandler(s.methodNotAllowed("GET"))))
	s.mux.HandleFunc("GET /version", s.metricsRequest("/version", s.handleStandardVersion))
	s.mux.HandleFunc("/version", s.metricsRequest("/version", standardHeadersHandler(s.methodNotAllowed("GET"))))
	s.mux.HandleFunc("GET /api/trace/tail", s.metricsRequest("/api/trace/tail", s.handleTraceTail))
	s.mux.HandleFunc("/api/trace/tail", s.metricsRequest("/api/trace/tail", standardHeadersHandler(s.methodNotAllowed("GET"))))

	// Unknown routes still use the unified error envelope and require the same
	// bearer token as every other /v1 endpoint.
	s.mux.HandleFunc("/", s.route("/", s.handleNotFound))
}

// routeMethods registers one handler per allowed method and a method-less
// fallback that returns a JSON 405 with an Allow header. This replaces the
// plain-text responses produced by net/http's ServeMux.
func (s *Server) routeMethods(path string, handlers map[string]http.HandlerFunc) {
	allowed := make([]string, 0, len(handlers))
	for method, h := range handlers {
		s.mux.HandleFunc(method+" "+path, s.route(path, h))
		allowed = append(allowed, method)
	}
	sort.Strings(allowed)
	s.mux.HandleFunc(path, s.route(path, s.methodNotAllowed(strings.Join(allowed, ", "))))
}

func (s *Server) methodNotAllowed(allowed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allowed)
		s.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", false)
	}
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler { return s.mux }

// Serve runs the HTTP server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if ln == nil {
		return errors.New("api: nil listener")
	}
	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
		case <-done:
		}
	}()
	err := srv.Serve(ln)
	close(done)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// route applies the common middleware chain. requestMeta is created outside
// authenticate so the audit middleware can still record unauthenticated
// requests while authenticated requests carry a client identity.
func (s *Server) route(route string, h http.HandlerFunc) http.HandlerFunc {
	return s.metricsRequest(route, s.traceRequest(s.recoverPanic(s.withRequestMeta(
		s.auditRequest(s.authenticate(s.limitClient(s.limitBody(h)))),
	))))
}

// traceRequest starts one span per HTTP request and propagates it through the
// request context. Every downstream event (API, session, engine, tool and
// provider) therefore shares the same trace id, and clients can correlate a
// response with its trace using the X-Trace-Id header. When tracing is
// disabled the span is zero and the header is omitted.
func (s *Server) traceRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, span := tracing.Start(r.Context(), "api.request")
		if id := tracing.SpanTraceID(span); id != "" {
			w.Header().Set("X-Trace-Id", id)
		}
		defer tracing.End(ctx, span)
		next(w, r.WithContext(ctx))
	}
}

type requestMeta struct {
	clientID string
}

type requestMetaKey struct{}

func (s *Server) withRequestMeta(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		meta := &requestMeta{}
		next(w, r.WithContext(context.WithValue(r.Context(), requestMetaKey{}, meta)))
	}
}

func requestMetaFrom(ctx context.Context) *requestMeta {
	meta, _ := ctx.Value(requestMetaKey{}).(*requestMeta)
	return meta
}

// ClientID returns the authenticated client for a request, or the default
// identity when authentication is disabled in tests.
func ClientID(r *http.Request) string {
	if meta := requestMetaFrom(r.Context()); meta != nil && meta.clientID != "" {
		return meta.clientID
	}
	return session.DefaultClientID
}

func (s *Server) recoverPanic(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				tracing.Event(r.Context(), tracing.LevelError, "api.panic",
					tracing.Str("method", r.Method),
					tracing.Str("path", r.URL.Path),
					tracing.Str("panic", fmt.Sprint(v)),
				)
				s.writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", false)
			}
		}()
		next(w, r)
	}
}

func (s *Server) authenticate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		const prefix = "Bearer "
		token := ""
		if strings.HasPrefix(header, prefix) {
			token = strings.TrimSpace(strings.TrimPrefix(header, prefix))
		}

		clientID := ""
		ok := false
		if s.deps.Auth != nil {
			clientID, ok = s.deps.Auth.Authenticate(token)
		} else if token != "" && s.deps.Token != "" &&
			subtle.ConstantTimeCompare([]byte(token), []byte(s.deps.Token)) == 1 {
			clientID, ok = session.DefaultClientID, true
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="agent-runtime"`)
			s.writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token", false)
			return
		}
		if meta := requestMetaFrom(r.Context()); meta != nil {
			meta.clientID = clientID
		}
		next(w, r)
	}
}

// limitClient applies the per-client in-flight request quota. It runs after
// authentication so the identity cannot be spoofed with a header. SSE streams
// hold a slot for the lifetime of the connection.
func (s *Server) limitClient(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := s.deps.MaxRequestsPerClient
		if limit <= 0 {
			next(w, r)
			return
		}
		clientID := ClientID(r)

		s.quotaMu.Lock()
		if s.clientActive[clientID] >= limit {
			active := s.clientActive[clientID]
			s.quotaMu.Unlock()
			w.Header().Set("Retry-After", "1")
			w.Header().Set("X-Client-Limit", strconv.Itoa(limit))
			s.writeError(w, http.StatusTooManyRequests, "client_quota_exceeded",
				fmt.Sprintf("client %q has %d in-flight requests (limit %d)", clientID, active, limit), true)
			return
		}
		s.clientActive[clientID]++
		s.quotaMu.Unlock()

		defer func() {
			s.quotaMu.Lock()
			if s.clientActive[clientID] <= 1 {
				delete(s.clientActive, clientID)
			} else {
				s.clientActive[clientID]--
			}
			s.quotaMu.Unlock()
		}()
		next(w, r)
	}
}

func (s *Server) limitBody(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.deps.MaxBody)
		}
		next(w, r)
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wrote {
		return
	}
	r.wrote = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) auditRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		clientID := ""
		if meta := requestMetaFrom(r.Context()); meta != nil {
			clientID = meta.clientID
		}
		traceID := tracing.TraceID(r.Context())
		level := tracing.LevelInfo
		outcome := "ok"
		switch {
		case status >= 500:
			level = tracing.LevelError
			outcome = "error"
		case status >= 400:
			level = tracing.LevelWarn
			outcome = "error"
		}
		fields := []tracing.Field{
			tracing.Str("method", r.Method),
			tracing.Str("path", r.URL.Path),
			tracing.Int("status", int64(status)),
			tracing.Dur("dur", time.Since(start)),
		}
		if clientID != "" {
			fields = append(fields, tracing.Str("client", clientID))
		}
		tracing.Event(r.Context(), level, "api.request", fields...)

		if s.deps.Audit == nil {
			return
		}
		detail := map[string]any{"status": status}
		if clientID != "" {
			detail["client_id"] = clientID
		}
		if traceID != "" {
			detail["trace_id"] = traceID
		}
		detailJSON, _ := json.Marshal(detail)
		_ = s.deps.Audit.Emit(context.WithoutCancel(r.Context()), audit.Event{
			Time:    s.now(),
			Actor:   "api",
			Action:  "api.request",
			Outcome: outcome,
			Target:  r.Method + " " + r.URL.Path,
			Detail:  detailJSON,
		})
	}
}

func (s *Server) now() time.Time {
	if s.deps.Now != nil {
		return s.deps.Now().UTC()
	}
	return time.Now().UTC()
}

// audit emits one API-layer event with a detached context so a client
// disconnect cannot drop the record.
func (s *Server) audit(r *http.Request, ev audit.Event) {
	if s.deps.Audit == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = s.now()
	}
	if id := tracing.TraceID(r.Context()); id != "" {
		ev.Detail = detailWithTraceID(ev.Detail, id)
	}
	_ = s.deps.Audit.Emit(context.WithoutCancel(r.Context()), ev)
}

// detailWithTraceID merges trace_id into a JSON object detail without dropping
// the action-specific fields. Non-object details are wrapped so the link to the
// trace is never lost.
func detailWithTraceID(detail json.RawMessage, traceID string) json.RawMessage {
	fields := map[string]any{}
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &fields); err != nil || fields == nil {
			fields = map[string]any{"detail": string(detail)}
		}
	}
	if _, ok := fields["trace_id"]; !ok {
		fields["trace_id"] = traceID
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		return detail
	}
	return merged
}

func jsonDetail(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (s *Server) writeError(w http.ResponseWriter, status int, code, message string, retryable bool) {
	s.writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message, Retryable: retryable}})
}

var errBadRequest = errors.New("api: bad request")

func decodeStrict(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return err
		}
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("%w: multiple JSON values", errBadRequest)
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return err
		}
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return nil
}

// fail maps domain errors to the unified HTTP error contract.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	switch {
	case err == nil:
		s.writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", false)
	case errors.As(err, &maxErr):
		s.writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large", false)
	case errors.Is(err, errBadRequest):
		s.writeError(w, http.StatusBadRequest, "invalid_request", trimBadRequest(err), false)
	case errors.Is(err, session.ErrSessionNotFound), errors.Is(err, store.ErrNotFound):
		s.writeError(w, http.StatusNotFound, "session_not_found", "session not found", false)
	case errors.Is(err, session.ErrTurnNotFound):
		s.writeError(w, http.StatusNotFound, "turn_not_found", "turn not found", false)
	case errors.Is(err, session.ErrInvalidArgument),
		errors.Is(err, session.ErrInvalidStatus),
		errors.Is(err, session.ErrInvalidTurnStatus),
		errors.Is(err, session.ErrInvalidTransition):
		s.writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), false)
	case errors.Is(err, session.ErrSessionTerminal):
		s.writeError(w, http.StatusConflict, "session_terminal", err.Error(), false)
	case errors.Is(err, session.ErrQueueFull):
		s.writeError(w, http.StatusConflict, "queue_full", err.Error(), false)
	case errors.Is(err, context.DeadlineExceeded):
		s.writeError(w, http.StatusServiceUnavailable, "unavailable", "request timed out", true)
	default:
		s.writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", false)
	}
}

func trimBadRequest(err error) string {
	msg := strings.TrimPrefix(err.Error(), errBadRequest.Error()+": ")
	if msg == "" {
		return "invalid request"
	}
	return msg
}

func pathID(r *http.Request) string { return r.PathValue("id") }

func queryInt(r *http.Request, name string, def int) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%w: %s must be an integer", errBadRequest, name)
	}
	return v, nil
}

func queryInt64(r *http.Request, name string, def int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s must be an integer", errBadRequest, name)
	}
	return v, nil
}
