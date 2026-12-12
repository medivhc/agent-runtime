package store

// Contract coverage for the session-store boundary added in the P21 GA
// hardening iteration: terminal-session rejects, turn-state sentinels and the
// exactly-one-running-turn claim rule used by recovery.

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// TestContractInsertTurnRejectsTerminalSession pins that terminal sessions
// cannot grow new queued turns and that an unknown session is reported with
// ErrNotFound.
func TestContractInsertTurnRejectsTerminalSession(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)

	for _, status := range []string{"completed", "cancelled", "failed"} {
		t.Run(status, func(t *testing.T) {
			st := openTestStore(t)
			row := testSessionRow("ses_terminal", now)
			row.Status = status
			if err := st.InsertSession(ctx, row); err != nil {
				t.Fatalf("InsertSession: %v", err)
			}
			turn := TurnRow{ID: "turn_terminal", SessionID: row.ID, Input: "hi", QueuedAt: FormatTime(now)}
			if err := st.InsertTurn(ctx, &turn); !errors.Is(err, ErrSessionTerminal) {
				t.Fatalf("InsertTurn error = %v, want ErrSessionTerminal", err)
			}
		})
	}

	st := openTestStore(t)
	turn := TurnRow{ID: "turn_orphan", SessionID: "ses_missing", Input: "hi", QueuedAt: FormatTime(now)}
	if err := st.InsertTurn(ctx, &turn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("InsertTurn(unknown session) error = %v, want ErrNotFound", err)
	}
}

// TestContractFinishTurnStateSentinels pins the terminal-write contract:
// unknown turns report ErrNotFound and a turn can only be finished once
// (ErrTurnNotRunning on replay).
func TestContractFinishTurnStateSentinels(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_finish", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	if err := st.FinishTurn(ctx, "turn_missing", "completed", "stop", "", "", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FinishTurn(unknown) error = %v, want ErrNotFound", err)
	}

	turn := TurnRow{ID: "turn_finish", SessionID: "ses_finish", Input: "hi", QueuedAt: at}
	if err := st.InsertTurn(ctx, &turn); err != nil {
		t.Fatalf("InsertTurn: %v", err)
	}
	if err := st.FinishTurn(ctx, turn.ID, "completed", "stop", "", "", at); err != nil {
		t.Fatalf("FinishTurn: %v", err)
	}
	if err := st.FinishTurn(ctx, turn.ID, "completed", "stop", "", "", at); !errors.Is(err, ErrTurnNotRunning) {
		t.Fatalf("second FinishTurn error = %v, want ErrTurnNotRunning", err)
	}
}

// TestContractClaimTurnOrderAndRunningExclusion pins the recovery-facing claim
// rule: the lowest-seq queued turn is claimed atomically with its user message,
// no second turn is claimed while one is running, and finishing the running
// turn releases the next queued turn.
func TestContractClaimTurnOrderAndRunningExclusion(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	at := FormatTime(now)

	if err := st.InsertSession(ctx, testSessionRow("ses_claim", now)); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	nextID := func() (string, error) { return "msg_auto", nil }

	if got, err := st.ClaimTurnAndAppendInput(ctx, "ses_claim", at, nextID); err != nil || got != nil {
		t.Fatalf("claim with empty queue = %+v, %v", got, err)
	}

	first := TurnRow{ID: "turn_1", SessionID: "ses_claim", Input: "first", QueuedAt: at}
	second := TurnRow{ID: "turn_2", SessionID: "ses_claim", Input: "second", QueuedAt: at}
	if err := st.InsertTurn(ctx, &first); err != nil {
		t.Fatalf("InsertTurn first: %v", err)
	}
	if err := st.InsertTurn(ctx, &second); err != nil {
		t.Fatalf("InsertTurn second: %v", err)
	}

	claimed, err := st.ClaimTurnAndAppendInput(ctx, "ses_claim", at, nextID)
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("first claim = %+v, %v; want %s", claimed, err, first.ID)
	}
	if got, err := st.ClaimTurnAndAppendInput(ctx, "ses_claim", at, nextID); err != nil || got != nil {
		t.Fatalf("claim while a turn is running = %+v, %v; want nil", got, err)
	}

	msgs, err := st.ListMessages(ctx, "ses_claim", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "first" {
		t.Fatalf("messages after first claim = %+v, want only the first input", msgs)
	}

	if err := st.FinishTurn(ctx, claimed.ID, "failed", "error", "timeout", "deadline", at); err != nil {
		t.Fatalf("FinishTurn: %v", err)
	}
	claimed, err = st.ClaimTurnAndAppendInput(ctx, "ses_claim", at, func() (string, error) {
		return "msg_" + strconv.Itoa(len(msgs)+1), nil
	})
	if err != nil || claimed == nil || claimed.ID != second.ID {
		t.Fatalf("claim after finish = %+v, %v; want %s", claimed, err, second.ID)
	}

	msgs, err = st.ListMessages(ctx, "ses_claim", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "first" || msgs[1].Content != "second" {
		t.Fatalf("messages after resume = %+v, want first then second", msgs)
	}
}
