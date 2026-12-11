package session

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// memRepo is an in-memory Repository used to test the manager independently of
// SQLite. It mirrors the invariants of the SQL implementation.
type memRepo struct {
	mu       sync.Mutex
	sessions map[string]*Session
	turns    map[string]*Turn
	order    map[string][]string // session id -> turn ids
	messages map[string][]domain.Message
	running  map[string]string // session id -> running turn id
}

func newMemRepo() *memRepo {
	return &memRepo{
		sessions: make(map[string]*Session),
		turns:    make(map[string]*Turn),
		order:    make(map[string][]string),
		messages: make(map[string][]domain.Message),
		running:  make(map[string]string),
	}
}

func cloneSession(s *Session) *Session {
	c := *s
	if s.Metadata != nil {
		c.Metadata = make(map[string]any, len(s.Metadata))
		for k, v := range s.Metadata {
			c.Metadata[k] = v
		}
	}
	return &c
}

func cloneTurn(t *Turn) *Turn {
	c := *t
	return &c
}

func (r *memRepo) CreateSession(_ context.Context, s *Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[s.ID]; ok {
		return errors.New("duplicate session")
	}
	r.sessions[s.ID] = cloneSession(s)
	return nil
}

func (r *memRepo) GetSession(_ context.Context, id string) (*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, ErrSessionNotFound
	}
	return cloneSession(s), nil
}

func (r *memRepo) ListSessions(_ context.Context, after string, limit int) ([]*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		list = append(list, cloneSession(s))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].UpdatedAt.Equal(list[j].UpdatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	if after != "" {
		idx := -1
		for i, s := range list {
			if s.ID == after {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, ErrSessionNotFound
		}
		list = list[idx+1:]
	}
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (r *memRepo) SetSessionStatus(_ context.Context, id string, st Status, updatedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return ErrSessionNotFound
	}
	s.Status = st
	s.UpdatedAt = updatedAt
	if st == StatusCompleted && s.CompletedAt == nil {
		t := updatedAt
		s.CompletedAt = &t
	}
	return nil
}

func (r *memRepo) EnqueueTurn(_ context.Context, t *Turn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[t.SessionID]
	if !ok {
		return ErrSessionNotFound
	}
	if s.Status == StatusCompleted || s.Status == StatusCancelled || s.Status == StatusFailed {
		return ErrSessionTerminal
	}
	var queued int
	var seq int64
	for _, id := range r.order[t.SessionID] {
		turn := r.turns[id]
		if turn.Seq > seq {
			seq = turn.Seq
		}
		if turn.Status == TurnQueued {
			queued++
		}
	}
	if queued >= DefaultQueueLimit {
		return ErrQueueFull
	}
	t.Seq = seq + 1
	t.Status = TurnQueued
	r.turns[t.ID] = cloneTurn(t)
	r.order[t.SessionID] = append(r.order[t.SessionID], t.ID)
	return nil
}

func (r *memRepo) ListQueuedSessions(_ context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[string]bool)
	var ids []string
	for _, t := range r.turns {
		if t.Status == TurnQueued && !seen[t.SessionID] {
			seen[t.SessionID] = true
			ids = append(ids, t.SessionID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (r *memRepo) ClaimNextTurn(_ context.Context, sessionID string, now time.Time) (*Turn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, running := r.running[sessionID]; running {
		return nil, nil
	}
	s, ok := r.sessions[sessionID]
	if !ok {
		return nil, ErrSessionNotFound
	}
	if s.Status != StatusIdle && s.Status != StatusRunning {
		return nil, nil
	}
	for _, id := range r.order[sessionID] {
		t := r.turns[id]
		if t.Status != TurnQueued {
			continue
		}
		t.Status = TurnRunning
		t.StartedAt = &now
		r.running[sessionID] = t.ID
		seq := int64(0)
		for _, m := range r.messages[sessionID] {
			if m.Seq > seq {
				seq = m.Seq
			}
		}
		r.messages[sessionID] = append(r.messages[sessionID], domain.Message{
			ID:        "msg_claim_" + t.ID,
			SessionID: sessionID,
			TurnID:    t.ID,
			Seq:       seq + 1,
			Role:      domain.RoleUser,
			Content:   t.Input,
			CreatedAt: now,
		})
		return cloneTurn(t), nil
	}
	return nil, nil
}

func (r *memRepo) FinishTurn(_ context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.turns[turnID]
	if !ok {
		return ErrTurnNotFound
	}
	if t.Status != TurnRunning && t.Status != TurnQueued {
		return ErrTurnNotRunning
	}
	t.Status = st
	t.Finish = fr
	t.ErrorCode = code
	t.ErrorMsg = msg
	t.FinishedAt = &at
	delete(r.running, t.SessionID)
	if s, ok := r.sessions[t.SessionID]; ok && (s.Status == StatusRunning || s.Status == StatusPaused) {
		s.Status = StatusIdle
		s.UpdatedAt = at
	}
	return nil
}

func (r *memRepo) CancelQueued(_ context.Context, sessionID, reason string, at time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range r.order[sessionID] {
		t := r.turns[id]
		if t.Status != TurnQueued {
			continue
		}
		t.Status = TurnCancelled
		t.ErrorCode = "cancelled"
		t.ErrorMsg = reason
		t.FinishedAt = &at
		n++
	}
	return n, nil
}

func (r *memRepo) AppendMessage(_ context.Context, msg *domain.Message) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[msg.SessionID]; !ok {
		return 0, ErrSessionNotFound
	}
	var seq int64
	for _, m := range r.messages[msg.SessionID] {
		if m.Seq > seq {
			seq = m.Seq
		}
	}
	seq++
	msg.Seq = seq
	r.messages[msg.SessionID] = append(r.messages[msg.SessionID], *msg)
	return seq, nil
}

func (r *memRepo) Messages(_ context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.Message
	for _, m := range r.messages[sessionID] {
		if m.Seq <= afterSeq {
			continue
		}
		out = append(out, m)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (r *memRepo) RecoverInterrupted(_ context.Context, at time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, t := range r.turns {
		if t.Status != TurnRunning {
			continue
		}
		t.Status = TurnInterrupted
		t.ErrorCode = "interrupted"
		t.ErrorMsg = "interrupted"
		t.FinishedAt = &at
		n++
	}
	for _, s := range r.sessions {
		if s.Status == StatusRunning {
			s.Status = StatusIdle
			s.UpdatedAt = at
		}
	}
	r.running = make(map[string]string)
	return n, nil
}
