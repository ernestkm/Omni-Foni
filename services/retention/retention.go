// Package retention runs class-scoped, hold-aware, batched retention deletes
// against a Postgres database.
//
// A service describes what to prune as a Class: an ordered list of Steps,
// children before parents. Run checks the legal-hold interlock for the class,
// then either counts candidates (dry run) or deletes them oldest-first in
// bounded batches until a short batch is returned.
//
// Step SQL conventions:
//
//   - SQL must be a DELETE statement starting with "DELETE FROM ". A dry run
//     counts by replacing that prefix with "SELECT count(*) FROM ".
//
//   - The batch size is appended as the final positional argument, so the SQL
//     must bind it, normally as a LIMIT. For example:
//
//     DELETE FROM cdrs WHERE id IN (
//     SELECT id FROM cdrs WHERE created_at < $1 ORDER BY created_at LIMIT $2)
//
//   - Keep any ORDER BY inside a subquery: a top-level ORDER BY on a
//     counting SELECT is not valid once the projection is count(*).
//
// Args(now) supplies the step's own arguments (cutoffs derived from now). Run
// never inspects them, so a step decides its own window; oldest-first ordering
// is the SQL author's ORDER BY.
package retention

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"time"
)

// CommandTag is the subset of a Postgres command tag that Run needs. The tag
// returned by pgx (pgconn.CommandTag) satisfies it.
type CommandTag interface {
	RowsAffected() int64
}

// Row is the subset of a Postgres row that Run needs. pgx.Row satisfies it.
type Row interface {
	Scan(dest ...any) error
}

// DB is the minimal database handle Run uses: execute one statement, or fetch
// one row. *pgxpool.Pool (and *pgx.Conn) can be adapted with Adapt.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) Row
}

// Step is one ordered delete in a class: children before parents.
type Step struct {
	// Name identifies the step in Result.Counts and logs. It is not
	// necessarily a table name (a step may be a guarded sub-delete).
	Name string
	// SQL is the DELETE statement. See the package documentation for the
	// dry-run and batch-size conventions.
	SQL string
	// Args returns the step's positional arguments for a run at now. The
	// batch size is appended by Run. Args may be nil for a statement with
	// no arguments of its own.
	Args func(now time.Time) []any
}

// Class is one retention data class: an id matching the compliance manifest
// and the ordered steps that prune it.
type Class struct {
	ID    string
	Steps []Step
}

// Holds reports whether an active legal hold covers a class. A held class is
// skipped entirely: no dry run, interval or caller may bypass it.
type Holds interface {
	Active(ctx context.Context, classID string) (bool, error)
}

// Result summarizes one run. Counts is keyed by Step.Name and holds rows
// counted (dry run) or deleted. Held reports that the class was paused by a
// legal hold; Counts is then empty.
type Result struct {
	Counts map[string]int64
	Held   bool
	DryRun bool
}

// Run prunes one class.
//
// A zero Options.Interval is a no-op: it returns an empty Result without
// touching the database, exactly like a deployment that does not prune. An
// active hold returns Result.Held without deleting. A dry run only counts.
// Otherwise each step deletes batches of at most Options.BatchSize oldest-first
// until a batch deletes fewer than BatchSize rows. Any database error stops the
// run and is returned wrapped with the class and step.
func Run(ctx context.Context, db DB, holds Holds, class Class, opts Options, log *slog.Logger) (Result, error) {
	return run(ctx, db, holds, class, opts, log, time.Now())
}

