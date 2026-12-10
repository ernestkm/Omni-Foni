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
	paymentClassID       = "payment"
	paymentRetentionDays = 2555
)

// paymentPruneStep deletes payments past the financial period, oldest first.
// created_at is the gateway receipt time and never changes after insert.
var paymentPruneStep = retention.Step{
	Name: "payments",
	SQL: `DELETE FROM payments WHERE payment_id IN (
	SELECT payment_id FROM payments WHERE created_at < $1
	ORDER BY created_at, payment_id LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-paymentRetentionDays * 24 * time.Hour)}
	},
}

var paymentClass = retention.Class{ID: paymentClassID, Steps: []retention.Step{paymentPruneStep}}

// RunRetention prunes the payment class once. Counts are rows deleted (or
// counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, paymentClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", paymentClass.ID, "held", res.Held,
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
				slog.Error("retention run failed", "class", paymentClass.ID, "err", err)
			}
		}
	}
}
