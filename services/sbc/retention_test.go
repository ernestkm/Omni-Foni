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

// retentionPool opens the dev SBC DB, applies migrations and clears the pruned
// tables plus the hold interlock.
func retentionPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	resetRetention(t, pool)
	return pool
}

func resetRetention(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE auth_failures, active_calls, legal_holds`); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func seedAuthFailure(t *testing.T, pool *pgxpool.Pool, ip string, age time.Duration) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO auth_failures (source_ip, failed_at) VALUES ($1, $2)`,
		ip, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

func seedActiveCall(t *testing.T, pool *pgxpool.Pool, id string, age time.Duration) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO active_calls (call_id, trunk_id, started_at) VALUES ($1, 'trunk', $2)`,
		id, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

// TestSBCRetentionPrunesOnlyExpiredRows: a 31-day auth failure is pruned while a
// 29-day one survives; a 31-day stale active call is pruned while a fresh
// in-flight call survives.
func TestSBCRetentionPrunesOnlyExpiredRows(t *testing.T) {
	pool := retentionPool(t)
	seedAuthFailure(t, pool, "10.0.0.1", 31*24*time.Hour)
	seedAuthFailure(t, pool, "10.0.0.2", 29*24*time.Hour)
	seedActiveCall(t, pool, "call-stale", 31*24*time.Hour)
	seedActiveCall(t, pool, "call-live", time.Minute)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if res.Counts["auth_failures"] != 1 {
		t.Fatalf("auth_failures deleted = %d, want 1", res.Counts["auth_failures"])
	}
	if res.Counts["active_calls"] != 1 {
		t.Fatalf("active_calls deleted = %d, want 1", res.Counts["active_calls"])
	}
	if n := countRows(t, pool, `SELECT count(*) FROM auth_failures`); n != 1 {
		t.Fatalf("remaining auth_failures = %d, want 1", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM auth_failures WHERE source_ip = '10.0.0.2'`); n != 1 {
		t.Fatal("recent auth failure was deleted")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM active_calls WHERE call_id = 'call-live'`); n != 1 {
		t.Fatal("fresh active call was deleted")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM active_calls`); n != 1 {
		t.Fatalf("remaining active_calls = %d, want only the live call", n)
	}
}

// TestRetentionHonoursHold: an active hold pauses the class, even for a dry
// run; releasing it resumes pruning.
func TestRetentionHonoursHold(t *testing.T) {
	pool := retentionPool(t)
	ctx := context.Background()
	seedAuthFailure(t, pool, "10.0.0.1", 31*24*time.Hour)
	seedActiveCall(t, pool, "call-stale", 31*24*time.Hour)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ('sbc_security', 'case-1', 'litigation', 'test') RETURNING hold_id`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM auth_failures`); n != 1 {
		t.Fatal("held run deleted the auth failure")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM active_calls`); n != 1 {
		t.Fatal("held run deleted the stale active call")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || len(res.Counts) != 0 {
		t.Fatalf("held dry run result = %+v, want held with no counts", res)
	}

	if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if res.Counts["auth_failures"] != 1 || res.Counts["active_calls"] != 1 {
		t.Fatalf("after release counts = %v, want one of each", res.Counts)
	}
}

// TestRetentionDryRunCountsWithoutDeleting: a dry run reports the candidates
// and leaves every row in place.
func TestRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	pool := retentionPool(t)
	seedAuthFailure(t, pool, "10.0.0.1", 31*24*time.Hour)
	seedActiveCall(t, pool, "call-stale", 31*24*time.Hour)

	opts := pruneOptions()
	opts.DryRun = true
	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["auth_failures"] != 1 || res.Counts["active_calls"] != 1 {
		t.Fatalf("dry run result = %+v, want one of each counted", res)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM auth_failures`); n != 1 {
		t.Fatal("dry run deleted the auth failure")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM active_calls`); n != 1 {
		t.Fatal("dry run deleted the active call")
	}
}

// TestRetentionRerunIsNoOp: the second run deletes nothing.
func TestRetentionRerunIsNoOp(t *testing.T) {
	pool := retentionPool(t)
	seedAuthFailure(t, pool, "10.0.0.1", 31*24*time.Hour)
	seedActiveCall(t, pool, "call-stale", 31*24*time.Hour)

	if _, err := RunRetention(context.Background(), pool, pruneOptions()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	for step, n := range res.Counts {
		if n != 0 {
			t.Fatalf("rerun %s deleted %d, want 0", step, n)
		}
	}
}

// TestRetentionDeletesOldestFirst: with a batch of one, the first active-call
// batch removes the oldest stale call. The context is cancelled after it.
func TestRetentionDeletesOldestFirst(t *testing.T) {
	pool := retentionPool(t)
	seedActiveCall(t, pool, "call-oldest", 40*24*time.Hour)
	seedActiveCall(t, pool, "call-older", 35*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	class := retention.Class{ID: sbcSecurityClassID, Steps: []retention.Step{activeCallsPruneStep}}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, class, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	if n := countRows(t, pool, `SELECT count(*) FROM active_calls WHERE call_id = 'call-oldest'`); n != 0 {
		t.Fatal("first batch did not delete the oldest active call")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM active_calls WHERE call_id = 'call-older'`); n != 1 {
		t.Fatal("first batch deleted a newer active call")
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
	pool := retentionPool(t)
	seedAuthFailure(t, pool, "10.0.0.1", 31*24*time.Hour)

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
	if n := countRows(t, pool, `SELECT count(*) FROM auth_failures`); n != 1 {
		t.Fatal("disabled ticker deleted the auth failure")
	}
}
