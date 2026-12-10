package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/retention"
)

// Class id from the compliance manifest. Account closure is deliberately its
// own class; identity_session keeps the session pruner.
const (
	identityClassID         = "identity"
	defaultClosureGraceDays = 30
)

// parseClosureGraceDays reads IDENTITY_CLOSURE_GRACE_DAYS. Invalid values fail
// boot instead of silently deleting with a different window.
func parseClosureGraceDays(getenv func(string) string) (int, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	raw := strings.TrimSpace(getenv("IDENTITY_CLOSURE_GRACE_DAYS"))
	if raw == "" {
		return defaultClosureGraceDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		return 0, fmt.Errorf("IDENTITY_CLOSURE_GRACE_DAYS must be a non-negative integer, got %q", raw)
	}
	return days, nil
}

// ClosureResult is the JSON body of POST /retention/run. Deleted is keyed by
// step name and carries counts only.
type ClosureResult struct {
	Class   string           `json:"class"`
	DryRun  bool             `json:"dry_run"`
	Held    bool             `json:"held"`
	Deleted map[string]int64 `json:"deleted"`
	RunID   int64            `json:"run_id"`
}

// closureStepNames mirrors closureSteps and keeps the JSON object stable.
var closureStepNames = []string{
	"account_access",
	"accounts",
	"billing_accounts",
	"party_roles",
	"parties",
	"commission_rules",
	"sessions",
	"users",
	"tenants",
}

// closureTargetsSQL snapshots the closed billing accounts past the grace
// window. ON COMMIT DROP means a dry run's rollback removes it too.
const closureTargetsSQL = `CREATE TEMP TABLE closure_targets ON COMMIT DROP AS
SELECT billing_account_id, tenant_id, party_id
FROM billing_accounts
WHERE state = 'closed' AND effective_to IS NOT NULL AND effective_to < $1`

// closingTenantSQL is the emptiness gate shared by the user and session steps.
// A tenant only counts as closing once the earlier steps left it with no
// accounts, billing accounts, parties or child tenants; the root tenant is
// never closing.
const closingTenantSQL = `t.tenant_id IN (SELECT tenant_id FROM closure_targets)
  AND t.parent_tenant_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM billing_accounts b WHERE b.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM parties p WHERE p.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM tenants c WHERE c.parent_tenant_id = t.tenant_id)`

// eligibleClosureUserSQL is the one-user-tenant guard. A user is only removed
// from a closing tenant when it is that tenant's last member and leaves no
// account, grant, session or commission reference behind anywhere.
const eligibleClosureUserSQL = `u.tenant_id IN (SELECT t.tenant_id FROM tenants t WHERE ` + closingTenantSQL + `)
  AND (SELECT count(*) FROM users u2 WHERE u2.tenant_id = u.tenant_id) = 1
  AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.created_by = u.user_id)
  AND NOT EXISTS (SELECT 1 FROM account_access aa WHERE aa.granted_by = u.user_id)
  AND NOT EXISTS (SELECT 1 FROM account_access aa WHERE aa.user_id = u.user_id)
  AND NOT EXISTS (SELECT 1 FROM commission_rules cr WHERE cr.created_by = u.user_id)`

// closingCommissionTenantSQL limits the expired-rule prune to closure-target
// tenants emptied by the earlier steps, so a live tenant keeps its commission
// history.
const closingCommissionTenantSQL = `cr.tenant_id IN (SELECT tenant_id FROM closure_targets)
  AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.tenant_id = cr.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM billing_accounts b WHERE b.tenant_id = cr.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM parties p WHERE p.tenant_id = cr.tenant_id)`

type closureStep struct {
	name        string
	sql         string
	needsCutoff bool
}

