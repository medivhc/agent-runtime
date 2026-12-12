// Package audit implements the append-only, hash-chained audit log.
package audit

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/store"
)

// genesisHash is the prev_hash of the first audit event (64 zeroes).
const genesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

// Event is one audit record. Detail must never contain secret values.
type Event struct {
	Seq        int64
	Time       time.Time
	SessionID  string
	TurnID     string
	ToolCallID string
	Actor      string
	Action     string
	Outcome    string
	Target     string
	Detail     json.RawMessage
}

// Logger writes audit events.
type Logger interface {
	Emit(ctx context.Context, ev Event) error
}

// Reader queries and verifies audit events.
type Reader interface {
	List(ctx context.Context, f Filter) ([]Event, error)
	Verify(ctx context.Context) (VerifyResult, error)
}

// Filter selects audit events.
type Filter struct {
	SessionID string
	AfterSeq  int64
	Limit     int
}

// VerifyResult is the outcome of hash-chain verification.
type VerifyResult struct {
	OK        bool
	Checked   int64
	BrokenSeq int64
	Reason    string
}

// Redactor removes secret-shaped substrings before persistence/logging.
type Redactor interface {
	Redact(in []byte) []byte
}

// LoggerImpl is the store-backed audit logger.
type LoggerImpl struct {
	store    *store.Store
	redactor Redactor
	mu       sync.Mutex

	// lastHash caches the chain head so each Emit does not need a separate
	// LastAuditEvent query. The supported deployment uses one logger (and one
	// server process) per SQLite database; an external writer would invalidate
	// this assumption. The first Emit after construction still loads the head
	// from the store, so restarts and pre-existing chains are handled.
	lastHash   string
	lastLoaded bool
}

// NewLogger builds the audit logger.
func NewLogger(st *store.Store, red Redactor) *LoggerImpl {
	return &LoggerImpl{store: st, redactor: red}
}

