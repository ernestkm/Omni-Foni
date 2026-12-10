package main

import (
	"testing"
	"time"
)

func TestBackfillOptions(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	if _, ok, err := backfillOptions(get); ok || err != nil {
		t.Fatalf("unset = ok %v, err %v; want disabled", ok, err)
	}

	env["REPORTS_BACKFILL_FROM"] = "2026-12-01"
	opts, ok, err := backfillOptions(get)
	if !ok || err != nil {
		t.Fatalf("from only = ok %v, err %v", ok, err)
	}
	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if !opts.From.Equal(want) || !opts.To.IsZero() || opts.Limit != 0 {
		t.Fatalf("parsed = %+v, want from %s with no bounds", opts, want)
	}

	env["REPORTS_BACKFILL_FROM"] = "2026-12-01T10:30:00+02:00"
	env["REPORTS_BACKFILL_TO"] = "2026-12-02T00:00:00Z"
	env["REPORTS_BACKFILL_LIMIT"] = "25"
	opts, ok, err = backfillOptions(get)
	if !ok || err != nil || opts.Limit != 25 ||
		!opts.From.Equal(time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)) ||
		!opts.To.Equal(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("parsed = %+v, ok %v, err %v", opts, ok, err)
	}

	for _, bad := range [][2]string{
		{"REPORTS_BACKFILL_FROM", "yesterday"},
		{"REPORTS_BACKFILL_TO", "2026-01-01"}, // before from
		{"REPORTS_BACKFILL_LIMIT", "-1"},
		{"REPORTS_BACKFILL_LIMIT", "many"},
	} {
		env["REPORTS_BACKFILL_FROM"] = "2026-12-01"
		env["REPORTS_BACKFILL_TO"] = ""
		env["REPORTS_BACKFILL_LIMIT"] = ""
		env[bad[0]] = bad[1]
		if _, _, err := backfillOptions(get); err == nil {
			t.Fatalf("%s=%q accepted", bad[0], bad[1])
		}
	}
}

func TestBackfillWindow(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	opts := BackfillOptions{From: from, To: to}
	if inWindow(from.Add(-time.Second), opts) {
		t.Fatal("record before from included")
	}
	if !inWindow(from, opts) || !inWindow(to.Add(-time.Second), opts) {
		t.Fatal("record inside window excluded")
	}
	if inWindow(to, opts) {
		t.Fatal("record at the exclusive upper bound included")
	}
	opts.To = time.Time{}
	if !inWindow(from.Add(1000*time.Hour), opts) {
		t.Fatal("open-ended window excluded a later record")
	}
}
