// Package audit implements the append-only, hash-chained audit log.
package audit

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/medivhc/agent-runtime/internal/errs"
	"github.com/medivhc/agent-runtime/internal/store"
)

// Event is one audit record. Detail must never contain secret values.
type Event struct {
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
}

// NewLogger builds the audit logger.
func NewLogger(st *store.Store, red Redactor) *LoggerImpl {
	return &LoggerImpl{store: st, redactor: red}
}

// Emit appends one event to the hash chain.
func (l *LoggerImpl) Emit(ctx context.Context, ev Event) error {
	return errs.ErrNotImplemented
}

// List returns audit events matching the filter.
func (l *LoggerImpl) List(ctx context.Context, f Filter) ([]Event, error) {
	return nil, errs.ErrNotImplemented
}

// Verify checks the hash chain from the beginning.
func (l *LoggerImpl) Verify(ctx context.Context) (VerifyResult, error) {
	return VerifyResult{}, errs.ErrNotImplemented
}

var (
	_ Logger = (*LoggerImpl)(nil)
	_ Reader = (*LoggerImpl)(nil)
)
