package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/store"
)

const (
	idempotencyTTL  = 24 * time.Hour
	idempotencyPoll = 2 * time.Millisecond
)

// IdempotencyRecord is the stored first response for an Idempotency-Key.
//
// Pending is true between the storage reservation and the completion of the
// first request. A pending record carries no response yet; concurrent callers
// with the same request wait for it to become complete.
type IdempotencyRecord struct {
	Method      string
	Path        string
	RequestHash string
	StatusCode  int
	Body        []byte
	CreatedAt   time.Time
	ExpiresAt   time.Time
	Pending     bool
}

// IdempotencyStore persists first responses. SQLiteStore is the production
// implementation; tests may use an in-memory implementation.
//
// Reserve is the cross-process correctness point: it atomically claims an
// unused or expired key by inserting a pending row. Complete fills in the
// winner's response; Release removes a pending row when the handler failed.
type IdempotencyStore interface {
	Get(ctx context.Context, key string) (IdempotencyRecord, bool, error)
	Reserve(ctx context.Context, key string, rec IdempotencyRecord) (bool, error)
	Complete(ctx context.Context, key string, rec IdempotencyRecord) (bool, error)
	Release(ctx context.Context, key string, rec IdempotencyRecord) error
	Delete(ctx context.Context, key string) error
}

type sqlIdempotencyStore struct {
	st *store.Store
}

// NewIdempotencyStore adapts *store.Store to the API idempotency seam.
func NewIdempotencyStore(st *store.Store) IdempotencyStore {
	return &sqlIdempotencyStore{st: st}
}

func (s *sqlIdempotencyStore) Get(ctx context.Context, key string) (IdempotencyRecord, bool, error) {
	row, err := s.st.GetIdempotency(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return IdempotencyRecord{}, false, nil
	}
	if err != nil {
		return IdempotencyRecord{}, false, err
	}
	created, err := store.ParseTime(row.CreatedAt)
	if err != nil {
		return IdempotencyRecord{}, false, err
	}
	expires, err := store.ParseTime(row.ExpiresAt)
	if err != nil {
		return IdempotencyRecord{}, false, err
	}
	return IdempotencyRecord{
		Method:      row.Method,
		Path:        row.Path,
		RequestHash: row.RequestHash,
		StatusCode:  row.ResponseCode,
		Body:        []byte(row.ResponseBody),
		CreatedAt:   created,
		ExpiresAt:   expires,
		Pending:     row.State == store.IdempotencyPending,
	}, true, nil
}

func (s *sqlIdempotencyStore) Reserve(ctx context.Context, key string, rec IdempotencyRecord) (bool, error) {
	return s.st.ReserveIdempotency(ctx, store.IdempotencyRow{
		Key:         key,
		Method:      rec.Method,
		Path:        rec.Path,
		RequestHash: rec.RequestHash,
		CreatedAt:   store.FormatTime(rec.CreatedAt),
		ExpiresAt:   store.FormatTime(rec.ExpiresAt),
	})
}

func (s *sqlIdempotencyStore) Complete(ctx context.Context, key string, rec IdempotencyRecord) (bool, error) {
	return s.st.CompleteIdempotency(ctx, store.IdempotencyRow{
		Key:          key,
		Method:       rec.Method,
		Path:         rec.Path,
		RequestHash:  rec.RequestHash,
		ResponseCode: rec.StatusCode,
		ResponseBody: string(rec.Body),
		CreatedAt:    store.FormatTime(rec.CreatedAt),
		ExpiresAt:    store.FormatTime(rec.ExpiresAt),
	})
}

func (s *sqlIdempotencyStore) Release(ctx context.Context, key string, rec IdempotencyRecord) error {
	return s.st.ReleaseIdempotency(ctx, store.IdempotencyRow{
		Key:         key,
		Method:      rec.Method,
		Path:        rec.Path,
		RequestHash: rec.RequestHash,
		CreatedAt:   store.FormatTime(rec.CreatedAt),
		ExpiresAt:   store.FormatTime(rec.ExpiresAt),
	})
}

func (s *sqlIdempotencyStore) Delete(ctx context.Context, key string) error {
	return s.st.DeleteIdempotency(ctx, key)
}

// idemFlights coalesces identical in-flight requests within one process.
//
// This is only a fast path. Correctness across processes comes from the
// storage reservation in IdempotencyStore.Reserve, so the group can be a
// simple map with no expiry or reference counting.
type idemFlights struct {
	mu sync.Mutex
	m  map[string]*idemFlight
}

