package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

// Repository is the narrow persistence interface implemented by internal/store.
// Tests may use an in-memory implementation.
type Repository interface {
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, id string) (*Session, error)
	ListSessions(ctx context.Context, after string, limit int) ([]*Session, error)
	SetSessionStatus(ctx context.Context, id string, st Status, updatedAt time.Time) error

	EnqueueTurn(ctx context.Context, t *Turn) error
	ClaimNextTurn(ctx context.Context, sessionID string, now time.Time) (*Turn, error)
	ListQueuedSessions(ctx context.Context) ([]string, error)
	FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string, at time.Time) error
	CancelQueued(ctx context.Context, sessionID, reason string, at time.Time) (int, error)

	AppendMessage(ctx context.Context, msg *domain.Message) (int64, error)
	Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error)
	RecoverInterrupted(ctx context.Context, at time.Time) (int, error)
}

// Manager implements the session/turn state machine over a Repository.
type Manager struct {
	repo Repository
	ids  id.Generator
	clk  clock.Clock
}

// NewManager builds a session manager. Nil collaborators receive production
// defaults so callers that only care about persistence can omit them.
func NewManager(repo Repository, ids id.Generator, clk clock.Clock) *Manager {
	if ids == nil {
		ids = id.New()
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &Manager{repo: repo, ids: ids, clk: clk}
}

func (m *Manager) now() time.Time {
	return m.clk.Now().UTC()
}

// Create creates a new session.
func (m *Manager) Create(ctx context.Context, opts CreateOptions) (s *Session, err error) {
	ctx, span := tracing.Start(ctx, "session.create")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "session.create.failed", tracing.Err(err))
		} else {
			tracing.Event(ctx, tracing.LevelInfo, "session.create",
				tracing.Str("session", s.ID),
				tracing.Str("provider", s.Provider),
				tracing.Str("model", s.Model),
			)
		}
		tracing.End(ctx, span)
	}()
	if m.repo == nil {
		return nil, errors.New("session: nil repository")
	}
	switch {
	case strings.TrimSpace(opts.Provider) == "":
		return nil, fmt.Errorf("%w: provider is required", ErrInvalidArgument)
	case strings.TrimSpace(opts.Model) == "":
		return nil, fmt.Errorf("%w: model is required", ErrInvalidArgument)
	case strings.TrimSpace(opts.Workspace) == "":
		return nil, fmt.Errorf("%w: workspace is required", ErrInvalidArgument)
	}

	sessionID, err := m.ids.New("ses_")
	if err != nil {
		return nil, err
	}
	now := m.now()
	metadata := opts.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	clientID := strings.TrimSpace(opts.ClientID)
	if clientID == "" {
		clientID = DefaultClientID
	}
	s = &Session{
		ID:            sessionID,
		Title:         opts.Title,
		Status:        StatusIdle,
		Provider:      opts.Provider,
		Model:         opts.Model,
		SystemPrompt:  opts.SystemPrompt,
		Workspace:     opts.Workspace,
		ClientID:      clientID,
		ParentSession: opts.ParentID,
		Metadata:      metadata,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := m.repo.CreateSession(ctx, s); err != nil {
		return nil, err
	}
	return s, nil
}

// Get loads one session.
func (m *Manager) Get(ctx context.Context, sessionID string) (*Session, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("%w: empty session id", ErrInvalidArgument)
	}
	return m.repo.GetSession(ctx, sessionID)
}

// List lists sessions after an optional cursor.
func (m *Manager) List(ctx context.Context, after string, limit int) ([]*Session, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	return m.repo.ListSessions(ctx, after, limit)
}

