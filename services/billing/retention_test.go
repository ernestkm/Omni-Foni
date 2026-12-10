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

// resetRetention clears the billing money tables and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE invoice_lines, cdr_period_totals, legal_holds`); err != nil {
		t.Fatal(err)
	}
}

// periodFor renders an age as the invoice period the billing consumer would
// have stored: the UTC year-month of the CDR start.
func periodFor(age time.Duration) string {
	return time.Now().Add(-age).UTC().Format("2006-01")
}

func seedInvoiceLine(t *testing.T, callID, period string, amount int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO invoice_lines (call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
		 VALUES ($1, 'acc', $2, 60, $3, 1)`,
		callID, period, amount); err != nil {
		t.Fatal(err)
	}
}

func seedPeriodTotal(t *testing.T, period string, count, sum int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO cdr_period_totals (period, cdr_count, amount_sum) VALUES ($1, $2, $3)`,
		period, count, sum); err != nil {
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

// TestFinancialRetentionPrunesOnlyExpiredPeriods: an 8-year period is pruned
// from invoice_lines and cdr_period_totals, while 6-year and recent periods are
// kept and a retained period's totals are unchanged.
func TestFinancialRetentionPrunesOnlyExpiredPeriods(t *testing.T) {
	resetRetention(t)
	old := periodFor(8 * 365 * 24 * time.Hour)
	retained := periodFor(6 * 365 * 24 * time.Hour)
	recent := periodFor(24 * time.Hour)

	seedInvoiceLine(t, "old", old, 100)
	seedPeriodTotal(t, old, 1, 100)
	seedInvoiceLine(t, "retained", retained, 200)
	seedPeriodTotal(t, retained, 1, 200)
	seedInvoiceLine(t, "recent", recent, 300)
	seedPeriodTotal(t, recent, 1, 300)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["invoice_lines"]; got != 1 {
		t.Fatalf("invoice lines deleted = %d, want 1", got)
	}
	if got := res.Counts["cdr_period_totals"]; got != 1 {
		t.Fatalf("period totals deleted = %d, want 1", got)
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE period = $1`, old); n != 0 {
		t.Fatal("8-year invoice line survived")
	}
	if n := countRows(t, `SELECT count(*) FROM cdr_period_totals WHERE period = $1`, old); n != 0 {
		t.Fatal("8-year period total survived")
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE period = $1`, retained); n != 1 {
		t.Fatal("6-year invoice line was deleted")
	}
	var sum int64
	if err := pool.QueryRow(context.Background(),
		`SELECT amount_sum FROM cdr_period_totals WHERE period = $1`, retained).Scan(&sum); err != nil {
		t.Fatalf("retained period total: %v", err)
	}
	if sum != 200 {
		t.Fatalf("retained period total = %d, want 200 (unchanged)", sum)
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE period = $1`, recent); n != 1 {
		t.Fatal("recent invoice line was deleted")
	}
}

// TestRetentionHonoursHold: an active hold pauses the class, even for a dry
// run; releasing it resumes pruning.
func TestRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	old := periodFor(8 * 365 * 24 * time.Hour)
	seedInvoiceLine(t, "old", old, 100)
	seedPeriodTotal(t, old, 1, 100)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ('billing_financial', 'case-1', 'litigation', 'test') RETURNING hold_id`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines`); n != 1 {
		t.Fatal("held run deleted the invoice line")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || countRows(t, `SELECT count(*) FROM invoice_lines`) != 1 {
		t.Fatal("held dry run touched the invoice line")
	}

	if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["invoice_lines"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
}

// TestRetentionDryRunCountsWithoutDeleting: a dry run reports candidates and
// leaves every row in place.
func TestRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	old := periodFor(8 * 365 * 24 * time.Hour)
	seedInvoiceLine(t, "old", old, 100)
	seedPeriodTotal(t, old, 1, 100)

	opts := pruneOptions()
	opts.DryRun = true
	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["invoice_lines"] != 1 || res.Counts["cdr_period_totals"] != 1 {
		t.Fatalf("dry run result = %+v, want one invoice line and one total counted", res)
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines`); n != 1 {
		t.Fatal("dry run deleted the invoice line")
	}
	if n := countRows(t, `SELECT count(*) FROM cdr_period_totals`); n != 1 {
		t.Fatal("dry run deleted the period total")
	}
}

// TestRetentionRerunIsNoOp: the second run deletes nothing.
func TestRetentionRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	old := periodFor(8 * 365 * 24 * time.Hour)
	seedInvoiceLine(t, "old", old, 100)
	seedPeriodTotal(t, old, 1, 100)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if res.Counts["invoice_lines"] != 1 || res.Counts["cdr_period_totals"] != 1 {
		t.Fatalf("first run counts = %v, want one of each", res.Counts)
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
// removes the oldest expired period. The context is cancelled after that batch.
func TestRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	oldest := periodFor(9 * 365 * 24 * time.Hour)
	older := periodFor(8 * 365 * 24 * time.Hour)
	seedInvoiceLine(t, "oldest", oldest, 100)
	seedInvoiceLine(t, "older", older, 200)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, billingFinancialClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE call_id = 'oldest'`); n != 0 {
		t.Fatal("first batch did not delete the oldest invoice line")
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE call_id = 'older'`); n != 1 {
		t.Fatal("first batch deleted a newer invoice line")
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

// monthBefore returns the YYYY-MM month preceding period.
func monthBefore(t *testing.T, period string) string {
	t.Helper()
	p, err := time.Parse("2006-01", period)
	if err != nil {
		t.Fatal(err)
	}
	return p.AddDate(0, -1, 0).Format("2006-01")
}

// TestRetentionOverPreservesCutoffMonth pins the boundary ruling with a fixed
// clock: a period whose month end is after the cutoff survives even though its
// first day is already past the window, while an older period is deleted.
func TestRetentionOverPreservesCutoffMonth(t *testing.T) {
	resetRetention(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	args := periodArgs(now)
	cutoffMonth, cutoffDay := args[0].(string), args[1].(string)
	if n := countRows(t, `SELECT CASE WHEN to_date($2, 'YYYY-MM') + interval '1 month' > $1::date THEN 1 ELSE 0 END`,
		cutoffDay, cutoffMonth); n != 1 {
		t.Fatalf("cutoff month %s does not end after %s; the boundary case is not exercised", cutoffMonth, cutoffDay)
	}
	older := monthBefore(t, cutoffMonth)
	seedInvoiceLine(t, "boundary", cutoffMonth, 100)
	seedPeriodTotal(t, cutoffMonth, 1, 100)
	seedInvoiceLine(t, "older", older, 200)
	seedPeriodTotal(t, older, 1, 200)

	steps := make([]retention.Step, len(billingPeriodSteps))
	for i, s := range billingPeriodSteps {
		s.Args = func(time.Time) []any { return periodArgs(now) }
		steps[i] = s
	}
	class := retention.Class{ID: billingFinancialClassID, Steps: steps}
	if _, err := retention.Run(context.Background(), retention.Adapt(pool),
		retention.PostgresHolds{DB: retention.Adapt(pool)}, class, pruneOptions(), nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE period = $1`, cutoffMonth); n != 1 {
		t.Fatal("boundary month invoice line was deleted before its month ended")
	}
	if n := countRows(t, `SELECT count(*) FROM cdr_period_totals WHERE period = $1`, cutoffMonth); n != 1 {
		t.Fatal("boundary month totals were deleted before its month ended")
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines WHERE period = $1`, older); n != 0 {
		t.Fatal("older invoice line survived")
	}
	if n := countRows(t, `SELECT count(*) FROM cdr_period_totals WHERE period = $1`, older); n != 0 {
		t.Fatal("older period totals survived")
	}
}

// TestRetentionKeepsMalformedPeriods: a legacy period that is not a real
// YYYY-MM is kept, and does not fail (wedge) the run.
func TestRetentionKeepsMalformedPeriods(t *testing.T) {
	resetRetention(t)
	seedInvoiceLine(t, "malformed-1", "2019-00", 100)
	seedPeriodTotal(t, "2019-00", 1, 100)
	seedInvoiceLine(t, "malformed-2", "not-a-month", 200)
	seedPeriodTotal(t, "not-a-month", 1, 200)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if res.Counts["invoice_lines"] != 0 || res.Counts["cdr_period_totals"] != 0 {
		t.Fatalf("malformed periods were deleted: %v", res.Counts)
	}
	if n := countRows(t, `SELECT count(*) FROM invoice_lines`); n != 2 {
		t.Fatalf("remaining invoice lines = %d, want 2", n)
	}
}

// TestRetentionTickerDisabledWhenIntervalZero: a zero interval returns without
// touching any row (the ticker is never started).
func TestRetentionTickerDisabledWhenIntervalZero(t *testing.T) {
	resetRetention(t)
	seedInvoiceLine(t, "old", periodFor(8*365*24*time.Hour), 100)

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
	if n := countRows(t, `SELECT count(*) FROM invoice_lines`); n != 1 {
		t.Fatal("disabled ticker deleted the invoice line")
	}
}