type idemFlight struct {
	done chan struct{}
	res  idemResult
}

// do runs fn once for a flight key and returns the shared result to every
// caller that joined while it was running. The bool reports whether this
// caller joined an existing flight.
func (g *idemFlights) do(ctx context.Context, key string, fn func() idemResult) (res idemResult, joined bool) {
	g.mu.Lock()
	if f, ok := g.m[key]; ok {
		g.mu.Unlock()
		select {
		case <-f.done:
			return f.res, true
		case <-ctx.Done():
			return idemResult{silent: true}, true
		}
	}
	f := &idemFlight{done: make(chan struct{})}
	if g.m == nil {
		g.m = make(map[string]*idemFlight)
	}
	g.m[key] = f
	g.mu.Unlock()

	completed := false
	defer func() {
		g.mu.Lock()
		delete(g.m, key)
		if completed {
			f.res = res
		} else {
			// The handler panicked. Wake waiters with an error instead of
			// leaving them blocked until their request context expires.
			f.res = idemErrResult(errors.New("idempotency handler panicked"))
		}
		close(f.done)
		g.mu.Unlock()
	}()

	res = fn()
	completed = true
	return res, false
}

type idemResult struct {
	header http.Header
	status int
	body   []byte
	err    error
	silent bool
}

type captureWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (w *captureWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *captureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *captureWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.buf.Write(b)
}

func (w *captureWriter) Flush() {}

func (s *Server) idempotent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || s.deps.Idempotency == nil {
			next(w, r)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			s.fail(w, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		hash := requestHash(body)

		// Only identical requests share a flight. Different bodies for the
		// same key must reach the storage reservation, which decides the 409
		// without running a second handler.
		flightKey := key + "\x00" + r.Method + "\x00" + r.URL.Path + "\x00" + hash
		for {
			res, _ := s.idemFlights.do(r.Context(), flightKey, func() idemResult {
				out := s.serveIdempotent(r, key, hash, next)
				if r.Context().Err() != nil {
					// The request that led this flight went away (client
					// disconnect or timeout). Its aborted response must not
					// be shared with followers whose connections are still
					// healthy; mark it silent so they retry as a new leader.
					return idemResult{silent: true}
				}
				return out
			})
			if res.silent && r.Context().Err() == nil {
				// We joined a flight whose leader was cancelled. Retry
				// instead of returning an empty 200 to a live caller.
				continue
			}
			// Joined callers still get the normal api.request audit event. Do
			// not emit an idempotency.replay event per follower: that would
			// serialize N SQLite writes and give back the singleflight
			// latency win. Callers that find an already-completed record
			// outside the flight still audit the replay in serveIdempotent.
			s.writeIdemResult(w, res)
			return
		}
	}
}

// serveIdempotent is the leader path for one request. It either replays a
// completed record, waits for another process's pending reservation, or wins
// the reservation and runs the handler exactly once.
func (s *Server) serveIdempotent(r *http.Request, key, hash string, next http.HandlerFunc) idemResult {
	ctx := r.Context()
	for {
		rec, found, err := s.deps.Idempotency.Get(ctx, key)
		if err != nil {
			return idemErrResult(err)
		}
		if found && !s.now().After(rec.ExpiresAt) {
			if !sameRequest(rec, r, hash) {
				return s.idemConflictResult()
			}
			if rec.Pending {
				rec, found, err = s.waitForIdempotency(ctx, key, r, hash)
				if err != nil {
					return idemErrResult(err)
				}
				if !found {
					// The pending reservation disappeared (the winner
					// failed); loop and try to reserve it ourselves.
					continue
				}
				if !sameRequest(rec, r, hash) {
					return s.idemConflictResult()
				}
			}
			s.auditReplay(r, rec)
			return replayResult(rec)
		}

		now := s.now()
		reservation := IdempotencyRecord{
			Method:      r.Method,
			Path:        r.URL.Path,
			RequestHash: hash,
			CreatedAt:   now,
			ExpiresAt:   now.Add(idempotencyTTL),
			Pending:     true,
		}
		won, err := s.deps.Idempotency.Reserve(ctx, key, reservation)
		if err != nil {
			return idemErrResult(err)
		}
		if !won {
			// Another caller (possibly in another process) reserved the key
			// between our Get and Reserve. Re-read and wait or replay.
			continue
		}

		cap := &captureWriter{}
		next(cap, r)
		status := cap.status
		if status == 0 {
			status = http.StatusOK
		}

		// Finalize even if the caller disconnected: a pending reservation left
		// behind would block every retry with the same key until it expires.
		finalizeCtx := context.WithoutCancel(ctx)

		if status >= http.StatusInternalServerError {
			// Match the pre-P17 behaviour: 5xx responses are not stored, so
			// release the reservation and let a retry run the handler.
			_ = s.deps.Idempotency.Release(finalizeCtx, key, reservation)
			return resultFromCapture(cap)
		}

		out := IdempotencyRecord{
			Method:      r.Method,
			Path:        r.URL.Path,
			RequestHash: hash,
			StatusCode:  status,
			Body:        append([]byte(nil), cap.buf.Bytes()...),
			CreatedAt:   now,
			ExpiresAt:   now.Add(idempotencyTTL),
		}
		ok, err := s.deps.Idempotency.Complete(finalizeCtx, key, out)
		if err != nil {
			return idemErrResult(err)
		}
		if !ok {
			// The reservation was replaced while the handler ran. Prefer an
			// already-completed identical response if one exists.
			existing, found, getErr := s.deps.Idempotency.Get(finalizeCtx, key)
			if getErr != nil {
				return idemErrResult(getErr)
			}
			if found && !existing.Pending && sameRequest(existing, r, hash) {
				s.auditReplay(r, existing)
				return replayResult(existing)
			}
			return idemErrResult(errors.New("idempotency reservation lost"))
		}

		return resultFromCapture(cap)
	}
}

