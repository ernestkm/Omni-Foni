package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring on the scheduler's
// Postgres database: the bootstrap migration plus the call-quality,
// legal-hold, retention-index and QoS SLO target deltas are recorded once and
// a second boot applies nothing. (The ClickHouse CDR store migrates
// separately.)
func TestMigrationsAreLedgered(t *testing.T) {
	if schedDB == nil {
		t.Fatal("sched store not initialized (see store_test.go TestMain)")
	}
	ctx := context.Background()
	if err := schedDB.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 5 {
		t.Fatalf("schema_migrations rows = %d, want 5", got)
	}
	if err := schedDB.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 5 {
		t.Fatalf("second boot re-applied migrations: rows = %d", got)
	}
}

func ledgerRows(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	if err := schedDB.pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return n
}

// TestCallQualityMigrationPreservesExistingSchedules replays 0001 then 0002 in
// a throwaway schema: rows that were valid before the expanded checks must
// still be valid after, and the new qos kind/group values must be accepted.
func TestCallQualityMigrationPreservesExistingSchedules(t *testing.T) {
	if schedDB == nil {
		t.Fatal("sched store not initialized (see store_test.go TestMain)")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("mig_test_%d", time.Now().UnixNano())
	tx, err := schedDB.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		b, err := schedMigrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if _, err := tx.Exec(ctx, read("0001_init.sql")); err != nil {
		t.Fatalf("0001: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schedules
		(tenant_id, account_ids, report_kind, window_kind, group_by, prefix_len,
		 frequency, at_hour, at_minute, enabled, created_by)
		VALUES
		('t1', '{a1}', 'cdrs', 'previous_month', 'none', 3, 'daily', 6, 30, true, 'tester'),
		('t1', '{a1}', 'summary', 'previous_month', 'prefix', 5, 'weekly', 7, 15, true, 'tester')`); err != nil {
		t.Fatalf("seed 0001 schedules: %v", err)
	}
	if _, err := tx.Exec(ctx, read("0002_call_quality.sql")); err != nil {
		t.Fatalf("0002: %v", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM schedules
		WHERE (report_kind = 'cdrs' AND group_by = 'none')
		   OR (report_kind = 'summary' AND group_by = 'prefix' AND prefix_len = 5)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("surviving 0001 schedules = %d, want 2", n)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schedules
		(tenant_id, account_ids, report_kind, window_kind, group_by, prefix_len,
		 frequency, at_hour, at_minute, enabled, created_by)
		VALUES ('t1', '{a1}', 'qos', 'previous_month', 'day', 3, 'daily', 6, 30, true, 'tester')`); err != nil {
		t.Fatalf("qos schedule after 0002: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schedules
		(tenant_id, account_ids, report_kind, window_kind, group_by, prefix_len,
		 frequency, at_hour, at_minute, enabled, created_by)
		VALUES ('t1', '{a1}', 'bogus', 'previous_month', 'none', 3, 'daily', 6, 30, true, 'tester')`); err == nil {
		t.Fatal("bogus report_kind accepted, want CHECK failure")
	}
}
