package main

import (
	"context"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: the embedded
// migrations are recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	ctx := context.Background()
	if err := testStore.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3", got)
	}
	if err := testStore.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerRows(t, ctx); got != 3 {
		t.Fatalf("second boot re-applied migrations: rows = %d", got)
	}
}

func ledgerRows(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	if err := testStore.pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return n
}