// closureSteps run in order: children before parents, then per-tenant rules,
// users and finally the tenant itself.
var closureSteps = []closureStep{
	{
		name: "account_access",
		sql: `DELETE FROM account_access
WHERE account_id IN (
    SELECT a.account_id FROM accounts a
    JOIN closure_targets t ON t.billing_account_id = a.billing_account_id)`,
	},
	{
		name: "accounts",
		sql: `DELETE FROM accounts
WHERE billing_account_id IN (SELECT billing_account_id FROM closure_targets)`,
	},
	{
		name: "billing_accounts",
		sql: `DELETE FROM billing_accounts
WHERE billing_account_id IN (SELECT billing_account_id FROM closure_targets)`,
	},
	{
		name: "party_roles",
		sql: `DELETE FROM party_roles
WHERE role_type = 'customer'
  AND party_id IN (
    SELECT t.party_id FROM closure_targets t
    WHERE NOT EXISTS (SELECT 1 FROM billing_accounts b WHERE b.party_id = t.party_id))`,
	},
	{
		name: "parties",
		sql: `DELETE FROM parties p
WHERE p.party_id IN (SELECT party_id FROM closure_targets)
  AND NOT EXISTS (SELECT 1 FROM party_roles pr WHERE pr.party_id = p.party_id)
  AND NOT EXISTS (SELECT 1 FROM billing_accounts b WHERE b.party_id = p.party_id)`,
	},
	{
		name:        "commission_rules",
		needsCutoff: true,
		sql: `DELETE FROM commission_rules cr
WHERE ` + closingCommissionTenantSQL + `
  AND cr.effective_to IS NOT NULL AND cr.effective_to < $1`,
	},
	{
		name: "sessions",
		sql: `DELETE FROM sessions
WHERE user_id IN (SELECT u.user_id FROM users u WHERE ` + eligibleClosureUserSQL + `)`,
	},
	{
		name: "users",
		sql:  `DELETE FROM users u WHERE ` + eligibleClosureUserSQL,
	},
	{
		name: "tenants",
		sql: `DELETE FROM tenants t
WHERE t.tenant_id IN (SELECT tenant_id FROM closure_targets)
  AND t.parent_tenant_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM billing_accounts b WHERE b.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM parties p WHERE p.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM commission_rules c WHERE c.tenant_id = t.tenant_id)
  AND NOT EXISTS (SELECT 1 FROM tenants c WHERE c.parent_tenant_id = t.tenant_id)`,
	},
}

func emptyClosureCounts() map[string]int64 {
	counts := make(map[string]int64, len(closureStepNames))
	for _, name := range closureStepNames {
		counts[name] = 0
	}
	return counts
}

// RunClosure deletes closed billing accounts past the grace window and the
// identity rows they orphan. Held runs and dry runs delete nothing but still
// write one retention_runs row. Counts are the only run detail ever logged.
func RunClosure(ctx context.Context, pool *pgxpool.Pool, graceDays int, actor string, dryRun bool) (ClosureResult, error) {
	res := ClosureResult{Class: identityClassID, DryRun: dryRun, Deleted: emptyClosureCounts()}
	if pool == nil {
		return res, errors.New("identity closure: database is required")
	}
	if graceDays < 0 {
		return res, fmt.Errorf("identity closure: grace days must be non-negative, got %d", graceDays)
	}
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	start := time.Now().UTC()
	cutoff := start.Add(-time.Duration(graceDays) * 24 * time.Hour)

	db := retention.Adapt(pool)
	held, err := (retention.PostgresHolds{DB: db}).Active(ctx, identityClassID)
	if err != nil {
		res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, res.Deleted, start, err)
		return res, err
	}
	if held {
		res.Held = true
		res.RunID, err = insertClosureRun(ctx, pool, actor, dryRun, true, res.Deleted, start, time.Now().UTC(), nil)
		if err != nil {
			return res, err
		}
		slog.Info("closure run", "class", identityClassID, "held", true,
			"dry_run", dryRun, "run_id", res.RunID, "duration", time.Since(start))
		return res, nil
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, res.Deleted, start, err)
		return res, err
	}

	counts, runErr := closureDeletes(ctx, tx, cutoff)
	res.Deleted = counts
	if runErr != nil {
		_ = tx.Rollback(ctx)
		res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, counts, start, runErr)
		return res, runErr
	}

	if dryRun {
		// The deletes produced the exact counts; undo them, then record the
		// run on the pool because the transaction is gone.
		if err := tx.Rollback(ctx); err != nil {
			res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, counts, start, err)
			return res, err
		}
		res.RunID, err = insertClosureRun(ctx, pool, actor, dryRun, false, counts, start, time.Now().UTC(), nil)
		if err != nil {
			return res, err
		}
	} else {
		res.RunID, err = insertClosureRun(ctx, tx, actor, dryRun, false, counts, start, time.Now().UTC(), nil)
		if err != nil {
			_ = tx.Rollback(ctx)
			res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, counts, start, err)
			return res, err
		}
		if err := tx.Commit(ctx); err != nil {
			res.RunID = recordClosureRun(ctx, pool, actor, dryRun, false, counts, start, err)
			return res, err
		}
	}

	slog.Info("closure run", "class", identityClassID, "held", false,
		"dry_run", dryRun, "counts", counts, "run_id", res.RunID, "duration", time.Since(start))
	return res, nil
}

