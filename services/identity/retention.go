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
	identitySessionClassID       = "identity_session"
	identitySessionRetentionDays = 1
)

// sessionPruneStep deletes sessions that expired more than a day ago, oldest
// first. expires_at is immutable and a live session is in the future, so it is
// never eligible regardless of how old the row is.
var sessionPruneStep = retention.Step{
	Name: "sessions",
	SQL: `DELETE FROM sessions WHERE token IN (
	SELECT token FROM sessions WHERE expires_at < $1
	ORDER BY expires_at, token LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-identitySessionRetentionDays * 24 * time.Hour)}
	},
}

// resetTokenPruneStep deletes reset tokens more than a day past expiry, used
// or not. Expired tokens can never authenticate anything.
var resetTokenPruneStep = retention.Step{
	Name: "password_reset_tokens",
	SQL: `DELETE FROM password_reset_tokens WHERE token_hash IN (
	SELECT token_hash FROM password_reset_tokens WHERE expires_at < $1
	ORDER BY expires_at, token_hash LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-identitySessionRetentionDays * 24 * time.Hour)}
	},
}

var identitySessionClass = retention.Class{
	ID:    identitySessionClassID,
	Steps: []retention.Step{sessionPruneStep, resetTokenPruneStep},
}

// RunRetention prunes the identity session class once. Counts are rows deleted
// (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	res, err := retention.Run(ctx, db, retention.PostgresHolds{DB: db}, identitySessionClass, opts, slog.Default())
	if err != nil {
		return res, err
	}
	slog.Info("retention run", "class", identitySessionClass.ID, "held", res.Held,
		"dry_run", res.DryRun, "counts", res.Counts, "duration", time.Since(start))
	return res, nil
}

// RunRetentionTicker runs the session prune and then the account-closure job
// every opts.Interval until ctx ends. A zero interval disables both, so the
// ticker is never started then.
func RunRetentionTicker(ctx context.Context, pool *pgxpool.Pool, opts retention.Options, closureGraceDays int) {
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
				slog.Error("retention run failed", "class", identitySessionClass.ID, "err", err)
			}
			if _, err := RunClosure(ctx, pool, closureGraceDays, "system", opts.DryRun); err != nil {
				slog.Error("retention run failed", "class", identityClassID, "err", err)
			}
		}
	}
}
