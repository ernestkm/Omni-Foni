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

// resetRetention clears the outbox and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := testStore.pool.Exec(context.Background(),
		`TRUNCATE outbox, legal_holds`); err != nil {
		t.Fatal(err)
	}
}

// seedOutbox inserts one outbox row in status, created age ago.
func seedOutbox(t *testing.T, key, status string, age time.Duration) {
	t.Helper()
	var sentAt any
	if status == "sent" {
		sentAt = time.Now()
	}
	if _, err := testStore.pool.Exec(context.Background(),
		`INSERT INTO outbox (dedupe_key, channel, recipient, subject, body, status, created_at, sent_at)
		 VALUES ($1, 'email', 'ops@example.test', 'subject', 'body', $2, $3, $4)`,
		key, status, time.Now().Add(-age), sentAt); err != nil {
		t.Fatal(err)
	}
}

func outboxKeys(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := testStore.pool.Query(context.Background(), `SELECT dedupe_key FROM outbox`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	keys := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestOutboxRetentionPrunesOnlyTerminalPastPeriod: sent and failed rows older
// than 90 days are pruned, recent terminal rows and an old pending row survive.
func TestOutboxRetentionPrunesOnlyTerminalPastPeriod(t *testing.T) {
	resetRetention(t)
	seedOutbox(t, "sent-old", "sent", 91*24*time.Hour)
	seedOutbox(t, "failed-old", "failed", 91*24*time.Hour)
	seedOutbox(t, "sent-recent", "sent", 89*24*time.Hour)
	seedOutbox(t, "pending-old", "pending", 200*24*time.Hour)

	res, err := RunRetention(context.Background(), testStore.pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["outbox"]; got != 2 {
		t.Fatalf("deleted = %d, want 2", got)
	}
	keys := outboxKeys(t)
	if keys["sent-old"] || keys["failed-old"] {
		t.Fatalf("remaining = %v, old terminal rows survived", keys)
	}
	if !keys["sent-recent"] || !keys["pending-old"] {
		t.Fatalf("remaining = %v, want sent-recent and pending-old", keys)
	}
}

// TestOutboxRetentionBatchesAndRerunIsNoOp: with a batch size of one the loop
// still drains every eligible row, and a rerun deletes nothing.
func TestOutboxRetentionBatchesAndRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	seedOutbox(t, "sent-1", "sent", 120*24*time.Hour)
	seedOutbox(t, "failed-2", "failed", 100*24*time.Hour)
	seedOutbox(t, "pending", "pending", 200*24*time.Hour)
	opts := pruneOptions()
	opts.BatchSize = 1

	res, err := RunRetention(context.Background(), testStore.pool, opts)
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["outbox"]; got != 2 {
		t.Fatalf("deleted = %d, want 2", got)
	}
	if keys := outboxKeys(t); len(keys) != 1 || !keys["pending"] {
		t.Fatalf("remaining = %v, want only pending", keys)
	}

	res, err = RunRetention(context.Background(), testStore.pool, opts)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if got := res.Counts["outbox"]; got != 0 {
		t.Fatalf("rerun deleted = %d, want 0", got)
	}
}

// TestOutboxRetentionHonoursHold: an active hold pauses the class, even for a
// dry run; releasing it resumes pruning.
func TestOutboxRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	seedOutbox(t, "held", "sent", 91*24*time.Hour)

	var holdID int64
	if err := testStore.pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ($1, 'case-1', 'litigation', 'test') RETURNING hold_id`, notificationOutboxClassID).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, testStore.pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if !outboxKeys(t)["held"] {
		t.Fatal("held run deleted the outbox row")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, testStore.pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || !outboxKeys(t)["held"] {
		t.Fatal("held dry run touched the outbox row")
	}

	if _, err := testStore.pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, testStore.pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["outbox"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
	if outboxKeys(t)["held"] {
		t.Fatal("outbox row survived a released hold")
	}
}

// TestOutboxRetentionDryRunCountsWithoutDeleting: a dry run reports the
// candidate and leaves the row in place.
func TestOutboxRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	seedOutbox(t, "sent-old", "sent", 91*24*time.Hour)
	opts := pruneOptions()
	opts.DryRun = true

	res, err := RunRetention(context.Background(), testStore.pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["outbox"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted row", res)
	}
	if !outboxKeys(t)["sent-old"] {
		t.Fatal("dry run deleted the outbox row")
	}
}

// TestOutboxRetentionDeletesOldestFirst: with a batch size of one, the first
// batch removes the oldest eligible row. The context is cancelled after that
// batch so exactly one delete executes.
func TestOutboxRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	seedOutbox(t, "oldest", "sent", 120*24*time.Hour)
	seedOutbox(t, "older", "sent", 100*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(testStore.pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(testStore.pool)}, notificationOutboxClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	keys := outboxKeys(t)
	if keys["oldest"] {
		t.Fatal("first batch did not delete the oldest row")
	}
	if !keys["older"] {
		t.Fatal("first batch deleted a newer row")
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
