package dbmigrate

import (
	"context"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration tests run against the dev data layer (make up) or CI's
// docker compose stack. Each test gets a throwaway schema of the maintenance
// database, so the suite never touches a service database and needs no
// CREATEDB privilege.
func baseDSN() string {
	if s := os.Getenv("DBMIGRATE_DSN"); s != "" {
		return s
	}
	return "postgres://postgres:dev-only@localhost:5432/postgres"
}

var identUnsafe = regexp.MustCompile(`[^a-z0-9_]+`)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, baseDSN())
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	schema := "dbmigrate_test_" + identUnsafe.ReplaceAllString(strings.ToLower(t.Name()), "_")
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
		admin.Close()
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	admin.Close()

	cfg, err := pgxpool.ParseConfig(baseDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	// Unqualified table names from the migrations land in this schema.
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("scoped pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		drop, err := pgxpool.New(context.Background(), baseDSN())
		if err != nil {
			return
		}
		defer drop.Close()
		_, _ = drop.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	})
	return pool
}

// files builds a migrations directory from name -> SQL.
func files(dir string, m map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, body := range m {
		out[dir+"/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return out
}

func versions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer rows.Close()

	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("ledger rows: %v", err)
	}
	return got
}

// appliedAt snapshots the ledger to prove a re-run writes nothing.
func appliedAt(t *testing.T, pool *pgxpool.Pool) map[string]time.Time {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT version, applied_at FROM schema_migrations`)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer rows.Close()

	got := map[string]time.Time{}
	for rows.Next() {
		var v string
		var at time.Time
		if err := rows.Scan(&v, &at); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[v] = at
	}
	return got
}

func TestRunAppliesInOrder(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	fsys := files("migrations", map[string]string{
		"0001_init.sql":  `CREATE TABLE parent (id INT PRIMARY KEY);`,
		"0002_child.sql": `CREATE TABLE child (id INT PRIMARY KEY, parent_id INT NOT NULL REFERENCES parent);`,
	})
	if err := Run(ctx, pool, fsys, "migrations"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := strings.Join(versions(t, pool), ","); got != "0001_init,0002_child" {
		t.Fatalf("ledger = %q", got)
	}
	// 0002 references 0001, so ordering is real: a reversed apply would error.
	if _, err := pool.Exec(ctx, `INSERT INTO parent (id) VALUES (1)`); err != nil {
		t.Fatalf("insert parent: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO child (id, parent_id) VALUES (1, 1)`); err != nil {
		t.Fatalf("insert child: %v", err)
	}
}

func TestRunIsIdempotent(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	fsys := files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE a (id INT);`,
		"0002_more.sql": `ALTER TABLE a ADD COLUMN name TEXT;`,
	})

	if err := Run(ctx, pool, fsys, "migrations"); err != nil {
		t.Fatalf("first run: %v", err)
	}
	before := appliedAt(t, pool)

	if err := Run(ctx, pool, fsys, "migrations"); err != nil {
		t.Fatalf("second run: %v", err)
	}
	after := appliedAt(t, pool)

	if len(after) != len(before) {
		t.Fatalf("ledger grew: %v -> %v", before, after)
	}
	for v, at := range before {
		if !after[v].Equal(at) {
			t.Fatalf("%s re-applied: %s -> %s", v, at, after[v])
		}
	}
}

func TestRunBaselinesExistingSchema(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// A database that predates the ledger: its tables already exist.
	if _, err := pool.Exec(ctx, `CREATE TABLE legacy (id INT PRIMARY KEY)`); err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	fsys := files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE IF NOT EXISTS legacy (id INT PRIMARY KEY);`,
	})
	if err := Run(ctx, pool, fsys, "migrations"); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if got := versions(t, pool); len(got) != 1 || got[0] != "0001_init" {
		t.Fatalf("ledger = %v", got)
	}
}

func TestRunDetectsDrift(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	if err := Run(ctx, pool, files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE a (id INT);`,
	}), "migrations"); err != nil {
		t.Fatalf("first run: %v", err)
	}

	err := Run(ctx, pool, files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE a (id INT, tampered TEXT);`,
	}), "migrations")
	if err == nil || !strings.Contains(err.Error(), "changed after it was applied") {
		t.Fatalf("want drift error, got %v", err)
	}
}

func TestRunRollsBackFailedMigration(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	err := Run(ctx, pool, files("migrations", map[string]string{
		"0001_init.sql":   `CREATE TABLE a (id INT);`,
		"0002_broken.sql": `CREATE TABLE b (id INT); INSERT INTO missing_table VALUES (1);`,
	}), "migrations")
	if err == nil || !strings.Contains(err.Error(), "0002_broken") {
		t.Fatalf("want failure naming 0002_broken, got %v", err)
	}
	if got := strings.Join(versions(t, pool), ","); got != "0001_init" {
		t.Fatalf("ledger = %q, want only 0001_init", got)
	}
	var b string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(to_regclass('b')::text, '')`).Scan(&b); err != nil {
		t.Fatalf("regclass: %v", err)
	}
	if b != "" {
		t.Fatalf("0002 partially applied: table b exists")
	}
}

func TestRunRejectsOutOfOrderInsert(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	if err := Run(ctx, pool, files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE a (id INT);`,
		"0003_late.sql": `CREATE TABLE c (id INT);`,
	}), "migrations"); err != nil {
		t.Fatalf("first run: %v", err)
	}

	err := Run(ctx, pool, files("migrations", map[string]string{
		"0001_init.sql":     `CREATE TABLE a (id INT);`,
		"0002_backfill.sql": `CREATE TABLE b (id INT);`,
		"0003_late.sql":     `CREATE TABLE c (id INT);`,
	}), "migrations")
	if err == nil || !strings.Contains(err.Error(), "insert") {
		t.Fatalf("want out-of-order error, got %v", err)
	}
}

func TestRunSerialisesConcurrentBoots(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	fsys := files("migrations", map[string]string{
		"0001_init.sql": `CREATE TABLE a (id INT);`,
		"0002_more.sql": `ALTER TABLE a ADD COLUMN name TEXT;`,
	})

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = Run(ctx, pool, fsys, "migrations")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("replica %d: %v", i, err)
		}
	}
	if got := strings.Join(versions(t, pool), ","); got != "0001_init,0002_more" {
		t.Fatalf("ledger = %q", got)
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	cases := map[string]struct {
		fsys fstest.MapFS
		want string
	}{
		"none":     {fstest.MapFS{}, "no migrations found"},
		"bad name": {files("migrations", map[string]string{"init.sql": `SELECT 1;`}), "invalid migration name"},
		"empty":    {files("migrations", map[string]string{"0001_init.sql": "  \n"}), "is empty"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := Run(ctx, pool, tc.fsys, "migrations")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
