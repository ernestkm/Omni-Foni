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
	sbcSecurityClassID = "sbc_security"
	sbcRetentionDays   = 30
)

func sbcCutoff(now time.Time) time.Time {
	return now.Add(-sbcRetentionDays * 24 * time.Hour)
}

// authFailuresPruneStep deletes old authentication failures. The table has no
// key, so the oldest-first batch targets ctid (rows are append-only and never
// updated, so a ctid is stable for the lifetime of the delete). The ARRAY form
// makes the batch an InitPlan the outer delete probes with a Tid Scan, instead
// of an IN subquery the planner may turn into a hash join over the whole table.
var authFailuresPruneStep = retention.Step{
	Name: "auth_failures",
	SQL: `DELETE FROM auth_failures WHERE ctid = ANY (ARRAY(
	SELECT ctid FROM auth_failures WHERE failed_at < $1
	ORDER BY failed_at, source_ip LIMIT $2))`,
	Args: func(now time.Time) []any { return []any{sbcCutoff(now)} },
}

// activeCallsPruneStep removes only stale leftovers: a row older than the
// period whose end was never recorded. A fresh in-flight call is always inside
// the window and therefore survives.
var activeCallsPruneStep = retention.Step{
	Name: "active_calls",
	SQL: `DELETE FROM active_calls WHERE call_id IN (
	SELECT call_id FROM active_calls WHERE started_at < $1
	ORDER BY started_at, call_id LIMIT $2)`,
	Args: func(now time.Time) []any { return []any{sbcCutoff(now)} },
}

var sbcSecurityClass = retention.Class{
	ID:    sbcSecurityClassID,
	Steps: []retention.Step{authFailuresPruneStep, activeCallsPruneStep},
}

// RunRetention prunes the SBC security class once. Counts are rows deleted (or
// counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, sbcSecurityClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", sbcSecurityClass.ID, "held", res.Held,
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
				slog.Error("retention run failed", "class", sbcSecurityClass.ID, "err", err)
			}
		}
	}
}
