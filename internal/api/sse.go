package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type sseEvent struct {
	Event string
	Data  any
}

type sseSubscriber struct {
	sessionID string
	ch        chan sseEvent
}

type eventHub struct {
	mu     sync.Mutex
	nextID int
	subs   map[int]*sseSubscriber
}

func newEventHub() *eventHub {
	return &eventHub{subs: make(map[int]*sseSubscriber)}
}

func (h *eventHub) subscribe(sessionID string) (<-chan sseEvent, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.nextID
	h.nextID++
	sub := &sseSubscriber{sessionID: sessionID, ch: make(chan sseEvent, 32)}
	h.subs[id] = sub
	return sub.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(sub.ch)
		}
	}
}

func (h *eventHub) publish(sessionID string, ev sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sub := range h.subs {
		if sub.sessionID != sessionID {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow client: drop this event rather than blocking a turn.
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

	ch, unsubscribe := s.events.subscribe(sessionID)
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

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
			payload, err := json.Marshal(ev.Data)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, payload); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