// SetStatus changes a session status after validating the state machine.
func (m *Manager) SetStatus(ctx context.Context, sessionID string, st Status) (err error) {
	ctx, span := tracing.Start(ctx, "session.status")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelWarn, "session.status.rejected",
				tracing.Str("session", sessionID),
				tracing.Str("to", string(st)),
				tracing.Err(err),
			)
		}
		tracing.End(ctx, span)
	}()
	if !validStatus(st) {
		return fmt.Errorf("%w: %q", ErrInvalidStatus, st)
	}
	s, err := m.repo.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := checkTransition(s.Status, st); err != nil {
		return err
	}
	if s.Status == st {
		return nil
	}
	from := s.Status
	if err := m.repo.SetSessionStatus(ctx, sessionID, st, m.now()); err != nil {
		return err
	}
	tracing.Event(ctx, tracing.LevelInfo, "session.status",
		tracing.Str("session", sessionID),
		tracing.Str("from", string(from)),
		tracing.Str("to", string(st)),
	)
	return nil
}

func validStatus(st Status) bool {
	switch st {
	case StatusIdle, StatusRunning, StatusPaused, StatusCompleted, StatusFailed, StatusCancelled:
		return true
	default:
		return false
	}
}

func checkTransition(from, to Status) error {
	if from == to {
		return nil
	}
	switch from {
	case StatusCompleted, StatusCancelled:
		return fmt.Errorf("%w: %s is terminal", ErrSessionTerminal, from)
	case StatusIdle:
		return nil
	case StatusRunning:
		return nil
	case StatusPaused:
		return nil
	case StatusFailed:
		if to == StatusRunning || to == StatusIdle {
			return nil
		}
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	default:
		return fmt.Errorf("%w: unknown status %q", ErrInvalidStatus, from)
	}
}

// EnqueueTurn persists a queued user turn. The user message itself is appended
// atomically when the turn is claimed, so queued input is not visible to an
// earlier turn's context.
func (m *Manager) EnqueueTurn(ctx context.Context, sessionID, input string) (t *Turn, err error) {
	ctx, span := tracing.Start(ctx, "turn.enqueue")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelWarn, "turn.enqueue.failed",
				tracing.Str("session", sessionID),
				tracing.Err(err),
			)
		} else {
			tracing.Event(ctx, tracing.LevelInfo, "turn.enqueue",
				tracing.Str("session", sessionID),
				tracing.Str("turn", t.ID),
			)
		}
		tracing.End(ctx, span)
	}()
	if strings.TrimSpace(input) == "" {
		return nil, fmt.Errorf("%w: empty turn input", ErrInvalidArgument)
	}
	s, err := m.repo.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	switch s.Status {
	case StatusCompleted, StatusCancelled, StatusFailed:
		return nil, fmt.Errorf("%w: status %s", ErrSessionTerminal, s.Status)
	}

	turnID, err := m.ids.New("turn_")
	if err != nil {
		return nil, err
	}
	t = &Turn{
		ID:        turnID,
		SessionID: sessionID,
		Status:    TurnQueued,
		Input:     input,
		QueuedAt:  m.now(),
	}
	if err := m.repo.EnqueueTurn(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// ClaimNextTurn atomically claims the next queued turn for a session and
// transitions the session to running. It returns (nil, nil) when no turn is
// queued.
func (m *Manager) ClaimNextTurn(ctx context.Context, sessionID string) (t *Turn, err error) {
	ctx, span := tracing.Start(ctx, "turn.claim")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "turn.claim.failed",
				tracing.Str("session", sessionID),
				tracing.Err(err),
			)
		} else if t == nil {
			tracing.Event(ctx, tracing.LevelDebug, "turn.claim.empty", tracing.Str("session", sessionID))
		} else {
			tracing.Event(ctx, tracing.LevelInfo, "turn.claim",
				tracing.Str("session", sessionID),
				tracing.Str("turn", t.ID),
				tracing.Dur("wait", m.now().Sub(t.QueuedAt)),
			)
		}
		tracing.End(ctx, span)
	}()
	t, err = m.repo.ClaimNextTurn(ctx, sessionID, m.now())
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, nil
	}
	if err := m.repo.SetSessionStatus(ctx, sessionID, StatusRunning, m.now()); err != nil {
		return nil, err
	}
	return t, nil
}

// QueuedSessions lists sessions that have at least one queued turn. The
// engine uses it to wake up one worker per session.
func (m *Manager) QueuedSessions(ctx context.Context) ([]string, error) {
	return m.repo.ListQueuedSessions(ctx)
}

