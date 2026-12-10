package retention

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

type call struct {
	sql  string
	args []any
}

type fakeTag int64

func (t fakeTag) RowsAffected() int64 { return int64(t) }

type fakeRow struct {
	value any
	err   error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) == 0 {
		return nil
	}
	switch p := dest[0].(type) {
	case *int64:
		*p, _ = r.value.(int64)
	case *bool:
		*p, _ = r.value.(bool)
	}
	return nil
}

type fakeDB struct {
	execTags   []int64
	execErr    error
	execCalls  []call
	rowValue   any
	rowErr     error
	queryCalls []call
}

func (f *fakeDB) Exec(_ context.Context, sql string, args ...any) (CommandTag, error) {
	f.execCalls = append(f.execCalls, call{sql: sql, args: append([]any(nil), args...)})
	if f.execErr != nil {
		return nil, f.execErr
	}
	var n int64
	if len(f.execTags) > 0 {
		n, f.execTags = f.execTags[0], f.execTags[1:]
	}
	return fakeTag(n), nil
}

func (f *fakeDB) QueryRow(_ context.Context, sql string, args ...any) Row {
	f.queryCalls = append(f.queryCalls, call{sql: sql, args: append([]any(nil), args...)})
	return fakeRow{value: f.rowValue, err: f.rowErr}
}

type fakeHolds struct {
	active bool
	err    error
	calls  []string
}

func (h *fakeHolds) Active(_ context.Context, classID string) (bool, error) {
	h.calls = append(h.calls, classID)
	return h.active, h.err
}

func testStep() Step {
	return Step{
		Name: "cdrs",
		SQL:  "DELETE FROM cdrs WHERE id IN (SELECT id FROM cdrs WHERE created_at < $1 ORDER BY created_at LIMIT $2)",
		Args: func(now time.Time) []any { return []any{now.Add(-90 * 24 * time.Hour)} },
	}
}

func testClass() Class {
	return Class{ID: "cdr", Steps: []Step{testStep()}}
}

func testOptions() Options {
	return Options{Interval: time.Hour, BatchSize: 10}
}

func TestRunHeldDeletesNothing(t *testing.T) {
	db := &fakeDB{}
	holds := &fakeHolds{active: true}

	res, err := run(context.Background(), db, holds, testClass(), testOptions(), nil, testNow)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if len(db.execCalls) != 0 || len(db.queryCalls) != 0 {
		t.Fatalf("held run touched the database: exec=%d query=%d", len(db.execCalls), len(db.queryCalls))
	}
	if len(holds.calls) != 1 || holds.calls[0] != "cdr" {
		t.Fatalf("hold checks = %v, want [cdr]", holds.calls)
	}
}

func TestRunHoldErrorPropagates(t *testing.T) {
	boom := errors.New("hold lookup failed")
	holds := &fakeHolds{err: boom}

	_, err := run(context.Background(), &fakeDB{}, holds, testClass(), testOptions(), nil, testNow)
	if !errors.Is(err, boom) {
		t.Fatalf("run error = %v, want %v", err, boom)
	}
}

func TestRunDryRunCountsWithoutMutating(t *testing.T) {
	db := &fakeDB{rowValue: int64(42)}

	res, err := run(context.Background(), db, &fakeHolds{}, testClass(), Options{
		Interval: time.Hour, BatchSize: 10, DryRun: true,
	}, nil, testNow)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.DryRun {
		t.Fatal("DryRun = false, want true")
	}
	if got := res.Counts["cdrs"]; got != 42 {
		t.Fatalf("count = %d, want 42", got)
	}
	if len(db.execCalls) != 0 {
		t.Fatalf("dry run executed %d delete statements, want 0", len(db.execCalls))
	}
	if len(db.queryCalls) != 1 {
		t.Fatalf("dry run ran %d count queries, want 1", len(db.queryCalls))
	}
	q := db.queryCalls[0]
	if !strings.HasPrefix(q.sql, "SELECT count(*) FROM cdrs") {
		t.Fatalf("count SQL = %q, want a SELECT count(*) over cdrs", q.sql)
	}
	if len(q.args) != 2 {
		t.Fatalf("count args = %v, want cutoff and an unbounded batch limit", q.args)
	}
	if q.args[0] != testNow.Add(-90*24*time.Hour) {
		t.Fatalf("count cutoff = %v, want %v", q.args[0], testNow.Add(-90*24*time.Hour))
	}
	if q.args[1] != int64(math.MaxInt64) {
		t.Fatalf("count batch arg = %v, want MaxInt64", q.args[1])
	}
}

func TestRunRepeatsBatchesUntilShort(t *testing.T) {
	db := &fakeDB{execTags: []int64{3, 3, 1}}

	res, err := run(context.Background(), db, &fakeHolds{}, testClass(), Options{
		Interval: time.Hour, BatchSize: 3,
	}, nil, testNow)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(db.execCalls) != 3 {
		t.Fatalf("exec calls = %d, want 3 (full, full, short)", len(db.execCalls))
	}
	if got := res.Counts["cdrs"]; got != 7 {
		t.Fatalf("count = %d, want 7", got)
	}
}

