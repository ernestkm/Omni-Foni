package main

import (
	"context"
	"testing"
	"time"

	"omnifoni/retention"
)

func pruneOptions() retention.Options {
	return retention.Options{Interval: time.Hour, BatchSize: 1000}
}

// resetRetention clears sessions (with their owners) and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE sessions, users, tenants, accounts, legal_holds CASCADE`); err != nil {
		t.Fatal(err)
	}
}

// seedSessionOwner creates one tenant and user, returning the user id.
func seedSessionOwner(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	var tenantID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO tenants (name) VALUES ('retention-tenant') RETURNING tenant_id`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (tenant_id, email, password_hash, role)
		 VALUES ($1, 'retention@example.test', 'x', 'admin') RETURNING user_id`, tenantID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	return userID
}

// seedSession inserts one session expiring at now+expiresIn.
func seedSession(t *testing.T, userID, token string, expiresIn time.Duration) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO sessions (token, user_id, expires_at) VALUES ($1, $2, $3)`,
		token, userID, time.Now().Add(expiresIn)); err != nil {
		t.Fatal(err)
	}
}

func sessionTokens(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT token FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tokens := map[string]bool{}
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatal(err)
		}
		tokens[token] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tokens
}

// TestSessionRetentionPrunesOnlyExpiredPastDay: a session expired two days ago
// is pruned, one expired twelve hours ago survives the one-day grace, and a
// live session is never touched.
func TestSessionRetentionPrunesOnlyExpiredPastDay(t *testing.T) {
	resetRetention(t)
	owner := seedSessionOwner(t)
	seedSession(t, owner, "old-expired", -48*time.Hour)
	seedSession(t, owner, "recent-expired", -12*time.Hour)
	seedSession(t, owner, "live", time.Hour)

	res, err := RunRetention(context.Background(), pool, pruneOptions())
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["sessions"]; got != 1 {
		t.Fatalf("deleted = %d, want 1", got)
	}
	tokens := sessionTokens(t)
	if tokens["old-expired"] {
		t.Fatal("session expired two days ago survived")
	}
	if !tokens["recent-expired"] || !tokens["live"] {
		t.Fatalf("remaining = %v, want recent-expired and live", tokens)
	}
}

// TestSessionRetentionBatchesAndRerunIsNoOp: with a batch size of one the loop
// still drains every expired row, and a rerun deletes nothing.
func TestSessionRetentionBatchesAndRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	owner := seedSessionOwner(t)
	seedSession(t, owner, "old-1", -72*time.Hour)
	seedSession(t, owner, "old-2", -48*time.Hour)
	seedSession(t, owner, "live", time.Hour)
	opts := pruneOptions()
	opts.BatchSize = 1

	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	if got := res.Counts["sessions"]; got != 2 {
		t.Fatalf("deleted = %d, want 2", got)
	}
	if tokens := sessionTokens(t); len(tokens) != 1 || !tokens["live"] {
		t.Fatalf("remaining = %v, want only live", tokens)
	}

	res, err = RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if got := res.Counts["sessions"]; got != 0 {
		t.Fatalf("rerun deleted = %d, want 0", got)
	}
}

// TestSessionRetentionHonoursHold: an active hold pauses the class, even for a
// dry run; releasing it resumes pruning.
func TestSessionRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	owner := seedSessionOwner(t)
	seedSession(t, owner, "held", -48*time.Hour)

	var holdID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ($1, 'case-1', 'litigation', 'test') RETURNING hold_id`, identitySessionClassID).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if !sessionTokens(t)["held"] {
		t.Fatal("held run deleted the session")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunRetention(ctx, pool, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || !sessionTokens(t)["held"] {
		t.Fatal("held dry run touched the session")
	}

	if _, err := pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunRetention(ctx, pool, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["sessions"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
	if sessionTokens(t)["held"] {
		t.Fatal("session survived a released hold")
	}
}

// TestSessionRetentionDryRunCountsWithoutDeleting: a dry run reports the
// candidate and leaves the row in place.
func TestSessionRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	owner := seedSessionOwner(t)
	seedSession(t, owner, "old", -48*time.Hour)
	opts := pruneOptions()
	opts.DryRun = true

	res, err := RunRetention(context.Background(), pool, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["sessions"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted row", res)
	}
	if !sessionTokens(t)["old"] {
		t.Fatal("dry run deleted the session")
	}
}

// TestSessionRetentionDeletesOldestFirst: with a batch size of one, the first
// batch removes the oldest expired row. The context is cancelled after that
// batch so exactly one delete executes.
func TestSessionRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	owner := seedSessionOwner(t)
	seedSession(t, owner, "oldest", -72*time.Hour)
	seedSession(t, owner, "older", -48*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(pool)}, identitySessionClass, opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	tokens := sessionTokens(t)
	if tokens["oldest"] {
		t.Fatal("first batch did not delete the oldest row")
	}
	if !tokens["older"] {
		t.Fatal("first batch deleted a newer row")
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