// FinishTurn records the terminal state of a turn. The repository also moves
// the owning session back to idle when it was running.
func (m *Manager) FinishTurn(ctx context.Context, turnID string, st TurnStatus, fr domain.FinishReason, code, msg string) (err error) {
	ctx, span := tracing.Start(ctx, "turn.finish")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "turn.finish.failed",
				tracing.Str("turn", turnID),
				tracing.Str("status", string(st)),
				tracing.Err(err),
			)
		} else {
			level := tracing.LevelInfo
			if st != TurnCompleted {
				level = tracing.LevelWarn
			}
			tracing.Event(ctx, level, "turn.finish",
				tracing.Str("turn", turnID),
				tracing.Str("status", string(st)),
				tracing.Str("reason", string(fr)),
				tracing.Str("code", code),
			)
		}
		tracing.End(ctx, span)
	}()
	if !terminalTurnStatus(st) {
		return fmt.Errorf("%w: %q", ErrInvalidTurnStatus, st)
	}
	return m.repo.FinishTurn(ctx, turnID, st, fr, code, msg, m.now())
}

func terminalTurnStatus(st TurnStatus) bool {
	switch st {
	case TurnCompleted, TurnFailed, TurnCancelled, TurnInterrupted:
		return true
	default:
		return false
	}
}

// CancelQueued cancels all queued turns for a session and returns the count.
func (m *Manager) CancelQueued(ctx context.Context, sessionID, reason string) (n int, err error) {
	ctx, span := tracing.Start(ctx, "session.cancel")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "session.cancel.failed",
				tracing.Str("session", sessionID),
				tracing.Err(err),
			)
		} else {
			tracing.Event(ctx, tracing.LevelWarn, "session.cancel",
				tracing.Str("session", sessionID),
				tracing.Str("reason", reason),
				tracing.Int("turns", int64(n)),
			)
		}
		tracing.End(ctx, span)
	}()
	if reason == "" {
		reason = "cancelled"
	}
	return m.repo.CancelQueued(ctx, sessionID, reason, m.now())
}

// AppendMessage appends one message and returns its session-local sequence.
// IDs and timestamps are filled in when omitted.
func (m *Manager) AppendMessage(ctx context.Context, msg domain.Message) (int64, error) {
	if msg.SessionID == "" {
		return 0, fmt.Errorf("%w: empty session id", ErrInvalidArgument)
	}
	if !validRole(msg.Role) {
		return 0, fmt.Errorf("%w: role %q", ErrInvalidArgument, msg.Role)
	}
	if msg.ID == "" {
		msgID, err := m.ids.New("msg_")
		if err != nil {
			return 0, err
		}
		msg.ID = msgID
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = m.now()
	} else {
		msg.CreatedAt = msg.CreatedAt.UTC()
	}
	return m.repo.AppendMessage(ctx, &msg)
}

func validRole(r domain.Role) bool {
	switch r {
	case domain.RoleSystem, domain.RoleUser, domain.RoleAssistant, domain.RoleTool:
		return true
	default:
		return false
	}
}

// Messages returns messages after a sequence number.
func (m *Manager) Messages(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]domain.Message, error) {
	if limit <= 0 {
		limit = 0 // repository interprets non-positive as "no limit"
	}
	return m.repo.Messages(ctx, sessionID, afterSeq, limit)
}

