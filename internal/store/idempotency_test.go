package store

import (
	"context"
	"testing"
	"time"
)

func idemRow(key, hash string, created, expires time.Time) IdempotencyRow {
	return IdempotencyRow{
		Key:         key,
		Method:      "POST",
		Path:        "/v1/sessions",
		RequestHash: hash,
		CreatedAt:   FormatTime(created),
		ExpiresAt:   FormatTime(expires),
	}
}

func TestIdempotencyReservationLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC()
	key := "reservation-lifecycle"

	rec := idemRow(key, "hash-a", now, now.Add(time.Hour))
	won, err := st.ReserveIdempotency(ctx, rec)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if !won {
		t.Fatal("first reservation lost, want winner")
	}

	row, err := st.GetIdempotency(ctx, key)
	if err != nil {
		t.Fatalf("get pending: %v", err)
	}
	if row.State != IdempotencyPending {
		t.Fatalf("state = %q, want %q", row.State, IdempotencyPending)
	}
	if row.ResponseCode != 0 || row.ResponseBody != "" {
		t.Fatalf("pending response = %d/%q, want 0/empty", row.ResponseCode, row.ResponseBody)
	}

	// A second caller cannot steal an unexpired reservation.
	won, err = st.ReserveIdempotency(ctx, idemRow(key, "hash-b", now, now.Add(time.Hour)))
	if err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	if won {
		t.Fatal("second reservation won, want conflict")
	}

	// The winner fills in the response.
	done := rec
	done.ResponseCode = 201
	done.ResponseBody = `{"id":"ses_1"}`
	ok, err := st.CompleteIdempotency(ctx, done)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !ok {
		t.Fatal("complete lost the reservation")
	}
	row, err = st.GetIdempotency(ctx, key)
	if err != nil {
		t.Fatalf("get complete: %v", err)
	}
	if row.State != IdempotencyComplete {
		t.Fatalf("state = %q, want %q", row.State, IdempotencyComplete)
	}
	if row.ResponseCode != 201 || row.ResponseBody != `{"id":"ses_1"}` {
		t.Fatalf("response = %d/%q, want 201/body", row.ResponseCode, row.ResponseBody)
	}

	// A completed record cannot be completed again.
	ok, err = st.CompleteIdempotency(ctx, done)
	if err != nil {
		t.Fatalf("second complete: %v", err)
	}
	if ok {
		t.Fatal("second complete won, want false")
	}
}

func TestIdempotencyReservationReplacesExpiredRecord(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC()
	key := "reservation-expired"

	old := idemRow(key, "old-hash", now.Add(-2*time.Hour), now.Add(-time.Hour))
	won, err := st.ReserveIdempotency(ctx, old)
	if err != nil {
		t.Fatalf("reserve old: %v", err)
	}
	if !won {
		t.Fatal("old reservation lost")
	}

	fresh := idemRow(key, "new-hash", now, now.Add(time.Hour))
	won, err = st.ReserveIdempotency(ctx, fresh)
	if err != nil {
		t.Fatalf("reserve fresh: %v", err)
	}
	if !won {
		t.Fatal("expired reservation was not replaced")
	}
	row, err := st.GetIdempotency(ctx, key)
	if err != nil {
		t.Fatalf("get fresh: %v", err)
	}
	if row.RequestHash != "new-hash" {
		t.Fatalf("request hash = %q, want new-hash", row.RequestHash)
	}
	if row.State != IdempotencyPending {
		t.Fatalf("state = %q, want %q", row.State, IdempotencyPending)
	}
}

func TestIdempotencyReleaseOnlyOwnReservation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Now().UTC()
	key := "reservation-release"

	rec := idemRow(key, "owner-hash", now, now.Add(time.Hour))
	won, err := st.ReserveIdempotency(ctx, rec)
	if err != nil || !won {
		t.Fatalf("reserve: won=%v err=%v", won, err)
	}

	if err := st.ReleaseIdempotency(ctx, idemRow(key, "other-hash", now, now.Add(time.Hour))); err != nil {
		t.Fatalf("release other: %v", err)
	}
	if _, err := st.GetIdempotency(ctx, key); err != nil {
		t.Fatalf("foreign release removed the reservation: %v", err)
	}

	if err := st.ReleaseIdempotency(ctx, rec); err != nil {
		t.Fatalf("release owner: %v", err)
	}
	if _, err := st.GetIdempotency(ctx, key); err != ErrNotFound {
		t.Fatalf("get after release err = %v, want ErrNotFound", err)
	}
}
