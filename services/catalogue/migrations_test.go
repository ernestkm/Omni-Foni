package main

import (
	"context"
	"io/fs"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: every embedded migration
// is recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	ctx := context.Background()
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatalf("list migrations: %v", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerCount(t, ctx); got != len(files) {
		t.Fatalf("schema_migrations rows = %d, want %d", got, len(files))
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerCount(t, ctx); got != len(files) {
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