// canonicalEvent is the hashed projection of Event. Field order is the
// contract from DESIGN §4.7; do not reorder without a migration story.
type canonicalEvent struct {
	Time       string          `json:"time"`
	SessionID  string          `json:"session_id"`
	TurnID     string          `json:"turn_id"`
	ToolCallID string          `json:"tool_call_id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	Outcome    string          `json:"outcome"`
	Target     string          `json:"target"`
	Detail     json.RawMessage `json:"detail"`
}

// Emit appends one event to the hash chain.
func (l *LoggerImpl) Emit(ctx context.Context, ev Event) error {
	if l == nil || l.store == nil {
		return errors.New("audit: nil store")
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	} else {
		ev.Time = ev.Time.UTC()
	}
	if ev.Outcome == "" {
		ev.Outcome = "ok"
	}
	detail, err := canonicalDetail(ev.Detail, l.redactor)
	if err != nil {
		return err
	}
	canonical := canonicalEvent{
		Time:       ev.Time.Format(time.RFC3339Nano),
		SessionID:  ev.SessionID,
		TurnID:     ev.TurnID,
		ToolCallID: ev.ToolCallID,
		Actor:      ev.Actor,
		Action:     ev.Action,
		Outcome:    ev.Outcome,
		Target:     ev.Target,
		Detail:     detail,
	}
	payload, err := json.Marshal(canonical)
	if err != nil {
		return fmt.Errorf("audit: marshal canonical event: %w", err)
	}

	eventID, err := newEventID()
	if err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	prev := l.lastHash
	if !l.lastLoaded {
		prev = genesisHash
		last, err := l.store.LastAuditEvent(ctx)
		switch {
		case err == nil:
			prev = last.Hash
		case errors.Is(err, store.ErrNotFound):
			// genesis
		default:
			return err
		}
		l.lastHash = prev
		l.lastLoaded = true
	}

	hash := chainHash(prev, payload)
	if err := l.store.AppendAuditEvent(ctx, store.AuditEventRow{
		EventID:    eventID,
		TS:         store.FormatTime(ev.Time),
		SessionID:  ev.SessionID,
		TurnID:     ev.TurnID,
		ToolCallID: ev.ToolCallID,
		Actor:      ev.Actor,
		Action:     ev.Action,
		Outcome:    ev.Outcome,
		Target:     ev.Target,
		DetailJSON: string(detail),
		PrevHash:   prev,
		Hash:       hash,
	}); err != nil {
		// The append may have committed before the error surfaced, so drop the
		// cached head and reload it on the next Emit.
		l.lastLoaded = false
		return err
	}
	l.lastHash = hash
	return nil
}

// List returns audit events matching the filter.
func (l *LoggerImpl) List(ctx context.Context, f Filter) ([]Event, error) {
	rows, err := l.store.ListAuditEvents(ctx, f.SessionID, f.AfterSeq, f.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, row := range rows {
		ev, err := eventFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// Verify checks the hash chain from the beginning.
func (l *LoggerImpl) Verify(ctx context.Context) (VerifyResult, error) {
	rows, err := l.store.AllAuditEvents(ctx)
	if err != nil {
		return VerifyResult{}, err
	}
	prev := genesisHash
	for i, row := range rows {
		if row.PrevHash != prev {
			return VerifyResult{Checked: int64(i), BrokenSeq: row.Seq, Reason: "prev_hash mismatch"}, nil
		}
		ev, err := eventFromRow(row)
		if err != nil {
			return VerifyResult{}, err
		}
		detail, err := canonicalDetail(ev.Detail, nil)
		if err != nil {
			return VerifyResult{}, err
		}
		payload, err := json.Marshal(canonicalEvent{
			Time:       ev.Time.Format(time.RFC3339Nano),
			SessionID:  ev.SessionID,
			TurnID:     ev.TurnID,
			ToolCallID: ev.ToolCallID,
			Actor:      ev.Actor,
			Action:     ev.Action,
			Outcome:    ev.Outcome,
			Target:     ev.Target,
			Detail:     detail,
		})
		if err != nil {
			return VerifyResult{}, fmt.Errorf("audit: marshal event %d: %w", row.Seq, err)
		}
		if got := chainHash(prev, payload); got != row.Hash {
			return VerifyResult{Checked: int64(i), BrokenSeq: row.Seq, Reason: "hash mismatch"}, nil
		}
		prev = row.Hash
	}
	return VerifyResult{OK: true, Checked: int64(len(rows))}, nil
}

func eventFromRow(row store.AuditEventRow) (Event, error) {
	ts, err := store.ParseTime(row.TS)
	if err != nil {
		return Event{}, err
	}
	detail := json.RawMessage(row.DetailJSON)
	if len(bytes.TrimSpace(detail)) == 0 {
		detail = json.RawMessage(`{}`)
	}
	return Event{
		Seq:        row.Seq,
		Time:       ts,
		SessionID:  row.SessionID,
		TurnID:     row.TurnID,
		ToolCallID: row.ToolCallID,
		Actor:      row.Actor,
		Action:     row.Action,
		Outcome:    row.Outcome,
		Target:     row.Target,
		Detail:     detail,
	}, nil
}

func canonicalDetail(raw json.RawMessage, red Redactor) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	in := []byte(raw)
	if red != nil {
		in = red.Redact(in)
	}
	var v any
	if err := json.Unmarshal(in, &v); err != nil {
		return nil, fmt.Errorf("audit: detail is not JSON: %w", err)
	}
	// encoding/json sorts map keys, giving a stable canonical form.
	out, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("audit: marshal detail: %w", err)
	}
	return out, nil
}

func chainHash(prev string, payload []byte) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte("\n"))
	h.Write(payload)
	return hex.EncodeToString(h.Sum(nil))
}

func newEventID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("audit: generate event id: %w", err)
	}
	return "evt_" + hex.EncodeToString(b[:]), nil
}

var (
	_ Logger = (*LoggerImpl)(nil)
	_ Reader = (*LoggerImpl)(nil)
)
