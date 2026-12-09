package changeaudit

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"omnifoni/dbmigrate"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("CHANGEAUDIT_DSN")
	if dsn == "" {
		dsn = os.Getenv("CATALOGUE_DSN")
	}
	if dsn == "" {
		dsn = "postgres://postgres:dev-only@localhost:5432/catalogue"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	schema, err := os.ReadFile("../catalogue/migrations/0008_change_audit.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrations := fstest.MapFS{"migrations/0008_change_audit.sql": {Data: schema}}
	if err := dbmigrate.Run(context.Background(), pool, migrations, "migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE change_events`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func testEvent() Event {
	return Event{
		RequestID: "req-1", ActorType: "user", ActorID: "u-admin", ActorEmail: "a@x",
		Source: "http", EntityType: "rate", EntityKey: "2782",
	}
}

func TestApplyAndList(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	event := testEvent()
	if err := Apply(ctx, pool, event, func(pgx.Tx) (any, any, bool, error) {
		return nil, map[string]any{"prefix": "2782", "rate_per_sec": "0.010000"}, false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, pool, event, func(pgx.Tx) (any, any, bool, error) {
		return map[string]any{"prefix": "2782", "rate_per_sec": "0.010000"},
			map[string]any{"prefix": "2782", "rate_per_sec": "0.020000"}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	deleteEvent := event
	deleteEvent.Action = "delete"
	if err := Apply(ctx, pool, deleteEvent, func(pgx.Tx) (any, any, bool, error) {
		return map[string]any{"prefix": "2782", "rate_per_sec": "0.020000"}, nil, true, nil
	}); err != nil {
		t.Fatal(err)
	}

	events, total, err := List(ctx, pool, Filter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(events) != 3 {
		t.Fatalf("events total=%d len=%d: %+v", total, len(events), events)
	}
	for i, action := range []string{"delete", "update", "create"} {
		if events[i].Action != action || events[i].ActorType != "user" ||
			events[i].ActorID != "u-admin" || events[i].ActorEmail != "a@x" ||
			events[i].Source != "http" || events[i].RequestID != "req-1" ||
			events[i].ChangeID == "" || events[i].OccurredAt.IsZero() {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
	if string(events[0].Before) == "" || events[0].After != nil ||
		string(events[1].Before) == "" || string(events[1].After) == "" ||
		events[2].Before != nil || string(events[2].After) == "" {
		t.Fatalf("payloads = %+v", events)
	}

	events, total, err = List(ctx, pool, Filter{Action: "update", EntityType: "rate", ActorID: "u-admin", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(events) != 1 || events[0].Action != "update" {
		t.Fatalf("filtered = total %d %+v", total, events)
	}
	events, total, err = List(ctx, pool, Filter{Offset: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(events) != 1 || events[0].Action != "update" {
		t.Fatalf("page = total %d %+v", total, events)
	}
}

func TestApplyRollsBackMutationAndAuditFailure(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `TRUNCATE rates`); err != nil {
		t.Fatal(err)
	}
	event := testEvent()
	event.ActorType = "invalid"
	err := Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		if _, err := tx.Exec(ctx, `INSERT INTO rates (prefix, rate_per_sec) VALUES ('2782', 0.01)`); err != nil {
			return nil, nil, false, err
		}
		return nil, map[string]any{"prefix": "2782"}, false, nil
	})
	if err == nil {
		t.Fatal("invalid audit event succeeded")
	}
	var rates, audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rates`).Scan(&rates); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM change_events`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if rates != 0 || audits != 0 {
		t.Fatalf("rollback left rates=%d audits=%d", rates, audits)
	}
}

func TestApplyOperationErrorAndDeleteNotFound(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	event := testEvent()
	want := errors.New("operation failed")
	if err := Apply(ctx, pool, event, func(pgx.Tx) (any, any, bool, error) {
		return nil, nil, false, want
	}); !errors.Is(err, want) {
		t.Fatalf("operation error = %v, want %v", err, want)
	}
	event.Action = "delete"
	if err := Apply(ctx, pool, event, func(pgx.Tx) (any, any, bool, error) {
		return nil, nil, false, nil
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing = %v, want ErrNotFound", err)
	}
	_, total, err := List(ctx, pool, Filter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("events = %d, want 0", total)
	}
}
