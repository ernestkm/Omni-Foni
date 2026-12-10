package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

// Class ids and periods from the compliance manifest.
const (
	chargingSessionClassID   = "charging_session"
	chargingFinancialClassID = "charging_financial"

	chargingSessionRetentionDays   = 90
	chargingFinancialRetentionDays = 2555
)

// ledgerPruneStep deletes ledger rows past the financial period, oldest first.
// created_at is the charge timestamp; a ledger row never changes after insert.
var ledgerPruneStep = retention.Step{
	Name: "ledger",
	SQL: `DELETE FROM ledger WHERE ledger_id IN (
	SELECT ledger_id FROM ledger WHERE created_at < $1
	ORDER BY created_at, ledger_id LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-chargingFinancialRetentionDays * 24 * time.Hour)}
	},
}

// sessionPruneStep deletes sessions past the session period. Only released
// sessions are eligible: an unreleased session is still an open reservation and
// is kept no matter how old (financial safety over completeness).
var sessionPruneStep = retention.Step{
	Name: "sessions",
	SQL: `DELETE FROM sessions WHERE session_id IN (
	SELECT session_id FROM sessions WHERE released AND created_at < $1
	ORDER BY created_at, session_id LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-chargingSessionRetentionDays * 24 * time.Hour)}
	},
}

// accountPruneStep deletes idle accounts only with positive age evidence: at
// least one ledger row, none inside the financial period, zero balance, zero
// credit limit, and no session at all (a remaining session is either recent or
// an unreleased reservation, and either way the account is still referenced).
// A never-used account has no ledger row and is kept. The step runs before the
// ledger step so the evidence still exists when it is evaluated.
var accountPruneStep = retention.Step{
	Name: "accounts",
	SQL: `DELETE FROM accounts WHERE account_id IN (
	SELECT a.account_id FROM accounts a
	WHERE a.balance = 0 AND a.credit_limit = 0
	  AND EXISTS (SELECT 1 FROM ledger l WHERE l.account_id = a.account_id)
	  AND NOT EXISTS (SELECT 1 FROM ledger l WHERE l.account_id = a.account_id AND l.created_at >= $1)
	  AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.account_id = a.account_id)
	ORDER BY a.account_id LIMIT $2)`,
	Args: func(now time.Time) []any {
		return []any{now.Add(-chargingFinancialRetentionDays * 24 * time.Hour)}
	},
}

var (
	ledgerClass  = retention.Class{ID: chargingFinancialClassID, Steps: []retention.Step{ledgerPruneStep}}
	sessionClass = retention.Class{ID: chargingSessionClassID, Steps: []retention.Step{sessionPruneStep}}
	accountClass = retention.Class{ID: chargingFinancialClassID, Steps: []retention.Step{accountPruneStep}}
)

// chargingRetentionPlan is the execution order: sessions, accounts, ledger.
// Sessions run first so old released rows no longer reference an account, the
// account step then still sees the ledger as its age evidence, and the ledger
// is pruned last. Each entry is its own hold-scoped run so a hold on one class
// never pauses the other.
var chargingRetentionPlan = []retention.Class{sessionClass, accountClass, ledgerClass}

// RunRetention prunes the charging classes once in plan order. Counts are rows
// deleted (or counted in a dry run); logs carry counts only, never row data.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, opts retention.Options) (retention.Result, error) {
	start := time.Now()
	db := retention.Adapt(pool)
	holds := retention.PostgresHolds{DB: db}
	agg := retention.Result{Counts: map[string]int64{}, DryRun: opts.DryRun}
	for _, class := range chargingRetentionPlan {
		res, err := retention.Run(ctx, db, holds, class, opts, slog.Default())
		if err != nil {
			return agg, err
		}
		if res.Held {
			agg.Held = true
		}
		for name, n := range res.Counts {
			agg.Counts[name] += n
		}
	}
	slog.Info("retention run", "class", "charging", "held", agg.Held,
		"dry_run", agg.DryRun, "counts", agg.Counts, "duration", time.Since(start))
	return agg, nil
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
				slog.Error("retention run failed", "class", "charging", "err", err)
			}
		}
	}
}
