package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"omnifoni/retention"
)

func pruneOptions() retention.Options {
	return retention.Options{Interval: time.Hour, BatchSize: 1000}
}

// resetRetention clears the charging money tables and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE ledger, sessions, accounts, legal_holds CASCADE`); err != nil {
		t.Fatal(err)
	}
}

func seedAccount(t *testing.T, id string, balance, creditLimit int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO accounts (account_id, kind, balance, credit_limit) VALUES ($1, 'prepaid', $2, $3)`,
		id, balance, creditLimit); err != nil {
		t.Fatal(err)
	}
}

func seedSession(t *testing.T, id uuid.UUID, account string, age time.Duration, released bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO sessions (session_id, account_id, rate_per_sec, reserved_seconds, released, created_at)
		 VALUES ($1, $2, 1, 10, $3, $4)`,
		id, account, released, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

func seedLedger(t *testing.T, account string, age time.Duration, amount int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO ledger (session_id, account_id, amount_minor, balance_after, created_at)
		 VALUES ($1, $2, $3, 0, $4)`,
		uuid.Nil, account, amount, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSessionRetentionPrunesOnlyExpiredReleasedSessions: a 91-day released
// session is pruned, an 89-day one is kept, and an old unreleased reservation
// is never touched.
func TestSessionRetentionPrunesOnlyExpiredReleasedSessions(t *testing.T) {
	resetRetention(t)
	seedAccount(t, "acc", 0, 0)
	seedSession(t, uuid.New(), "acc", 91*24*time.Hour, true)
	seedSession(t, uuid.New(), "acc", 89*24*time.Hour, true)
	seedSession(t, uuid.New(), "acc", 91*24*time.Hour, false)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["sessions"]; got != 1 {
		t.Fatalf("sessions deleted = %d, want 1", got)
	}
	if n := countRows(t, `SELECT count(*) FROM sessions`); n != 2 {
		t.Fatalf("remaining sessions = %d, want 2", n)
	}
	if n := countRows(t, `SELECT count(*) FROM sessions WHERE NOT released`); n != 1 {
		t.Fatal("an unreleased reservation was pruned")
	}
}

// TestFinancialRetentionPrunesOnlyLedgerPastWindow: an 8-year ledger row is
// pruned, a 6-year one is kept.
func TestFinancialRetentionPrunesOnlyLedgerPastWindow(t *testing.T) {
	resetRetention(t)
	seedAccount(t, "acc", 0, 0)
	seedLedger(t, "acc", 8*365*24*time.Hour, -1)
	seedLedger(t, "acc", 6*365*24*time.Hour, -2)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["ledger"]; got != 1 {
		t.Fatalf("ledger deleted = %d, want 1", got)
	}
	if n := countRows(t, `SELECT count(*) FROM ledger WHERE amount_minor = -1`); n != 0 {
		t.Fatal("8-year ledger row survived")
	}
	if n := countRows(t, `SELECT count(*) FROM ledger WHERE amount_minor = -2`); n != 1 {
		t.Fatal("6-year ledger row was deleted")
	}
}

// TestFinancialRetentionKeepsOldAccountWithBalanceCreditOrRecentActivity: an
// account past the window survives when it holds money, a credit limit, a
// recent ledger row or a recent session; only the idle zero account is pruned.
func TestFinancialRetentionKeepsOldAccountWithBalanceCreditOrRecentActivity(t *testing.T) {
	resetRetention(t)
	old := 8 * 365 * 24 * time.Hour

	seedAccount(t, "acc-balance", 500, 0)
	seedLedger(t, "acc-balance", old, -1)
	seedAccount(t, "acc-credit", 0, 100)
	seedLedger(t, "acc-credit", old, -1)
	seedAccount(t, "acc-recent-ledger", 0, 0)
	seedLedger(t, "acc-recent-ledger", 365*24*time.Hour, -1)
	seedAccount(t, "acc-recent-session", 0, 0)
	seedSession(t, uuid.New(), "acc-recent-session", 30*24*time.Hour, true)
	seedAccount(t, "acc-idle", 0, 0)
	seedLedger(t, "acc-idle", old, -1)
	seedSession(t, uuid.New(), "acc-idle", old, true)

	if _, err := RunRetention(context.Background(), pool, pruneOptions()); err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	for _, id := range []string{"acc-balance", "acc-credit", "acc-recent-ledger", "acc-recent-session"} {
		if n := countRows(t, `SELECT count(*) FROM accounts WHERE account_id = $1`, id); n != 1 {
			t.Fatalf("%s was pruned, want kept", id)
		}
	}
	if n := countRows(t, `SELECT count(*) FROM accounts WHERE account_id = 'acc-idle'`); n != 0 {
		t.Fatal("idle zero-balance account past the window survived")
	}
}

// TestAccountRetentionRequiresPositiveAgeEvidence: an account is deleted only
// when an old ledger row proves it is past the window; a never-used account and
// one still referenced by an old unreleased session survive.
func TestAccountRetentionRequiresPositiveAgeEvidence(t *testing.T) {
	resetRetention(t)
	old := 8 * 365 * 24 * time.Hour

	seedAccount(t, "acc-never-used", 0, 0)
	seedAccount(t, "acc-old-unreleased", 0, 0)
	seedLedger(t, "acc-old-unreleased", old, -1)
	seedSession(t, uuid.New(), "acc-old-unreleased", old, false)
	seedAccount(t, "acc-idle-ledger", 0, 0)
	seedLedger(t, "acc-idle-ledger", old, -1)

	if _, err := RunRetention(context.Background(), pool, pruneOptions()); err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	for _, id := range []string{"acc-never-used", "acc-old-unreleased"} {
		if n := countRows(t, `SELECT count(*) FROM accounts WHERE account_id = $1`, id); n != 1 {
			t.Fatalf("%s was pruned, want kept", id)
		}
	}
	if n := countRows(t, `SELECT count(*) FROM accounts WHERE account_id = 'acc-idle-ledger'`); n != 0 {
		t.Fatal("idle account with an old ledger row survived")
	}
}

// TestRetentionHonoursHold: a hold on charging_session pauses sessions only, a
// hold on charging_financial pauses ledger and accounts, and release resumes.
func TestRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	old := 8 * 365 * 24 * time.Hour
	seedAccount(t, "acc", 0, 0)
	seedLedger(t, "acc", old, -1)
	seedSession(t, uuid.New(), "acc", old, true)

	hold := func(class string) int64 {
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO legal_holds (class_id, reference, reason, created_by)
			 VALUES ($1, 'case-1', 'litigation', 'test') RETURNING hold_id`, class).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	release := func(id int64) {
		if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	sessionHold := hold(chargingSessionClassID)
	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held || res.Counts["sessions"] != 0 {
		t.Fatalf("session hold result = %+v, want held with no session deletes", res)
	}
	if n := countRows(t, `SELECT count(*) FROM sessions`); n != 1 {
		t.Fatal("held run deleted the session")
	}
	release(sessionHold)

	// Re-seed the ledger so the financial-hold phase has something to protect.
	seedLedger(t, "acc", old, -1)
	financialHold := hold(chargingFinancialClassID)
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("financial held run: %v", err)
	}
	if res.Counts["ledger"] != 0 || res.Counts["accounts"] != 0 {
		t.Fatalf("financial hold counts = %v, want no ledger/account deletes", res.Counts)
	}
	if n := countRows(t, `SELECT count(*) FROM ledger`); n != 1 {
		t.Fatal("held run deleted the ledger row")
	}
	if n := countRows(t, `SELECT count(*) FROM accounts`); n != 1 {
		t.Fatal("held run deleted the account")
	}
	release(financialHold)

	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if res.Counts["ledger"] != 1 || res.Counts["accounts"] != 1 {
		t.Fatalf("after release counts = %v, want one ledger and one account", res.Counts)
	}
}

