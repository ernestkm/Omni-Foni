package main

import (
	"context"
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: the embedded bootstrap
// migration is recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatalf("list migrations: %v", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := ledgerRows(t, ctx, pool); got != len(files) {
		t.Fatalf("schema_migrations rows = %d, want %d", got, len(files))
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerRows(t, ctx, pool); got != len(files) {
		t.Fatalf("second boot re-applied migrations: rows = %d", got)
	}
}

func ledgerRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return n
}