// run is Run with an injected clock for deterministic tests.
func run(ctx context.Context, db DB, holds Holds, class Class, opts Options, log *slog.Logger, now time.Time) (Result, error) {
	res := Result{Counts: map[string]int64{}, DryRun: opts.DryRun}
	if opts.Interval == 0 {
		return res, nil
	}
	if holds == nil {
		return res, errors.New("retention: holds checker is required")
	}
	if db == nil {
		return res, errors.New("retention: database is required")
	}
	if !opts.DryRun && opts.BatchSize <= 0 {
		return res, fmt.Errorf("retention: batch size must be positive, got %d", opts.BatchSize)
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	active, err := holds.Active(ctx, class.ID)
	if err != nil {
		return res, fmt.Errorf("retention: class %q hold check: %w", class.ID, err)
	}
	if active {
		res.Held = true
		log.Info("retention class held", "class", class.ID)
		return res, nil
	}

	for _, step := range class.Steps {
		if step.Name == "" {
			return res, errors.New("retention: step name is required")
		}
		var args []any
		if step.Args != nil {
			args = step.Args(now)
		}

		if opts.DryRun {
			n, err := countStep(ctx, db, step, args)
			if err != nil {
				return res, err
			}
			res.Counts[step.Name] += n
			log.Info("retention dry run", "class", class.ID, "step", step.Name, "rows", n)
			continue
		}

		for {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			execArgs := make([]any, 0, len(args)+1)
			execArgs = append(execArgs, args...)
			execArgs = append(execArgs, opts.BatchSize)

			tag, err := db.Exec(ctx, step.SQL, execArgs...)
			if err != nil {
				return res, fmt.Errorf("retention: class %q step %q: %w", class.ID, step.Name, err)
			}
			var n int64
			if tag != nil {
				n = tag.RowsAffected()
			}
			res.Counts[step.Name] += n
			if n > 0 {
				log.Info("retention batch deleted", "class", class.ID, "step", step.Name, "rows", n)
			}
			if n < int64(opts.BatchSize) {
				break
			}
		}
	}

	return res, nil
}

// countStep plans one step in a dry run: it runs the step's DELETE as a
// count(*) with an unbounded batch limit and never mutates.
func countStep(ctx context.Context, db DB, step Step, args []any) (int64, error) {
	query, err := countSQL(step.SQL)
	if err != nil {
		return 0, fmt.Errorf("retention: step %q: %w", step.Name, err)
	}
	countArgs := make([]any, 0, len(args)+1)
	countArgs = append(countArgs, args...)
	countArgs = append(countArgs, int64(math.MaxInt64))

	var n int64
	if err := db.QueryRow(ctx, query, countArgs...).Scan(&n); err != nil {
		return 0, fmt.Errorf("retention: step %q count: %w", step.Name, err)
	}
	return n, nil
}

// countSQL turns "DELETE FROM <body>" into "SELECT count(*) FROM <body>".
func countSQL(sql string) (string, error) {
	const deletePrefix = "DELETE FROM "
	trimmed := strings.TrimLeft(sql, " \t\r\n")
	if len(trimmed) < len(deletePrefix) || !strings.EqualFold(trimmed[:len(deletePrefix)], deletePrefix) {
		return "", fmt.Errorf("dry-run counting needs SQL starting with %q", strings.TrimSpace(deletePrefix))
	}
	return "SELECT count(*) FROM " + trimmed[len(deletePrefix):], nil
}

// activeHoldSQL is the legal-hold interlock query. A hold record with a NULL
// released_at is active; holds are class-scoped.
const activeHoldSQL = `SELECT EXISTS(SELECT 1 FROM legal_holds WHERE class_id=$1 AND released_at IS NULL)`

// PostgresHolds is the Holds implementation backed by a legal_holds table in
// the service's own Postgres database.
type PostgresHolds struct {
	DB DB
}

// Active reports whether classID has an unreleased legal hold.
func (h PostgresHolds) Active(ctx context.Context, classID string) (bool, error) {
	if h.DB == nil {
		return false, errors.New("retention: hold database is required")
	}
	var active bool
	if err := h.DB.QueryRow(ctx, activeHoldSQL, classID).Scan(&active); err != nil {
		return false, fmt.Errorf("retention: check legal hold for %q: %w", classID, err)
	}
	return active, nil
}

// Adapt wraps a pgx-style pool or connection (a value with
// Exec(context.Context, string, ...any) (T, error) where T has RowsAffected()
// int64, and QueryRow(context.Context, string, ...any) R where R has
// Scan(...any) error) into a DB. It exists so the module itself needs no
// Postgres driver dependency.
func Adapt[T interface{ RowsAffected() int64 }, R interface{ Scan(...any) error }, P interface {
	Exec(context.Context, string, ...any) (T, error)
	QueryRow(context.Context, string, ...any) R
}](pool P) DB {
	return poolAdapter[T, R, P]{pool: pool}
}

type poolAdapter[T interface{ RowsAffected() int64 }, R interface{ Scan(...any) error }, P interface {
	Exec(context.Context, string, ...any) (T, error)
	QueryRow(context.Context, string, ...any) R
}] struct {
	pool P
}

func (a poolAdapter[T, R, P]) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	return a.pool.Exec(ctx, sql, args...)
}

func (a poolAdapter[T, R, P]) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return a.pool.QueryRow(ctx, sql, args...)
}