// TestRetentionDryRunCountsWithoutDeleting: a dry run reports candidates and
// leaves every row in place.
func TestRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	old := 8 * 365 * 24 * time.Hour
	seedAccount(t, "acc", 0, 0)
	seedLedger(t, "acc", old, -1)
	seedSession(t, uuid.New(), "acc", old, true)

	opts := pruneOptions()
	opts.DryRun = true
	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["ledger"] != 1 || res.Counts["sessions"] != 1 {
		t.Fatalf("dry run result = %+v, want one ledger and one session counted", res)
	}
	if n := countRows(t, `SELECT count(*) FROM ledger`); n != 1 {
		t.Fatal("dry run deleted the ledger row")
	}
	if n := countRows(t, `SELECT count(*) FROM sessions`); n != 1 {
		t.Fatal("dry run deleted the session")
	}
	if n := countRows(t, `SELECT count(*) FROM accounts`); n != 1 {
		t.Fatal("dry run deleted the account")
	}
}

// TestRetentionRerunIsNoOp: the second run deletes nothing.
func TestRetentionRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	old := 8 * 365 * 24 * time.Hour
	seedAccount(t, "acc", 0, 0)
	seedLedger(t, "acc", old, -1)
	seedSession(t, uuid.New(), "acc", old, true)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if res.Counts["ledger"] != 1 || res.Counts["sessions"] != 1 || res.Counts["accounts"] != 1 {
		t.Fatalf("first run counts = %v, want one of each", res.Counts)
	}
	res, err = RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	for step, n := range res.Counts {
		if n != 0 {
			t.Fatalf("rerun %s deleted %d, want 0", step, n)
		}
	}
}

// TestRetentionDeletesOldestFirst: with a batch of one, the first ledger batch
// removes the oldest expired row. The context is cancelled after that batch.
func TestRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	seedAccount(t, "acc", 0, 0)
	seedLedger(t, "acc", 3000*24*time.Hour, -1)
	seedLedger(t, "acc", 2900*24*time.Hour, -2)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, ledgerClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	if n := countRows(t, `SELECT count(*) FROM ledger WHERE amount_minor = -1`); n != 0 {
		t.Fatal("first batch did not delete the oldest ledger row")
	}
	if n := countRows(t, `SELECT count(*) FROM ledger WHERE amount_minor = -2`); n != 1 {
		t.Fatal("first batch deleted a newer ledger row")
	}
}

// cancelAfterFirstExec delegates to a real DB and cancels the run context right
// after its first Exec, so a batched run stops after exactly one batch.
type cancelAfterFirstExec struct {
	retention.DB
	cancel context.CancelFunc
	execs  int
}

func (c *cancelAfterFirstExec) Exec(ctx context.Context, sql string, args ...any) (retention.CommandTag, error) {
	tag, err := c.DB.Exec(ctx, sql, args...)
	c.execs++
	if c.execs == 1 {
		c.cancel()
	}
	return tag, err
}
