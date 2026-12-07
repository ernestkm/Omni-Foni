package main

import (
	"context"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring on the scheduler's
// Postgres database: the embedded bootstrap migration is recorded once and a
// second boot applies nothing. (The ClickHouse CDR store migrates separately.)
func TestMigrationsAreLedgered(t *testing.T) {
	if schedDB == nil {
		t.Fatal("sched store not initialized (see store_test.go TestMain)")
	}
	ctx := context.Background()
	if err := schedDB.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 1 {
		t.Fatalf("schema_migrations rows = %d, want 1", got)
	}
	if err := schedDB.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 1 {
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
