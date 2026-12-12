package api

// P19 regressions for idempotency under load: when the request that leads a
// singleflight is cancelled (client timeout or disconnect), it must not poison
// the followers that joined the same flight. Followers with live connections
// retry and either run the handler or replay the winner's response.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// leaderCancelStore cancels the first reservation attempt once released, which
// models the leader's request context being torn down while it is waiting.
type leaderCancelStore struct {
	*memoryIdempotencyStore
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s *leaderCancelStore) Reserve(ctx context.Context, key string, rec IdempotencyRecord) (bool, error) {
	first := false
	s.once.Do(func() { first = true; close(s.entered) })
	if first {
		<-s.release
		return false, ctx.Err()
	}
	return s.memoryIdempotencyStore.Reserve(ctx, key, rec)
}

// watchContext signals when select first evaluates Done, i.e. when a follower
// has joined an in-flight singleflight and is waiting for its leader.
type watchContext struct {
	context.Context
	once  sync.Once
	ready chan struct{}
}

func (c *watchContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.ready) })
	return c.Context.Done()
}

func newWatchContext() *watchContext {
	return &watchContext{Context: context.Background(), ready: make(chan struct{})}
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func idemRequest(key, body string, ctx context.Context) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", key)
	return req.WithContext(ctx)
}

// TestIdempotentFollowerSurvivesLeaderReserveCancel covers a leader that dies
// before it ever reserves the key. The follower must become the new leader
// instead of receiving the cancelled leader's empty response.
func TestIdempotentFollowerSurvivesLeaderReserveCancel(t *testing.T) {
	mem := &leaderCancelStore{
		memoryIdempotencyStore: newMemoryIdempotencyStore(),
		entered:                make(chan struct{}),
		release:                make(chan struct{}),
	}
	srv := New(Deps{Idempotency: mem})

	var calls atomic.Int32
	handler := srv.idempotent(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ses_winner"}`))
	})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderRec := httptest.NewRecorder()
	go handler(leaderRec, idemRequest("leader-cancel", `{"title":"same"}`, leaderCtx))
	waitClosed(t, mem.entered, "leader to reserve")

	followerCtx := newWatchContext()
	followerRec := httptest.NewRecorder()
	followerDone := make(chan struct{})
	go func() {
		handler(followerRec, idemRequest("leader-cancel", `{"title":"same"}`, followerCtx))
		close(followerDone)
	}()
	waitClosed(t, followerCtx.ready, "follower to join the flight")

	cancelLeader()
	close(mem.release)
	waitClosed(t, followerDone, "follower response")

	if followerRec.Code != http.StatusCreated {
		t.Fatalf("follower status = %d, want 201; body=%q", followerRec.Code, followerRec.Body.String())
	}
	if got := followerRec.Body.String(); !strings.Contains(got, "ses_winner") {
		t.Fatalf("follower body = %q, want the winner response", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

// TestIdempotentFollowerSurvivesLeaderHandlerCancel covers a leader whose
// context is cancelled while the handler is already running. The completed
// response is stored, but it must be replayed to the follower rather than
// silently discarded with the dead leader connection.
func TestIdempotentFollowerSurvivesLeaderHandlerCancel(t *testing.T) {
	mem := newMemoryIdempotencyStore()
	srv := New(Deps{Idempotency: mem})

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := srv.idempotent(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ses_winner"}`))
	})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderRec := httptest.NewRecorder()
	go handler(leaderRec, idemRequest("leader-handler-cancel", `{"title":"same"}`, leaderCtx))
	waitClosed(t, started, "leader handler")

	followerCtx := newWatchContext()
	followerRec := httptest.NewRecorder()
	followerDone := make(chan struct{})
	go func() {
		handler(followerRec, idemRequest("leader-handler-cancel", `{"title":"same"}`, followerCtx))
		close(followerDone)
	}()
	waitClosed(t, followerCtx.ready, "follower to join the flight")

	cancelLeader()
	close(release)
	waitClosed(t, followerDone, "follower response")

	if followerRec.Code != http.StatusCreated {
		t.Fatalf("follower status = %d, want 201; body=%q", followerRec.Code, followerRec.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want 1 (follower should replay)", got)
	}
}
