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

// retentionPool opens the dev fraud DB, applies migrations and clears every
// pruned table plus the hold interlock.
func retentionPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), fraudDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := (&Store{pool: pool}).Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	resetRetention(t, pool)
	return pool
}

func resetRetention(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE alerts, processed_cdrs, reservations, daily_usage, legal_holds`); err != nil {
		t.Fatal(err)
	}
}

func seedSecurityRows(t *testing.T, pool *pgxpool.Pool, suffix string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	day := at.UTC().Format("2006-01-02")
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`INSERT INTO alerts (call_id, account_id, risk_score, risk_level, reasons, rule_version, created_at)
		 VALUES ($1, 'acc', 10, 'low', '{}', 'v1', $2)`, "call-"+suffix, at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO processed_cdrs (call_id, account_id, destination, cli, seconds, amount_minor, processed_at)
		 VALUES ($1, 'acc', '2711', '2710', 1, 1, $2)`, "call-"+suffix, at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO reservations (call_id, account_id, day, prefix, created_at)
		 VALUES ($1, 'acc', $2::date, '', $3)`, "call-"+suffix, day, at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO daily_usage (account_id, day, prefix, completed)
		 VALUES ('acc', $1::date, $2, 1)`, day, "p-"+suffix); err != nil {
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

// TestFraudRetentionPrunesOnlyExpiredRows: 366-day rows in every child table are
// pruned; 364-day rows survive.
func TestFraudRetentionPrunesOnlyExpiredRows(t *testing.T) {
	pool := retentionPool(t)
	seedSecurityRows(t, pool, "old", 366*24*time.Hour)
	seedSecurityRows(t, pool, "recent", 364*24*time.Hour)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	for _, step := range []string{"alerts", "processed_cdrs", "reservations", "daily_usage"} {
		if got := res.Counts[step]; got != 1 {
			t.Fatalf("%s deleted = %d, want 1", step, got)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM `+step+` WHERE `+ageColumn(step)+` < $1`,
			time.Now().Add(-365*24*time.Hour)); n != 0 {
			t.Fatalf("%s kept an expired row", step)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM `+step); n != 1 {
			t.Fatalf("%s remaining = %d, want the recent row only", step, n)
		}
	}
}

// ageColumn maps a step to the timestamp/date column it prunes by.
func ageColumn(step string) string {
	switch step {
	case "alerts":
		return "created_at"
	case "processed_cdrs":
		return "processed_at"
	case "reservations":
		return "created_at"
	default:
		return "day"
	}
}

// TestRetentionHonoursHold: an active hold pauses the class, even for a dry
// run; releasing it resumes pruning.
func TestRetentionHonoursHold(t *testing.T) {
	pool := retentionPool(t)
	ctx := context.Background()
	seedSecurityRows(t, pool, "held", 366*24*time.Hour)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ('fraud_security', 'case-1', 'litigation', 'test') RETURNING hold_id`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM alerts`); n != 1 {
		t.Fatal("held run deleted an alert")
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
	if res.Counts["alerts"] != 1 {
		t.Fatalf("alerts deleted after release = %d, want 1", res.Counts["alerts"])
	}
}

// TestRetentionDryRunCountsWithoutDeleting: a dry run reports the candidates
// and leaves every row in place.
func TestRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	pool := retentionPool(t)
	seedSecurityRows(t, pool, "old", 366*24*time.Hour)

	opts := pruneOptions()
	opts.DryRun = true
	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun {
		t.Fatal("DryRun = false, want true")
	}
	for _, step := range []string{"alerts", "processed_cdrs", "reservations", "daily_usage"} {
		if res.Counts[step] != 1 {
			t.Fatalf("dry run %s = %d, want 1", step, res.Counts[step])
		}
	}
	for _, table := range []string{"alerts", "processed_cdrs", "reservations", "daily_usage"} {
		if n := countRows(t, pool, `SELECT count(*) FROM `+table); n != 1 {
			t.Fatalf("dry run deleted from %s", table)
		}
	}
}

// TestRetentionRerunIsNoOp: the second run deletes nothing.
func TestRetentionRerunIsNoOp(t *testing.T) {
	pool := retentionPool(t)
	seedSecurityRows(t, pool, "old", 366*24*time.Hour)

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

// TestRetentionDeletesOldestFirst: with a batch of one, the first alerts batch
// removes the oldest alert. The context is cancelled after that batch.
func TestRetentionDeletesOldestFirst(t *testing.T) {
	pool := retentionPool(t)
	seedSecurityRows(t, pool, "oldest", 400*24*time.Hour)
	seedSecurityRows(t, pool, "older", 390*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, fraudSecurityClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	if n := countRows(t, pool, `SELECT count(*) FROM alerts WHERE call_id = 'call-oldest'`); n != 0 {
		t.Fatal("first batch did not delete the oldest alert")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM alerts WHERE call_id = 'call-older'`); n != 1 {
		t.Fatal("first batch deleted a newer alert")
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
	seedSecurityRows(t, pool, "old", 366*24*time.Hour)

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
	if n := countRows(t, pool, `SELECT count(*) FROM alerts`); n != 1 {
		t.Fatal("disabled ticker deleted an alert")
	}
}
