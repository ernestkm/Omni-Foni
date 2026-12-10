package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

// reportArtifactClassID is the `report_artifact` class from the compliance
// manifest. Its period stays configurable through REPORTS_SCHED_RETENTION_DAYS.
const reportArtifactClassID = "report_artifact"

// artifactRetentionClass builds the class for a period of days. created_at is
// the artifact's creation time and never changes, so it is the age column.
func artifactRetentionClass(days int) retention.Class {
	return retention.Class{
		ID: reportArtifactClassID,
		Steps: []retention.Step{{
			Name: "report_artifacts",
			SQL: `DELETE FROM report_artifacts WHERE artifact_id IN (
	SELECT artifact_id FROM report_artifacts WHERE created_at < $1
	ORDER BY created_at, artifact_id LIMIT $2)`,
			Args: func(now time.Time) []any {
				return []any{now.AddDate(0, 0, -days)}
			},
		}},
	}
}

// RunArtifactRetention prunes report artifacts older than days once, honouring
// the legal-hold interlock. Counts are rows deleted (or counted in a dry run);
// logs carry counts only, never artifact contents.
func RunArtifactRetention(ctx context.Context, pool *pgxpool.Pool, days int, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	class := artifactRetentionClass(days)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, class, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", class.ID, "held", res.Held,
		"dry_run", res.DryRun, "counts", res.Counts, "duration", time.Since(start))
	return res, nil
}

// RunArtifactRetentionTicker runs RunArtifactRetention every opts.Interval
// until ctx ends. A zero interval disables pruning, so the ticker is never
// started then.
func RunArtifactRetentionTicker(ctx context.Context, pool *pgxpool.Pool, days int, opts retention.Options) {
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
			if _, err := RunArtifactRetention(ctx, pool, days, opts); err != nil {
				slog.Error("retention run failed", "class", reportArtifactClassID, "err", err)
			}
		}
	}
}
