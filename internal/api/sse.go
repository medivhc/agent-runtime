package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/tracing"
)

// sseHistoryLimit is the per-session replay window. It is deliberately small:
// live events are best-effort, and clients that fall further behind should use
// GET /messages?after_seq= to rebuild state from durable rows.
const sseHistoryLimit = 256

type sseEvent struct {
	// ID is a per-session monotonic sequence. It is emitted as the SSE `id:`
	// field and accepted back via Last-Event-ID.
	ID    int64
	Event string
	Data  any
}

type sseSubscriber struct {
	sessionID string
	ch        chan sseEvent
}

type sessionEvents struct {
	nextID int64
	events []sseEvent
}

type eventHub struct {
	mu      sync.Mutex
	nextSub int
	subs    map[int]*sseSubscriber
	history map[string]*sessionEvents
}

func newEventHub() *eventHub {
	return &eventHub{
		subs:    make(map[int]*sseSubscriber),
		history: make(map[string]*sessionEvents),
	}
}

// subscribe registers a live subscriber and returns the buffered events that
// follow afterID. Replay and registration happen under one lock so an event
// published during reconnect is either replayed or delivered live, never lost.
// The bool reports whether the requested afterID fell outside the retained
// window (the client should resync from messages).
func (h *eventHub) subscribe(sessionID string, afterID int64) (<-chan sseEvent, []sseEvent, bool, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()

	id := h.nextSub
	h.nextSub++
	// The live buffer must be at least as large as the replay window. A
	// reconnecting client first drains the replayed events while new events
	// are being published; a 32-slot buffer could drop the tail of a burst
	// that is still present in history, leaving a gap in an otherwise
	// complete reconnect. Events beyond the replay window remain best-effort.
	sub := &sseSubscriber{sessionID: sessionID, ch: make(chan sseEvent, sseHistoryLimit)}
	h.subs[id] = sub

	var (
		replay    []sseEvent
		truncated bool
	)
	if afterID > 0 {
		hist := h.history[sessionID]
		switch {
		case hist == nil:
			truncated = true
		case afterID > hist.nextID:
			// A future ID means the client is ahead of this process (for
			// example after a database restore or a different session).
			// Signal a resync instead of silently waiting for that ID.
			truncated = true
		default:
			if len(hist.events) > 0 && hist.events[0].ID > afterID+1 {
				truncated = true
			}
			for _, ev := range hist.events {
				if ev.ID > afterID {
					replay = append(replay, ev)
				}
			}
		}
	}

	unsubscribe := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(sub.ch)
		}
	}
	return sub.ch, replay, truncated, unsubscribe
}

func (h *eventHub) publish(sessionID string, ev sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	hist := h.history[sessionID]
	if hist == nil {
		hist = &sessionEvents{}
		h.history[sessionID] = hist
	}
	hist.nextID++
	ev.ID = hist.nextID
	hist.events = append(hist.events, ev)
	if len(hist.events) > sseHistoryLimit {
		// Copy into a fresh slice so the retained window does not keep the
		// whole backing array (and evicted payloads) alive.
		hist.events = append([]sseEvent(nil), hist.events[len(hist.events)-sseHistoryLimit:]...)
	}

	for _, sub := range h.subs {
		if sub.sessionID != sessionID {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow client: drop this event rather than blocking a turn.
			// Reconnect with Last-Event-ID replays it from the window. Emit a
			// metric so operators can spot clients that keep falling behind.
			tracing.Event(context.Background(), tracing.LevelWarn, "api.sse.drop",
				tracing.Str("session", sessionID),
				tracing.Int("id", ev.ID),
			)
		}
	}
}

// Publish implements engine.EventSink for live turn events. It never blocks:
// slow subscribers lose events instead of stalling the turn loop.
func (h *eventHub) Publish(sessionID, event string, data map[string]any) {
	h.publish(sessionID, sseEvent{Event: event, Data: data})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := pathID(r)
	if _, err := s.deps.Sessions.Get(r.Context(), sessionID); err != nil {
		s.fail(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "internal_error", "streaming unsupported", false)
		return
	}
	afterID, err := resumeEventID(r)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_request", err.Error(), false)
		return
	}

	ch, replay, truncated, unsubscribe := s.events.subscribe(sessionID, afterID)
	defer unsubscribe()

	// SSE connection lifetime is the one request class whose duration is
	// measured in minutes, not milliseconds. Track subscribe/reconnect and
	// disconnect separately from the generic api.request event so operators
	// can alert on reconnect storms, truncation and slow-client drops.
	start := time.Now()
	replayed := len(replay)
	delivered := 0
	var writeErr error
	tracing.Event(r.Context(), tracing.LevelInfo, "api.sse.subscribe",
		tracing.Str("session", sessionID),
		tracing.Int("after", afterID),
		tracing.Int("replayed", int64(replayed)),
		tracing.Bool("truncated", truncated),
	)
	defer func() {
		level := tracing.LevelInfo
		fields := []tracing.Field{
			tracing.Str("session", sessionID),
			tracing.Int("after", afterID),
			tracing.Int("delivered", int64(delivered)),
			tracing.Int("replayed", int64(replayed)),
			tracing.Dur("dur", time.Since(start)),
		}
		if writeErr != nil {
			level = tracing.LevelWarn
			fields = append(fields, tracing.Err(writeErr))
		}
		tracing.Event(r.Context(), level, "api.sse.disconnect", fields...)
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if truncated {
		w.Header().Set("X-SSE-Replay-Truncated", "true")
	}
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	writeEvent := func(ev sseEvent) error {
		payload, err := json.Marshal(ev.Data)
		if err != nil {
			return nil
		}
		if ev.ID > 0 {
			if _, err := fmt.Fprintf(w, "id: %d\n", ev.ID); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, payload); err != nil {
			return err
		}
		flusher.Flush()
		delivered++
		return nil
	}

	for _, ev := range replay {
		if err := writeEvent(ev); err != nil {
			writeErr = err
			return
		}
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeEvent(ev); err != nil {
				writeErr = err
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				writeErr = err
				return
			}
			flusher.Flush()
		}
	}
}

// resumeEventID reads the standard SSE Last-Event-ID header. The
// after_event_id query parameter is a convenience for curl-based clients that
// cannot set a header when reconnecting.
func resumeEventID(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("after_event_id"))
	}
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0, fmt.Errorf("invalid Last-Event-ID %q", raw)
	}
	return id, nil
}
