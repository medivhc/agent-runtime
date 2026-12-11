// Package store owns SQLite opening, migrations and persistence seams.
package store

import (
	"context"
	"database/sql"
	"embed"

	"github.com/medivhc/agent-runtime/internal/errs"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store is the SQLite-backed persistence root.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens the database and applies connection pragmas.
func Open(ctx context.Context, path string) (*Store, error) {
	return nil, errs.ErrNotImplemented
}

// Close closes the database.
func (s *Store) Close() error {
	return errs.ErrNotImplemented
}

// Migrate applies embedded migrations in version order.
func (s *Store) Migrate(ctx context.Context) error {
	return errs.ErrNotImplemented
}

// Tx runs fn in a transaction.
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	return errs.ErrNotImplemented
}

// SessionRow is the flat store representation of a session.
type SessionRow struct {
	ID              string
	Title           string
	Status          string
	Provider        string
	Model           string
	SystemPrompt    string
	Workspace       string
	ParentSessionID string
	MetadataJSON    string
	CreatedAt       string
	UpdatedAt       string
	CompletedAt     *string
}

// SessionRepo is the narrow session persistence interface.
type SessionRepo interface {
	InsertSession(ctx context.Context, s SessionRow) error
	GetSession(ctx context.Context, id string) (SessionRow, error)
	SetSessionStatus(ctx context.Context, id, status, updatedAt string) error
}
