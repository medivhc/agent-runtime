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

const idempotencyTTL = 24 * time.Hour

// IdempotencyRecord is the stored first response for an Idempotency-Key.
type IdempotencyRecord struct {
	Method      string
	Path        string
	RequestHash string
	StatusCode  int
	Body        []byte
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// IdempotencyStore persists first responses. SQLiteStore is the production
// implementation; tests may use an in-memory implementation.
type IdempotencyStore interface {
	Get(ctx context.Context, key string) (IdempotencyRecord, bool, error)
	Put(ctx context.Context, key string, rec IdempotencyRecord) (bool, error)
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
	}, true, nil
}

func (s *sqlIdempotencyStore) Put(ctx context.Context, key string, rec IdempotencyRecord) (bool, error) {
	return s.st.PutIdempotency(ctx, store.IdempotencyRow{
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

func (s *sqlIdempotencyStore) Delete(ctx context.Context, key string) error {
	return s.st.DeleteIdempotency(ctx, key)
}

// keyGate serializes work for one Idempotency-Key within a process.
//
// Without it, concurrent callers can all Get a miss, all run the handler (and
// create a session), and only one Put wins. The losers replay the winner's
// response, so callers cannot see the duplicate side effects.
//
// Entries are reference counted and removed when the last caller leaves, so
// the map does not grow with the number of keys ever seen. Multi-process
// deployments still need a database-level reservation; the supported
// deployment uses one server process per SQLite database.
type keyGate struct {
	mu sync.Mutex
	m  map[string]*keyGateEntry
}

type keyGateEntry struct {
	token chan struct{}
	refs  int
}

// acquire blocks until the key is free or ctx is cancelled. The returned
// release function must be called exactly once.
func (g *keyGate) acquire(ctx context.Context, key string) (func(), error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = make(map[string]*keyGateEntry)
	}
	e := g.m[key]
	if e == nil {
		e = &keyGateEntry{token: make(chan struct{}, 1)}
		e.token <- struct{}{}
		g.m[key] = e
	}
	e.refs++
	g.mu.Unlock()

	dropRef := func() {
		g.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(g.m, key)
		}
		g.mu.Unlock()
	}

	select {
	case <-ctx.Done():
		dropRef()
		return nil, ctx.Err()
	case <-e.token:
		return func() {
			e.token <- struct{}{}
			dropRef()
		}, nil
	}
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

		release, err := s.idemGates.acquire(r.Context(), key)
		if err != nil {
			// The caller went away while waiting for an in-flight request with
			// the same key; there is no response left to write.
			return
		}
		defer release()

		now := s.now()
		rec, found, err := s.deps.Idempotency.Get(r.Context(), key)
		if err != nil {
			s.fail(w, err)
			return
		}
		if found {
			if now.After(rec.ExpiresAt) {
				if err := s.deps.Idempotency.Delete(r.Context(), key); err != nil {
					s.fail(w, err)
					return
				}
			} else {
				if !sameRequest(rec, r, hash) {
					s.writeError(w, http.StatusConflict, "idempotency_conflict",
						"Idempotency-Key was reused with a different request", false)
					return
				}
				s.auditReplay(r, rec)
				s.replay(w, rec)
				return
			}
		}

		cap := &captureWriter{}
		next(cap, r)
		status := cap.status
		if status == 0 {
			status = http.StatusOK
		}

		if status < http.StatusInternalServerError {
			out := IdempotencyRecord{
				Method:      r.Method,
				Path:        r.URL.Path,
				RequestHash: hash,
				StatusCode:  status,
				Body:        append([]byte(nil), cap.buf.Bytes()...),
				CreatedAt:   now,
				ExpiresAt:   now.Add(idempotencyTTL),
			}
			won, err := s.deps.Idempotency.Put(r.Context(), key, out)
			if err != nil {
				s.fail(w, err)
				return
			}
			if !won {
				existing, ok, err := s.deps.Idempotency.Get(r.Context(), key)
				if err != nil {
					s.fail(w, err)
					return
				}
				if ok {
					if !sameRequest(existing, r, hash) {
						s.writeError(w, http.StatusConflict, "idempotency_conflict",
							"Idempotency-Key was reused with a different request", false)
						return
					}
					s.auditReplay(r, existing)
					s.replay(w, existing)
					return
				}
			}
		}

		for k, values := range cap.header {
			w.Header()[k] = append([]string(nil), values...)
		}
		w.WriteHeader(status)
		_, _ = w.Write(cap.buf.Bytes())
	}
}

func requestHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func sameRequest(rec IdempotencyRecord, r *http.Request, hash string) bool {
	return rec.Method == r.Method && rec.Path == r.URL.Path && rec.RequestHash == hash
}

func (s *Server) replay(w http.ResponseWriter, rec IdempotencyRecord) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(rec.StatusCode)
	_, _ = w.Write(rec.Body)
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
