package main

import (
	"context"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: the extracted bootstrap
// migrations are recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	ctx := context.Background()
	pool := newPool(t)

	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if n != 4 {
		t.Fatalf("schema_migrations rows = %d, want 4", n)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if n != 4 {
		t.Fatalf("second boot re-applied migrations: rows = %d", n)
	}
}
