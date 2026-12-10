package main

import (
	"context"
	"testing"
)

// TestMigrationsAreLedgered pins the dbmigrate wiring: the embedded
// migrations are recorded once and a second boot applies nothing.
func TestMigrationsAreLedgered(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if got := ledgerRows(t, ctx, s); got != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3", got)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if got := ledgerRows(t, ctx, s); got != 3 {
		t.Fatalf("second boot re-applied migrations: rows = %d", got)
	}
}

func ledgerRows(t *testing.T, ctx context.Context, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return n
}