// Context builds the model context within maxBytes: system prompt plus as much
// recent history as fits. Tool-call groups are never split, and orphaned tool
// calls are repaired in memory only (DESIGN §9.5).
func (m *Manager) Context(ctx context.Context, sessionID string, maxBytes int) ([]domain.Message, error) {
	s, err := m.repo.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	msgs, err := m.repo.Messages(ctx, sessionID, 0, 0)
	if err != nil {
		return nil, err
	}
	msgs = RepairToolCallGroups(msgs)

	groups := groupMessages(msgs)
	var system *domain.Message
	if s.SystemPrompt != "" {
		sm := domain.Message{
			SessionID: s.ID,
			Role:      domain.RoleSystem,
			Content:   s.SystemPrompt,
			CreatedAt: s.CreatedAt,
		}
		system = &sm
	}

	if maxBytes <= 0 {
		out := make([]domain.Message, 0, len(msgs)+1)
		if system != nil {
			out = append(out, *system)
		}
		for _, g := range groups {
			out = append(out, g...)
		}
		return out, nil
	}

	budget := maxBytes
	out := make([][]domain.Message, 0, len(groups)+1)
	if system != nil {
		budget -= messageSize(*system) + perMessageOverhead
		if budget < 0 {
			budget = 0
		}
		out = append(out, []domain.Message{*system})
	}

	selected := 0
	for i := len(groups) - 1; i >= 0; i-- {
		sz := groupSize(groups[i])
		if sz <= budget {
			out = append(out, groups[i])
			budget -= sz
			selected++
			continue
		}
		if selected == 0 {
			if g, ok := truncateGroup(groups[i], budget); ok {
				out = append(out, g)
			}
		}
		break
	}

	// out holds selected groups newest-first (optionally prefixed by system).
	// Reverse just the history part and flatten.
	start := 0
	if system != nil {
		start = 1
	}
	for i, j := start, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	flat := make([]domain.Message, 0, len(msgs)+1)
	for _, g := range out {
		flat = append(flat, g...)
	}
	return flat, nil
}

const perMessageOverhead = 16

func messageSize(m domain.Message) int {
	n := len(m.Content) + len(m.Role) + len(m.Name) + len(m.ToolCallID)
	for _, tc := range m.ToolCalls {
		n += len(tc.ID) + len(tc.Name) + len(tc.Arguments)
	}
	return n
}

func groupSize(g []domain.Message) int {
	n := 0
	for _, m := range g {
		n += messageSize(m) + perMessageOverhead
	}
	return n
}

// groupMessages coalesces an assistant message with tool calls and the tool
// results that answer it, so truncation cannot separate them.
func groupMessages(msgs []domain.Message) [][]domain.Message {
	groups := make([][]domain.Message, 0, len(msgs))
	for i := 0; i < len(msgs); {
		m := msgs[i]
		group := []domain.Message{m}
		i++
		if m.Role == domain.RoleAssistant && len(m.ToolCalls) > 0 {
			calls := make(map[string]bool, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				calls[tc.ID] = true
			}
			for i < len(msgs) && msgs[i].Role == domain.RoleTool && calls[msgs[i].ToolCallID] {
				group = append(group, msgs[i])
				i++
			}
		}
		groups = append(groups, group)
	}
	return groups
}

// truncateGroup fits a group into budget by truncating text content while
// reserving fixed per-message and tool-call overhead. It is used only for the
// newest group when nothing else fits. Partial tool-call groups are rejected.
func truncateGroup(g []domain.Message, budget int) ([]domain.Message, bool) {
	if len(g) == 0 {
		return nil, false
	}
	fixed := len(g) * perMessageOverhead
	for _, m := range g {
		fixed += len(m.Role) + len(m.Name) + len(m.ToolCallID)
		for _, tc := range m.ToolCalls {
			fixed += len(tc.ID) + len(tc.Name) + len(tc.Arguments)
		}
	}
	if budget < fixed {
		return nil, false
	}
	remaining := budget - fixed

	out := make([]domain.Message, len(g))
	copy(out, g)
	for i := range out {
		if len(out[i].Content) > remaining {
			out[i].Content = truncateUTF8(out[i].Content, remaining)
			remaining = 0
			continue
		}
		remaining -= len(out[i].Content)
	}
	return out, true
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xc0) == 0x80 {
		n--
	}
	return s[:n]
}