// waitForIdempotency polls until a pending reservation becomes complete, is
// released, or expires. A different request hash returns immediately so the
// caller can produce 409 without waiting for the winner.
func (s *Server) waitForIdempotency(ctx context.Context, key string, r *http.Request, hash string) (IdempotencyRecord, bool, error) {
	timer := time.NewTimer(idempotencyPoll)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return IdempotencyRecord{}, false, ctx.Err()
		case <-timer.C:
		}

		rec, found, err := s.deps.Idempotency.Get(ctx, key)
		if err != nil {
			return IdempotencyRecord{}, false, err
		}
		if !found || s.now().After(rec.ExpiresAt) {
			return IdempotencyRecord{}, false, nil
		}
		if rec.Pending && sameRequest(rec, r, hash) {
			timer.Reset(idempotencyPoll)
			continue
		}
		return rec, true, nil
	}
}

func (s *Server) writeIdemResult(w http.ResponseWriter, res idemResult) {
	if res.silent {
		return
	}
	if res.err != nil {
		s.fail(w, res.err)
		return
	}
	for k, values := range res.header {
		w.Header()[k] = append([]string(nil), values...)
	}
	status := res.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if len(res.body) > 0 {
		_, _ = w.Write(res.body)
	}
}

func resultFromCapture(cap *captureWriter) idemResult {
	status := cap.status
	if status == 0 {
		status = http.StatusOK
	}
	header := make(http.Header, len(cap.header))
	for k, values := range cap.header {
		header[k] = append([]string(nil), values...)
	}
	return idemResult{
		header: header,
		status: status,
		body:   append([]byte(nil), cap.buf.Bytes()...),
	}
}

func replayResult(rec IdempotencyRecord) idemResult {
	return idemResult{
		header: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		status: rec.StatusCode,
		body:   append([]byte(nil), rec.Body...),
	}
}

func (s *Server) idemConflictResult() idemResult {
	cap := &captureWriter{}
	s.writeError(cap, http.StatusConflict, "idempotency_conflict",
		"Idempotency-Key was reused with a different request", false)
	return resultFromCapture(cap)
}

func idemErrResult(err error) idemResult {
	if errors.Is(err, context.Canceled) {
		return idemResult{silent: true}
	}
	return idemResult{err: err}
}

func requestHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func sameRequest(rec IdempotencyRecord, r *http.Request, hash string) bool {
	return rec.Method == r.Method && rec.Path == r.URL.Path && rec.RequestHash == hash
}

func (s *Server) auditReplay(r *http.Request, rec IdempotencyRecord) {
	s.audit(r, audit.Event{
		Actor:   "api",
		Action:  "idempotency.replay",
		Outcome: "ok",
		Target:  r.Method + " " + r.URL.Path,
		Detail:  jsonDetail(map[string]any{"status": rec.StatusCode}),
	})
}