// closureDeletes executes every step in the caller's transaction and returns
// the row counts. The caller owns commit/rollback.
func closureDeletes(ctx context.Context, tx pgx.Tx, cutoff time.Time) (map[string]int64, error) {
	counts := emptyClosureCounts()
	if _, err := tx.Exec(ctx, closureTargetsSQL, cutoff); err != nil {
		return counts, fmt.Errorf("identity closure: select closed billing accounts: %w", err)
	}
	for _, step := range closureSteps {
		var args []any
		if step.needsCutoff {
			args = []any{cutoff}
		}
		tag, err := tx.Exec(ctx, step.sql, args...)
		if err != nil {
			return counts, fmt.Errorf("identity closure: step %q: %w", step.name, err)
		}
		counts[step.name] = tag.RowsAffected()
	}
	return counts, nil
}

// closureExecer is satisfied by both *pgxpool.Pool and pgx.Tx, so the real run
// records its row inside the transaction and the dry run records it afterwards.
type closureExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func insertClosureRun(ctx context.Context, db closureExecer, actor string, dryRun, held bool, counts map[string]int64, started, finished time.Time, cause error) (int64, error) {
	payload, err := json.Marshal(counts)
	if err != nil {
		return 0, err
	}
	var errText *string
	if cause != nil {
		message := cause.Error()
		errText = &message
	}
	var runID int64
	if err := db.QueryRow(ctx,
		`INSERT INTO retention_runs (class_id, actor, dry_run, held, deleted, started_at, finished_at, error)
		 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8) RETURNING run_id`,
		identityClassID, actor, dryRun, held, string(payload), started, finished, errText).Scan(&runID); err != nil {
		return 0, fmt.Errorf("identity closure: record run: %w", err)
	}
	return runID, nil
}

// recordClosureRun best-effort records a failed run without masking the
// original error.
func recordClosureRun(ctx context.Context, db closureExecer, actor string, dryRun, held bool, counts map[string]int64, started time.Time, cause error) int64 {
	runID, err := insertClosureRun(ctx, db, actor, dryRun, held, counts, started, time.Now().UTC(), cause)
	if err != nil {
		slog.Error("closure run ledger", "err", err)
	}
	return runID
}

// RetentionRun is the admin-only on-demand closure route. The optional body is
// {"dry_run": true}; the response is the ClosureResult.
func (s *IdentityServer) RetentionRun(w http.ResponseWriter, r *http.Request) {
	userID, role, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		DryRun bool `json:"dry_run"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
	}
	res, err := RunClosure(r.Context(), s.pool, s.closureGraceDays, "user:"+userID, req.DryRun)
	if err != nil {
		slog.ErrorContext(r.Context(), "closure run failed", "class", identityClassID, "err", err)
		http.Error(w, "retention run failed", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
