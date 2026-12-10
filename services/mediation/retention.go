package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

// cdrRetentionDays is the `cdr` class period from the compliance manifest.
const cdrRetentionDays = 90

// cdrClass prunes the mediation CDR ledger. cdrs.created_at is the CDR's
// arrival time and is immutable (only `published` is ever updated), so it is
// the age column. The batch size is $2, the final placeholder Run appends;
// ORDER BY stays inside the subquery so a dry run can count it.
var cdrClass = retention.Class{
	ID: "cdr",
	Steps: []retention.Step{{
		Name: "cdrs",
		SQL: `DELETE FROM cdrs WHERE call_id IN (
	SELECT call_id FROM cdrs WHERE created_at < $1 ORDER BY created_at, call_id LIMIT $2)`,
		Args: func(now time.Time) []any {
			return []any{now.Add(-cdrRetentionDays * 24 * time.Hour)}
		},
	}},
}

// RunRetention prunes every step of the CDR class once. Counts are rows
// deleted (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, cdrClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", cdrClass.ID, "held", res.Held,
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
				slog.Error("retention run failed", "class", cdrClass.ID, "err", err)
			}
		}
	}
}
