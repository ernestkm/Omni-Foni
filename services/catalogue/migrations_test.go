package main

import (
	"context"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: the embedded bootstrap
// migration is recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerCount(t, ctx); got != 1 {
		t.Fatalf("schema_migrations rows = %d, want 1", got)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerCount(t, ctx); got != 1 {
		t.Fatalf("second boot re-applied migrations: rows = %d", got)
	}
}

func ledgerCount(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return n
}