func TestRunBindsOldestFirstArgsAndBatch(t *testing.T) {
	db := &fakeDB{execTags: []int64{1}}

	if _, err := run(context.Background(), db, &fakeHolds{}, testClass(), testOptions(), nil, testNow); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(db.execCalls) != 1 {
		t.Fatalf("exec calls = %d, want 1", len(db.execCalls))
	}
	c := db.execCalls[0]
	if !strings.Contains(c.sql, "ORDER BY created_at") {
		t.Fatalf("delete SQL = %q, want an oldest-first ORDER BY", c.sql)
	}
	if len(c.args) != 2 {
		t.Fatalf("delete args = %v, want cutoff and batch size", c.args)
	}
	if c.args[0] != testNow.Add(-90*24*time.Hour) {
		t.Fatalf("cutoff = %v, want %v", c.args[0], testNow.Add(-90*24*time.Hour))
	}
	if c.args[1] != 10 {
		t.Fatalf("batch arg = %v, want 10", c.args[1])
	}
}

func TestRunExecErrorPropagates(t *testing.T) {
	boom := errors.New("delete failed")
	db := &fakeDB{execErr: boom}

	_, err := run(context.Background(), db, &fakeHolds{}, testClass(), testOptions(), nil, testNow)
	if !errors.Is(err, boom) {
		t.Fatalf("run error = %v, want %v", err, boom)
	}
}

func TestRunCountErrorPropagates(t *testing.T) {
	boom := errors.New("count failed")
	db := &fakeDB{rowErr: boom}

	_, err := run(context.Background(), db, &fakeHolds{}, testClass(), Options{
		Interval: time.Hour, BatchSize: 10, DryRun: true,
	}, nil, testNow)
	if !errors.Is(err, boom) {
		t.Fatalf("run error = %v, want %v", err, boom)
	}
}

func TestRunDryRunRejectsNonDeleteSQL(t *testing.T) {
	class := Class{ID: "bad", Steps: []Step{{Name: "bad", SQL: "UPDATE t SET x = 1"}}}

	if _, err := run(context.Background(), &fakeDB{}, &fakeHolds{}, class, Options{
		Interval: time.Hour, BatchSize: 10, DryRun: true,
	}, nil, testNow); err == nil {
		t.Fatal("run succeeded on non-DELETE SQL, want error")
	}
}

func TestRunDisabledIntervalIsNoOp(t *testing.T) {
	db := &fakeDB{}
	holds := &fakeHolds{active: true}

	res, err := run(context.Background(), db, holds, testClass(), Options{Interval: 0, BatchSize: 10}, nil, testNow)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Held || len(res.Counts) != 0 {
		t.Fatalf("result = %+v, want an empty no-op result", res)
	}
	if len(holds.calls) != 0 {
		t.Fatalf("hold checks = %v, want none when retention is disabled", holds.calls)
	}
	if len(db.execCalls) != 0 || len(db.queryCalls) != 0 {
		t.Fatalf("disabled run touched the database: exec=%d query=%d", len(db.execCalls), len(db.queryCalls))
	}
}

func TestRunNilHoldsFailsClosed(t *testing.T) {
	if _, err := run(context.Background(), &fakeDB{}, nil, testClass(), testOptions(), nil, testNow); err == nil {
		t.Fatal("run with nil holds succeeded, want error")
	}
}

func TestPostgresHoldsActive(t *testing.T) {
	db := &fakeDB{rowValue: true}
	active, err := PostgresHolds{DB: db}.Active(context.Background(), "cdr")
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if !active {
		t.Fatal("Active = false, want true")
	}
	if len(db.queryCalls) != 1 {
		t.Fatalf("queries = %d, want 1", len(db.queryCalls))
	}
	q := db.queryCalls[0]
	for _, want := range []string{"legal_holds", "class_id", "released_at IS NULL"} {
		if !strings.Contains(q.sql, want) {
			t.Fatalf("hold SQL = %q, want %q", q.sql, want)
		}
	}
	if len(q.args) != 1 || q.args[0] != "cdr" {
		t.Fatalf("hold args = %v, want [cdr]", q.args)
	}
}

func TestPostgresHoldsErrorPropagates(t *testing.T) {
	boom := errors.New("db down")
	if _, err := (PostgresHolds{DB: &fakeDB{rowErr: boom}}).Active(context.Background(), "cdr"); !errors.Is(err, boom) {
		t.Fatalf("Active error = %v, want %v", err, boom)
	}
}

// pgxishPool mimics the shape of *pgxpool.Pool: concrete tag and row types.
type pgxishPool struct {
	row any
}

type concreteTag int64

func (t concreteTag) RowsAffected() int64 { return int64(t) }

type concreteRow struct{ value any }

func (r concreteRow) Scan(dest ...any) error {
	if p, ok := dest[0].(*bool); ok {
		*p, _ = r.value.(bool)
	}
	return nil
}

func (p *pgxishPool) Exec(context.Context, string, ...any) (concreteTag, error) { return 5, nil }

func (p *pgxishPool) QueryRow(context.Context, string, ...any) concreteRow {
	return concreteRow{value: p.row}
}

func TestAdaptWrapsPgxStylePool(t *testing.T) {
	db := Adapt(&pgxishPool{row: true})
	tag, err := db.Exec(context.Background(), "DELETE FROM t")
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if tag.RowsAffected() != 5 {
		t.Fatalf("RowsAffected = %d, want 5", tag.RowsAffected())
	}
	var active bool
	if err := db.QueryRow(context.Background(), "SELECT EXISTS(...)").Scan(&active); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if !active {
		t.Fatal("Scan value = false, want true")
	}
}
