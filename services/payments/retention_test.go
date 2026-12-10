package main

import (
	"context"
	"testing"
	"time"

	"omnifoni/retention"
)

func pruneOptions() retention.Options {
	return retention.Options{Interval: time.Hour, BatchSize: 1000}
}

// resetRetention clears the payments table and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE payments, legal_holds`); err != nil {
		t.Fatal(err)
	}
}

func seedPayment(t *testing.T, eventID string, age time.Duration, amount int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO payments (event_id, account_id, gateway, amount_minor, created_at)
		 VALUES ($1, 'acc', 'stripe', $2, $3)`,
		eventID, amount, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPaymentRetentionPrunesOnlyExpiredRows: an 8-year payment is pruned, while
// 6-year and recent payments survive.
func TestPaymentRetentionPrunesOnlyExpiredRows(t *testing.T) {
	resetRetention(t)
	seedPayment(t, "pay-old", 8*365*24*time.Hour, 100)
	seedPayment(t, "pay-retained", 6*365*24*time.Hour, 200)
	seedPayment(t, "pay-recent", 24*time.Hour, 300)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["payments"]; got != 1 {
		t.Fatalf("payments deleted = %d, want 1", got)
	}
	if n := countRows(t, `SELECT count(*) FROM payments WHERE event_id = 'pay-old'`); n != 0 {
		t.Fatal("8-year payment survived")
	}
	if n := countRows(t, `SELECT count(*) FROM payments WHERE event_id = 'pay-retained'`); n != 1 {
		t.Fatal("6-year payment was deleted")
	}
	if n := countRows(t, `SELECT count(*) FROM payments WHERE event_id = 'pay-recent'`); n != 1 {
		t.Fatal("recent payment was deleted")
	}
}

// TestRetentionHonoursHold: an active hold pauses the class, even for a dry
// run; releasing it resumes pruning.
func TestRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	seedPayment(t, "pay-held", 8*365*24*time.Hour, 100)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ('payment', 'case-1', 'litigation', 'test') RETURNING hold_id`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if n := countRows(t, `SELECT count(*) FROM payments`); n != 1 {
		t.Fatal("held run deleted the payment")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || countRows(t, `SELECT count(*) FROM payments`) != 1 {
		t.Fatal("held dry run touched the payment")
	}

	if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["payments"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
}

// TestRetentionDryRunCountsWithoutDeleting: a dry run reports the candidate
// and leaves the row in place.
func TestRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	seedPayment(t, "pay-old", 8*365*24*time.Hour, 100)

	opts := pruneOptions()
	opts.DryRun = true
	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["payments"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted row", res)
	}
	if n := countRows(t, `SELECT count(*) FROM payments`); n != 1 {
		t.Fatal("dry run deleted the payment")
	}
}

// TestRetentionRerunIsNoOp: the second run deletes nothing.
func TestRetentionRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	seedPayment(t, "pay-old", 8*365*24*time.Hour, 100)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if res.Counts["payments"] != 1 {
		t.Fatalf("first run deleted = %d, want 1", res.Counts["payments"])
	}
	res, err = RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	for step, n := range res.Counts {
		if n != 0 {
			t.Fatalf("rerun %s deleted %d, want 0", step, n)
		}
	}
}

// TestRetentionDeletesOldestFirst: with a batch of one, the first batch
// removes the oldest payment. The context is cancelled after that batch.
func TestRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	seedPayment(t, "pay-oldest", 9*365*24*time.Hour, 100)
	seedPayment(t, "pay-older", 8*365*24*time.Hour, 200)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, paymentClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	if n := countRows(t, `SELECT count(*) FROM payments WHERE event_id = 'pay-oldest'`); n != 0 {
		t.Fatal("first batch did not delete the oldest payment")
	}
	if n := countRows(t, `SELECT count(*) FROM payments WHERE event_id = 'pay-older'`); n != 1 {
		t.Fatal("first batch deleted a newer payment")
	}
}

// cancelAfterFirstExec delegates to a real DB and cancels the run context right
// after its first Exec, so a batched run stops after exactly one batch.
type cancelAfterFirstExec struct {
	retention.DB
	cancel context.CancelFunc
	execs  int
}

func (c *cancelAfterFirstExec) Exec(ctx context.Context, sql string, args ...any) (retention.CommandTag, error) {
	tag, err := c.DB.Exec(ctx, sql, args...)
	c.execs++
	if c.execs == 1 {
		c.cancel()
	}
	return tag, err
}

// TestRetentionTickerDisabledWhenIntervalZero: a zero interval returns without
// touching any row (the ticker is never started).
func TestRetentionTickerDisabledWhenIntervalZero(t *testing.T) {
	resetRetention(t)
	seedPayment(t, "pay-old", 8*365*24*time.Hour, 100)

	done := make(chan struct{})
	go func() {
		RunRetentionTicker(context.Background(), pool, retention.Options{Interval: 0})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ticker with a zero interval did not return")
	}
	if n := countRows(t, `SELECT count(*) FROM payments`); n != 1 {
		t.Fatal("disabled ticker deleted the payment")
	}
}
