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
	notificationOutboxClassID       = "notification_outbox"
	notificationOutboxRetentionDays = 90
)

// outboxPruneStep deletes terminal outbox rows older than the period, oldest
// first. A pending row is still work to do and is never eligible, however old.
var outboxPruneStep = retention.Step{
	Name: "outbox",
	SQL: `DELETE FROM outbox WHERE notification_id IN (
	SELECT notification_id FROM outbox
	WHERE status IN ('sent', 'failed') AND created_at < $1
	ORDER BY created_at, notification_id LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-notificationOutboxRetentionDays * 24 * time.Hour)}
	},
}

var notificationOutboxClass = retention.Class{
	ID:    notificationOutboxClassID,
	Steps: []retention.Step{outboxPruneStep},
}

// RunRetention prunes the notification outbox class once. Counts are rows
// deleted (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, notificationOutboxClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", notificationOutboxClass.ID, "held", res.Held,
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
				slog.Error("retention run failed", "class", notificationOutboxClass.ID, "err", err)
			}
		}
	}
}
