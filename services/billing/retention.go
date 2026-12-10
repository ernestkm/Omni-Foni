package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

// Class id and period from the compliance manifest.
const (
	billingFinancialClassID       = "billing_financial"
	billingFinancialRetentionDays = 2555
)

// periodArgs derives the prune cutoff from now. period is TEXT YYYY-MM (the
// CDR's UTC start month), so the cutoff is split into the month string (an
// index-friendly upper bound) and the exact cutoff day. $1 bounds the range
// invoice_lines_period_call_id can scan; $2 decides the boundary month.
func periodArgs(now time.Time) []any {
	cutoff := now.Add(-billingFinancialRetentionDays * 24 * time.Hour).UTC()
	return []any{cutoff.Format("2006-01"), cutoff.Format("2006-01-02")}
}

// periodExpiredSQL is the shared period predicate. It over-preserves: a period
// is deleted only once its whole month is at or before the cutoff, never while
// any day of it could still be inside the financial window. period <= $1 keeps
// the index bound; the CASE validates YYYY-MM with a real month before calling
// to_date, so a malformed legacy row is kept (never deleted on unproven age)
// and cannot wedge the ticker with a conversion error.
const periodExpiredSQL = `period <= $1 AND CASE
		WHEN period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'
		THEN to_date(period, 'YYYY-MM') + interval '1 month' <= $2::date
		ELSE false END`

// billingPeriodSteps prunes financial records period by period, invoice lines
// before the totals they feed. Both steps use the same cutoff, so a period is
// never half-pruned: each step drains its own backlog before the next runs.
var billingPeriodSteps = []retention.Step{
	{
		Name: "invoice_lines",
		SQL: `DELETE FROM invoice_lines WHERE call_id IN (
	SELECT call_id FROM invoice_lines
	WHERE ` + periodExpiredSQL + `
	ORDER BY period, call_id LIMIT $3)`,
		Args: periodArgs,
	},
	{
		Name: "cdr_period_totals",
		SQL: `DELETE FROM cdr_period_totals WHERE period IN (
	SELECT period FROM cdr_period_totals
	WHERE ` + periodExpiredSQL + `
	ORDER BY period LIMIT $3)`,
		Args: periodArgs,
	},
}

var billingFinancialClass = retention.Class{ID: billingFinancialClassID, Steps: billingPeriodSteps}

// RunRetention prunes the billing financial class once. Counts are rows
// deleted (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, billingFinancialClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", billingFinancialClass.ID, "held", res.Held,
		"dry_run", res.DryRun, "counts", res.Counts, "duration", time.Since(start))
	return res, nil
}

// RunRetentionTicker runs RunRetention every opts.Interval until ctx ends. A
// zero interval disables pruning, so the ticker is never started then.
func RunRetentionTicker(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) {
	if opts.Interval <= 0 {
		return
	}
	t := time.NewTicker(opts.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := RunRetention(ctx, pool, opts); err != nil {
				slog.Error("retention run failed", "class", billingFinancialClass.ID, "err", err)
			}
		}
	}
}
