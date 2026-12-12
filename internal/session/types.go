// Package session owns conversation and turn lifecycle.
package session

import (
	"errors"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// Session/turn domain errors.
var (
	ErrSessionNotFound   = errors.New("session: session not found")
	ErrTurnNotFound      = errors.New("session: turn not found")
	ErrInvalidArgument   = errors.New("session: invalid argument")
	ErrInvalidStatus     = errors.New("session: invalid status")
	ErrInvalidTurnStatus = errors.New("session: invalid turn status")
	ErrInvalidTransition = errors.New("session: invalid status transition")
	ErrSessionTerminal   = errors.New("session: session is terminal")
	ErrQueueFull         = errors.New("session: turn queue is full")
	ErrTurnNotRunning    = errors.New("session: turn is not running")
)

// DefaultQueueLimit is the maximum number of queued turns per session.
const DefaultQueueLimit = 8

// DefaultListLimit and MaxListLimit bound session listing.
const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

// Status is the persisted session status.
type Status string

const (
	StatusIdle      Status = "idle"
	StatusRunning   Status = "running"
	StatusPaused    Status = "paused"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// TurnStatus is the persisted turn status.
type TurnStatus string

const (
	TurnQueued      TurnStatus = "queued"
	TurnRunning     TurnStatus = "running"
	TurnCompleted   TurnStatus = "completed"
	TurnFailed      TurnStatus = "failed"
	TurnCancelled   TurnStatus = "cancelled"
	TurnInterrupted TurnStatus = "interrupted"
)

// Session is one persisted conversation.
type Session struct {
	ID            string
	Title         string
	Status        Status
	Provider      string
	Model         string
	SystemPrompt  string
	Workspace     string
	ClientID      string
	ParentSession string
	Metadata      map[string]any
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CompletedAt   *time.Time
}

// Turn is one model/tool loop started from a user input.
type Turn struct {
	ID         string
	SessionID  string
	Seq        int64
	Status     TurnStatus
	Input      string
	Finish     domain.FinishReason
	ErrorCode  string
	ErrorMsg   string
	QueuedAt   time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// CreateOptions is the input to Manager.Create.
type CreateOptions struct {
	Title        string
	Provider     string
	Model        string
	SystemPrompt string
	Workspace    string
	ClientID     string
	ParentID     string
	Metadata     map[string]any
}

// DefaultClientID is the client identity used when a caller does not supply
// one (for example the local `run` CLI or pre-existing sessions).
const DefaultClientID = "default"
