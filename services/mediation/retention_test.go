package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

func pruneOptions() retention.Options {
	return retention.Options{Interval: time.Hour, BatchSize: 1000}
}

// seedCDR inserts one ledger row aged by age.
func seedCDR(t *testing.T, pool *pgxpool.Pool, callID string, age time.Duration) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO cdrs (call_id, published, created_at) VALUES ($1, true, $2)`,
		callID, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

func cdrIDs(t *testing.T, pool *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT call_id FROM cdrs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func truncateHolds(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE legal_holds`); err != nil {
		t.Fatal(err)
	}
}

// TestCDRRetentionPrunesOnlyExpiredRows: a 91-day-old CDR is pruned, an
// 89-day-old one survives.
func TestCDRRetentionPrunesOnlyExpiredRows(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	seedCDR(t, pool, "cdr-old", 91*24*time.Hour)
	seedCDR(t, pool, "cdr-new", 89*24*time.Hour)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["cdrs"]; got != 1 {
		t.Fatalf("deleted = %d, want 1", got)
	}
	ids := cdrIDs(t, pool)
	if ids["cdr-old"] {
		t.Fatal("91-day-old CDR survived")
	}
	if !ids["cdr-new"] {
		t.Fatal("89-day-old CDR was deleted")
	}
}

// TestCDRRetentionBatchesAndRerunIsNoOp: with a batch size of one the loop
// still drains every expired row, and a rerun deletes nothing.
func TestCDRRetentionBatchesAndRerunIsNoOp(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	seedCDR(t, pool, "cdr-old-1", 100*24*time.Hour)
	seedCDR(t, pool, "cdr-old-2", 95*24*time.Hour)
	seedCDR(t, pool, "cdr-new", 89*24*time.Hour)
	opts := pruneOptions()
	opts.BatchSize = 1

	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["cdrs"]; got != 2 {
		t.Fatalf("deleted = %d, want 2", got)
	}
	if ids := cdrIDs(t, pool); len(ids) != 1 || !ids["cdr-new"] {
		t.Fatalf("remaining = %v, want only cdr-new", ids)
	}

	res, err = RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if got := res.Counts["cdrs"]; got != 0 {
		t.Fatalf("rerun deleted = %d, want 0", got)
	}
}

// TestCDRRetentionHonoursHold: an active hold pauses the class, even for a dry
// run; releasing it resumes pruning.
func TestCDRRetentionHonoursHold(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	ctx := context.Background()
	seedCDR(t, pool, "cdr-held", 91*24*time.Hour)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ('cdr', 'case-1', 'litigation', 'test') RETURNING hold_id`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if !cdrIDs(t, pool)["cdr-held"] {
		t.Fatal("held run deleted the CDR")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || !cdrIDs(t, pool)["cdr-held"] {
		t.Fatal("held dry run touched the CDR")
	}

	if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["cdrs"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
	if cdrIDs(t, pool)["cdr-held"] {
		t.Fatal("CDR survived a released hold")
	}
}

// TestCDRRetentionDeletesOldestFirst: with a batch size of one, the first
// batch removes the oldest expired row, not merely any expired row. The
// context is cancelled after that batch so exactly one delete executes.
func TestCDRRetentionDeletesOldestFirst(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	seedCDR(t, pool, "cdr-oldest", 100*24*time.Hour)
	seedCDR(t, pool, "cdr-older", 95*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, cdrClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	ids := cdrIDs(t, pool)
	if ids["cdr-oldest"] {
		t.Fatal("first batch did not delete the oldest row")
	}
	if !ids["cdr-older"] {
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

// TestCDRRetentionPrunesUnpublishedLedgerRow pins the intentional age-only
// behavior: the ledger row is the local dedup, but downstream (billing by
// call_id) dedups too, so an unpublished row past the period is not kept
// forever.
func TestCDRRetentionPrunesUnpublishedLedgerRow(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO cdrs (call_id, published, created_at) VALUES ($1, false, $2)`,
		"cdr-unpublished", time.Now().Add(-91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["cdrs"]; got != 1 {
		t.Fatalf("deleted = %d, want 1", got)
	}
	if cdrIDs(t, pool)["cdr-unpublished"] {
		t.Fatal("unpublished 91-day-old CDR survived")
	}
}

// TestCDRRetentionDryRunCountsWithoutDeleting: a dry run reports the candidate
// and leaves the row in place.
func TestCDRRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	pool := newPool(t)
	truncateHolds(t, pool)
	seedCDR(t, pool, "cdr-old", 91*24*time.Hour)
	opts := pruneOptions()
	opts.DryRun = true

	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["cdrs"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted row", res)
	}
	if !cdrIDs(t, pool)["cdr-old"] {
		t.Fatal("dry run deleted the CDR")
	}
}