// RepairToolCallGroups returns a copy of msgs where every assistant tool call
// has a matching role=tool message. Missing results are synthesized in memory
// and tool messages that cannot be matched to an assistant call are dropped;
// history is never mutated.
func RepairToolCallGroups(msgs []domain.Message) []domain.Message {
	declared := make(map[string]bool)
	for _, m := range msgs {
		if m.Role == domain.RoleAssistant {
			for _, tc := range m.ToolCalls {
				if tc.ID != "" {
					declared[tc.ID] = true
				}
			}
		}
	}
	have := make(map[string]bool)
	for _, m := range msgs {
		if m.Role == domain.RoleTool && m.ToolCallID != "" && declared[m.ToolCallID] {
			have[m.ToolCallID] = true
		}
	}
	out := make([]domain.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == domain.RoleTool && !have[m.ToolCallID] {
			// Orphan result with no assistant declaration (or no call id).
			continue
		}
		out = append(out, m)
		if m.Role != domain.RoleAssistant || len(m.ToolCalls) == 0 {
			continue
		}
		for _, tc := range m.ToolCalls {
			if tc.ID == "" || have[tc.ID] {
				continue
			}
			out = append(out, domain.Message{
				ID:         syntheticMessageID(m.ID, tc.ID),
				SessionID:  m.SessionID,
				TurnID:     m.TurnID,
				Role:       domain.RoleTool,
				Content:    `{"error":"result_not_persisted"}`,
				Name:       tc.Name,
				ToolCallID: tc.ID,
				CreatedAt:  m.CreatedAt,
			})
			have[tc.ID] = true
		}
	}
	return out
}

func syntheticMessageID(messageID, callID string) string {
	if messageID == "" {
		messageID = "msg"
	}
	if callID == "" {
		callID = "call"
	}
	return "synth_" + messageID + "_" + callID
}

// RecoveredTurn identifies a turn that was running when the previous process
// stopped.
type RecoveredTurn struct {
	SessionID string
	TurnID    string
}

// RecoveredToolCall identifies a synthetic tool result inserted during
// recovery for a call declared by an interrupted turn.
type RecoveredToolCall struct {
	SessionID  string
	TurnID     string
	ToolCallID string
	Name       string
}

// RecoveryReport is the outcome of one startup recovery pass. Interrupted is
// populated for repositories that can only return a count.
type RecoveryReport struct {
	InterruptedTurns  []RecoveredTurn
	Interrupted       int
	RepairedToolCalls int
	RepairedCalls     []RecoveredToolCall
	QueuedSessions    []string
}

type recoveryReporter interface {
	RecoverInterruptedReport(ctx context.Context, at time.Time) (RecoveryReport, error)
}

// RecoverInterrupted marks turns left running by a previous process as
// interrupted, closes stale sessions/leases/runs and repairs orphaned tool
// calls. It never replays tool calls.
func (m *Manager) RecoverInterrupted(ctx context.Context) (int, error) {
	report, err := m.RecoverInterruptedReport(ctx)
	if err != nil {
		return 0, err
	}
	if report.Interrupted > 0 {
		return report.Interrupted, nil
	}
	return len(report.InterruptedTurns), nil
}

// RecoverInterruptedReport performs recovery and returns the details needed for
// audit and trace events. Queued turns are left queued so the engine dispatcher
// resumes them after restart.
func (m *Manager) RecoverInterruptedReport(ctx context.Context) (report RecoveryReport, err error) {
	ctx, span := tracing.Start(ctx, "session.recover")
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "session.recover.failed", tracing.Err(err))
		} else {
			tracing.Event(ctx, tracing.LevelWarn, "session.recover",
				tracing.Int("turns", int64(len(report.InterruptedTurns))),
				tracing.Int("repaired_tools", int64(report.RepairedToolCalls)),
				tracing.Int("queued_sessions", int64(len(report.QueuedSessions))),
			)
		}
		tracing.End(ctx, span)
	}()
	if m.repo == nil {
		return RecoveryReport{}, errors.New("session: nil repository")
	}
	if reporter, ok := m.repo.(recoveryReporter); ok {
		return reporter.RecoverInterruptedReport(ctx, m.now())
	}
	n, err := m.repo.RecoverInterrupted(ctx, m.now())
	if err != nil {
		return RecoveryReport{}, err
	}
	return RecoveryReport{Interrupted: n}, nil
}
