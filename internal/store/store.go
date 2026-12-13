// Package store owns SQLite opening, migrations and persistence seams.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (D1)
)

//go:embed migrations/*.sql
var migrations embed.FS

// Sentinel errors returned by the persistence layer. Callers in higher
// packages map these to their own domain errors.
var (
	ErrNotFound        = errors.New("store: not found")
	ErrQueueFull       = errors.New("store: turn queue is full")
	ErrSessionTerminal = errors.New("store: session is terminal")
	ErrTurnNotRunning  = errors.New("store: turn is not running or queued")
)

// DefaultQueueLimit is the maximum number of queued turns per session.
// It mirrors the coordinator overview (default queue cap 8).
const DefaultQueueLimit = 8

// TimeLayout is a fixed-width RFC3339 representation in UTC. Using a fixed
// nine-digit fraction keeps text ordering identical to time ordering.
const TimeLayout = "2006-01-02T15:04:05.000000000Z"

// FormatTime renders t in the canonical persisted format.
func FormatTime(t time.Time) string {
	return t.UTC().Format(TimeLayout)
}

// ParseTime parses a persisted timestamp. It accepts both the canonical fixed
// layout and a variable-fraction RFC3339Nano value for forward/backward
// compatibility.
func ParseTime(s string) (time.Time, error) {
	t, err := time.Parse(TimeLayout, s)
	if err == nil {
		return t.UTC(), nil
	}
	t, err = time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: parse time %q: %w", s, err)
	}
	return t.UTC(), nil
}

// optionalString converts a nullable text column into the row's pointer field.
func optionalString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// Store is the SQLite-backed persistence root.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens the database, applies connection pragmas and enforces the
// single-connection write model from DESIGN.md §5.1.
func Open(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("store: empty database path")
	}

	dsn, resolved, inMemory, err := buildDSN(path)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}
	// MVP serializes all writes through one connection to avoid SQLITE_BUSY.
	// WAL still lets a future read pool proceed without blocking writers.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping %q: %w", path, err)
	}

	if !inMemory {
		// Best-effort hardening; umask may already have produced 0600.
		_ = os.Chmod(resolved, 0o600)
	}

	return &Store{db: db, path: resolved}, nil
}

func buildDSN(path string) (dsn, resolved string, inMemory bool, err error) {
	if path == ":memory:" || strings.HasPrefix(path, "file::memory:") || strings.Contains(path, "mode=memory") {
		return "file::memory:?cache=shared", path, true, nil
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", false, fmt.Errorf("store: resolve path %q: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return "", "", false, fmt.Errorf("store: create data dir: %w", err)
	}

	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	// Windows drive paths need a leading slash so the file URL is
	// file:///C:/... rather than file://C:/... (where C: would be parsed as
	// the host).
	if filepath.VolumeName(abs) != "" && !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	q := u.Query()
	// WAL, foreign keys, busy timeout and NORMAL synchronous, per DESIGN §5.1.
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	// Checkpoint less often than SQLite's 1000-page default. A checkpoint
	// fsyncs the WAL and copies its pages back into the database on the single
	// writer connection, which shows up as a latency spike for every request
	// queued behind it. 4096 pages (~16 MiB) is still small enough to keep
	// recovery bounded while making those spikes ~4x rarer.
	q.Add("_pragma", "wal_autocheckpoint(4096)")
	u.RawQuery = q.Encode()
	return u.String(), abs, false, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying handle to repository adapters in higher layers.
// Callers must not bypass the single-connection write model.
func (s *Store) DB() *sql.DB {
	return s.db
}

var migrationName = regexp.MustCompile(`^([0-9]+)_.*\.sql$`)

type migration struct {
	version int
	name    string
	sql     string
}

// Migrate applies embedded migrations in version order. Each migration runs in
// its own BEGIN IMMEDIATE transaction and is recorded in schema_migrations.
func (s *Store) Migrate(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("store: migrate on closed store")
	}

	// The bootstrap table is intentionally not itself versioned: every
	// migration file is idempotent DDL and versioning starts at 1.
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	applied := make(map[int]bool)
	rows, err := s.db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("store: read schema_migrations: %w", err)
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: scan schema_migrations: %w", err)
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("store: iterate schema_migrations: %w", err)
	}
	_ = rows.Close()

	all, err := loadMigrations()
	if err != nil {
		return err
	}

	for _, m := range all {
		if applied[m.version] {
			continue
		}
		if err := s.applyMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func loadMigrations() ([]migration, error) {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("store: read embedded migrations: %w", err)
	}
	out := make([]migration, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		match := migrationName.FindStringSubmatch(e.Name())
		if match == nil {
			continue
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("store: bad migration version in %q: %w", e.Name(), err)
		}
		body, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("store: read migration %q: %w", e.Name(), err)
		}
		out = append(out, migration{version: version, name: e.Name(), sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("store: duplicate migration version %d", out[i].version)
		}
	}
	return out, nil
}

func (s *Store) applyMigration(ctx context.Context, m migration) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: migration %d: acquire conn: %w", m.version, err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("store: migration %d: begin: %w", m.version, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if _, err := conn.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("store: migration %d (%s): %w", m.version, m.name, err)
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
		m.version, FormatTime(time.Now())); err != nil {
		return fmt.Errorf("store: migration %d: record: %w", m.version, err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("store: migration %d: commit: %w", m.version, err)
	}
	committed = true
	return nil
}

// Tx runs fn in a transaction. fn must use the supplied *sql.Tx; using the
// Store directly would deadlock the single-connection pool.
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s == nil || s.db == nil {
		return errors.New("store: tx on closed store")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit tx: %w", err)
	}
	tx = nil
	return nil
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
	ClientID        string
	ParentSessionID string
	MetadataJSON    string
	CreatedAt       string
	UpdatedAt       string
	CompletedAt     *string
}

// TurnRow is the flat store representation of a turn.
type TurnRow struct {
	ID           string
	SessionID    string
	Seq          int64
	Status       string
	Input        string
	FinishReason *string
	ErrorCode    *string
	ErrorMessage *string
	QueuedAt     string
	StartedAt    *string
	FinishedAt   *string
}

// MessageRow is the flat store representation of a message.
type MessageRow struct {
	ID            string
	SessionID     string
	TurnID        string
	Seq           int64
	Role          string
	Content       string
	ToolCallsJSON string
	ToolCallID    string
	Name          string
	CreatedAt     string
}
