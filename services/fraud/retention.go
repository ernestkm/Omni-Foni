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
	fraudSecurityClassID = "fraud_security"
	fraudRetentionDays   = 365
	dayLayout            = "2006-01-02"
)

func fraudCutoff(now time.Time) time.Time {
	return now.Add(-fraudRetentionDays * 24 * time.Hour)
}

// The fraud security tables are independent (no foreign keys), so the steps
// are ordered children first only to keep the declared plan stable. Each step
// prunes by its own immutable timestamp (daily_usage by its day) and orders
// oldest-first inside the subquery, so a dry run can count the same predicate.

var alertsPruneStep = retention.Step{
	Name: "alerts",
	SQL: `DELETE FROM alerts WHERE alert_id IN (
	SELECT alert_id FROM alerts WHERE created_at < $1
	ORDER BY created_at, alert_id LIMIT $2)`,
	Args: func(now time.Time) []any { return []any{fraudCutoff(now)} },
}

var processedCdrsPruneStep = retention.Step{
	Name: "processed_cdrs",
	SQL: `DELETE FROM processed_cdrs WHERE call_id IN (
	SELECT call_id FROM processed_cdrs WHERE processed_at < $1
	ORDER BY processed_at, call_id LIMIT $2)`,
	Args: func(now time.Time) []any { return []any{fraudCutoff(now)} },
}

var reservationsPruneStep = retention.Step{
	Name: "reservations",
	SQL: `DELETE FROM reservations WHERE call_id IN (
	SELECT call_id FROM reservations WHERE created_at < $1
	ORDER BY created_at, call_id LIMIT $2)`,
	Args: func(now time.Time) []any { return []any{fraudCutoff(now)} },
}

// daily_usage is keyed by a calendar day, so the cutoff is compared as a date.
var dailyUsagePruneStep = retention.Step{
	Name: "daily_usage",
	SQL: `DELETE FROM daily_usage WHERE (account_id, day, prefix) IN (
	SELECT account_id, day, prefix FROM daily_usage WHERE day < $1::date
	ORDER BY day, account_id, prefix LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{fraudCutoff(now).UTC().Format(dayLayout)}
	},
}

var fraudSecurityClass = retention.Class{
	ID: fraudSecurityClassID,
	Steps: []retention.Step{
		alertsPruneStep,
		processedCdrsPruneStep,
		reservationsPruneStep,
		dailyUsagePruneStep,
	},
}

// RunRetention prunes the fraud security class once. Counts are rows deleted
// (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, fraudSecurityClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", fraudSecurityClass.ID, "held", res.Held,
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
				slog.Error("retention run failed", "class", fraudSecurityClass.ID, "err", err)
			}
		}
	}
}
