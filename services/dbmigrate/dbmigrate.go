// Package dbmigrate applies embedded, versioned SQL migrations to a
// PostgreSQL database.
//
// Migrations are plain .sql files named "<version>_<name>.sql" (for example
// "0001_init.sql"). They are applied in lexical order, each in its own
// transaction together with a row in schema_migrations. A migration that was
// already applied is skipped, but its checksum is re-verified: editing an
// applied file is a hard error, so a deployment can never silently run two
// different schemas under one version.
//
// The first migration of a service ("0001") is expected to be the historical
// bootstrap schema and must keep its IF NOT EXISTS guards: it is applied as a
// no-op on databases that predate the ledger. Every later migration is a
// plain delta with no guards, guaranteed to run exactly once.
//
// Only PostgreSQL (and anything speaking its protocol) is supported.
package dbmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ledgerDDL records which migrations were applied and what they contained.
// It lives in the same schema as the service tables (search_path).
const ledgerDDL = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    checksum   TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`

// lockKey namespaces the advisory lock. Every process migrating the same
// database must use the same key; it is independent of the service name so a
// service that owns two schemas still serialises on one lock.
const lockKey = "omnifoni:schema-migrations"

// unlockTimeout bounds the advisory unlock that must still happen when the
// caller's context was already cancelled.
const unlockTimeout = 5 * time.Second

var nameRE = regexp.MustCompile(`^(\d{4,})_[a-z0-9]+(?:_[a-z0-9]+)*\.sql$`)

// migration is one parsed .sql file.
type migration struct {
	version  string // file name without .sql, e.g. "0001_init"
	checksum string // sha256 of the file bytes, hex
	sql      string
}

// Run applies every pending migration found in dir inside files. It is safe
// to call at boot and safe to call concurrently from replicas: a database
// advisory lock serialises the check-and-apply window.
//
// Run returns an error and leaves the database untouched beyond the last
// successfully committed migration when a file fails. A checksum mismatch, a
// migration inserted after a newer one was applied, or an unparseable file
// name also fail closed.
func Run(ctx context.Context, pool *pgxpool.Pool, files fs.FS, dir string) error {
	pending, err := load(files, dir)
	if err != nil {
		return err
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("dbmigrate: acquire connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1)::bigint)`, lockKey); err != nil {
		return fmt.Errorf("dbmigrate: acquire lock: %w", err)
	}
	// The lock is session-scoped, so it outlives a cancelled caller context.
	// It must be released even then, otherwise the returned connection stays
	// poisoned for every later user of the pool.
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtext($1)::bigint)`, lockKey); err != nil {
			slog.Warn("dbmigrate: release lock", "err", err)
		}
	}()

	if _, err := conn.Exec(ctx, ledgerDDL); err != nil {
		return fmt.Errorf("dbmigrate: create ledger: %w", err)
	}

	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		return err
	}

	for _, m := range pending {
		if sum, ok := applied[m.version]; ok {
			if sum != m.checksum {
				return fmt.Errorf("dbmigrate: migration %s changed after it was applied (recorded checksum %s, file checksum %s)", m.version, short(sum), short(m.checksum))
			}
			continue
		}
		if newer := newerThan(m.version, applied); newer != "" {
			return fmt.Errorf("dbmigrate: migration %s was added after %s was applied; append new migrations instead of inserting them", m.version, newer)
		}
		if err := apply(ctx, conn, m); err != nil {
			return err
		}
		slog.InfoContext(ctx, "schema migration applied", "version", m.version)
	}
	return nil
}

// appliedVersions reads the ledger into version -> checksum.
func appliedVersions(ctx context.Context, conn *pgxpool.Conn) (map[string]string, error) {
	rows, err := conn.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("dbmigrate: read ledger: %w", err)
	}
	defer rows.Close()

	applied := make(map[string]string)
	for rows.Next() {
		var version, checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, fmt.Errorf("dbmigrate: scan ledger: %w", err)
		}
		applied[version] = checksum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("dbmigrate: read ledger: %w", err)
	}
	return applied, nil
}

// apply runs one migration and records it in the same transaction, so a
// failure never leaves a half-applied version behind.
func apply(ctx context.Context, conn *pgxpool.Conn, m migration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("dbmigrate: begin %s: %w", m.version, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, m.sql); err != nil {
		return fmt.Errorf("dbmigrate: apply %s: %w", m.version, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)`, m.version, m.checksum); err != nil {
		return fmt.Errorf("dbmigrate: record %s: %w", m.version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("dbmigrate: commit %s: %w", m.version, err)
	}
	return nil
}

// newerThan returns the lowest applied version greater than version, or "".
// A newer applied version means version was inserted out of order.
func newerThan(version string, applied map[string]string) string {
	newer := ""
	for v := range applied {
		if v > version && (newer == "" || v < newer) {
			newer = v
		}
	}
	return newer
}

// load reads and validates every .sql file in dir.
func load(files fs.FS, dir string) ([]migration, error) {
	matches, err := fs.Glob(files, path.Join(dir, "*.sql"))
	if err != nil {
		return nil, fmt.Errorf("dbmigrate: list %s: %w", dir, err)
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("dbmigrate: no migrations found in %s", dir)
	}

	migrations := make([]migration, 0, len(matches))
	for _, name := range matches {
		base := path.Base(name)
		if !nameRE.MatchString(base) {
			return nil, fmt.Errorf("dbmigrate: invalid migration name %q (want NNNN_name.sql)", base)
		}
		body, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, fmt.Errorf("dbmigrate: read %s: %w", base, err)
		}
		if strings.TrimSpace(string(body)) == "" {
			return nil, fmt.Errorf("dbmigrate: migration %s is empty", base)
		}
		sum := sha256.Sum256(body)
		migrations = append(migrations, migration{
			version:  strings.TrimSuffix(base, ".sql"),
			checksum: hex.EncodeToString(sum[:]),
			sql:      string(body),
		})
	}

	// Zero-padded numeric prefixes make lexical order the intended order.
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })
	for i := 1; i < len(migrations); i++ {
		if migrations[i].version == migrations[i-1].version {
			return nil, fmt.Errorf("dbmigrate: duplicate migration version %s", migrations[i].version)
		}
	}
	return migrations, nil
}

// short trims a checksum for error messages.
func short(sum string) string {
	if len(sum) <= 12 {
		return sum
	}
	return sum[:12]
}
