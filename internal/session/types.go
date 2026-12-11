// Package session owns conversation and turn lifecycle.
package session

import (
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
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
	ParentID     string
	Metadata     map[string]any
}
