package main

import (
	"context"
	"testing"
	"time"

	"omnifoni/retention"
)

func pruneOptions() retention.Options {
	return retention.Options{Interval: time.Hour, BatchSize: 1000}
}

// resetRetention clears schedule artifacts and the hold interlock.
func resetRetention(t *testing.T) {
	t.Helper()
	if _, err := schedDB.pool.Exec(context.Background(),
		`TRUNCATE report_artifacts, schedules, legal_holds CASCADE`); err != nil {
		t.Fatal(err)
	}
}

// seedArtifact stores one artifact and ages it by age.
func seedArtifact(t *testing.T, slot string, age time.Duration) string {
	t.Helper()
	ctx := context.Background()
	sch, err := schedDB.CreateSchedule(ctx, newTestSchedule("t-ret"))
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := schedDB.InsertArtifact(ctx, Artifact{
		ScheduleID: sch.ScheduleID, SlotKey: slot,
		PeriodFrom: time.Now().Add(-time.Hour), PeriodTo: time.Now(),
		RowCount: 1, CSVBody: "csv",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := schedDB.pool.Exec(ctx,
		`UPDATE report_artifacts SET created_at = $2 WHERE artifact_id = $1`,
		a.ArtifactID, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
	return a.ArtifactID
}

func artifactIDs(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := schedDB.pool.Query(context.Background(), `SELECT artifact_id FROM report_artifacts`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// TestArtifactRetentionPrunesOnlyPastDays: a 100-day-old artifact is pruned
// and a 10-day-old one survives.
func TestArtifactRetentionPrunesOnlyPastDays(t *testing.T) {
	resetRetention(t)
	old := seedArtifact(t, "old", 100*24*time.Hour)
	fresh := seedArtifact(t, "fresh", 10*24*time.Hour)

	res, err := RunArtifactRetention(context.Background(), schedDB.pool, 90, pruneOptions())
	if err != nil {
		t.Fatalf("RunArtifactRetention: %v", err)
	}
	if got := res.Counts["report_artifacts"]; got != 1 {
		t.Fatalf("deleted = %d, want 1", got)
	}
	ids := artifactIDs(t)
	if ids[old] {
		t.Fatal("100-day-old artifact survived")
	}
	if !ids[fresh] {
		t.Fatal("10-day-old artifact was deleted")
	}
}

// TestArtifactRetentionHonoursConfiguredDays: the caller's period (the
// REPORTS_SCHED_RETENTION_DAYS value) decides eligibility.
func TestArtifactRetentionHonoursConfiguredDays(t *testing.T) {
	resetRetention(t)
	days40 := seedArtifact(t, "days-40", 40*24*time.Hour)
	days10 := seedArtifact(t, "days-10", 10*24*time.Hour)

	res, err := RunArtifactRetention(context.Background(), schedDB.pool, 30, pruneOptions())
	if err != nil {
		t.Fatalf("RunArtifactRetention: %v", err)
	}
	if got := res.Counts["report_artifacts"]; got != 1 {
		t.Fatalf("deleted = %d, want 1", got)
	}
	ids := artifactIDs(t)
	if ids[days40] {
		t.Fatal("40-day-old artifact survived a 30-day period")
	}
	if !ids[days10] {
		t.Fatal("10-day-old artifact was deleted by a 30-day period")
	}
}

// TestArtifactRetentionBatchesAndRerunIsNoOp: with a batch size of one the
// loop still drains every eligible row, and a rerun deletes nothing.
func TestArtifactRetentionBatchesAndRerunIsNoOp(t *testing.T) {
	resetRetention(t)
	seedArtifact(t, "old-1", 120*24*time.Hour)
	seedArtifact(t, "old-2", 100*24*time.Hour)
	fresh := seedArtifact(t, "fresh", 10*24*time.Hour)
	opts := pruneOptions()
	opts.BatchSize = 1

	res, err := RunArtifactRetention(context.Background(), schedDB.pool, 90, opts)
	if err != nil {
		t.Fatalf("RunArtifactRetention: %v", err)
	}
	if got := res.Counts["report_artifacts"]; got != 2 {
		t.Fatalf("deleted = %d, want 2", got)
	}
	if ids := artifactIDs(t); len(ids) != 1 || !ids[fresh] {
		t.Fatalf("remaining = %v, want only fresh", ids)
	}

	res, err = RunArtifactRetention(context.Background(), schedDB.pool, 90, opts)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if got := res.Counts["report_artifacts"]; got != 0 {
		t.Fatalf("rerun deleted = %d, want 0", got)
	}
}

// TestArtifactRetentionHonoursHold: an active hold pauses the class, even for
// a dry run; releasing it resumes pruning.
func TestArtifactRetentionHonoursHold(t *testing.T) {
	resetRetention(t)
	ctx := context.Background()
	held := seedArtifact(t, "held", 100*24*time.Hour)

	var holdID int64
	if err := schedDB.pool.QueryRow(ctx,
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ($1, 'case-1', 'litigation', 'test') RETURNING hold_id`, reportArtifactClassID).Scan(&holdID); err != nil {
		t.Fatal(err)
	}

	res, err := RunArtifactRetention(ctx, schedDB.pool, 90, pruneOptions())
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if !artifactIDs(t)[held] {
		t.Fatal("held run deleted the artifact")
	}

	dry := pruneOptions()
	dry.DryRun = true
	res, err = RunArtifactRetention(ctx, schedDB.pool, 90, dry)
	if err != nil {
		t.Fatalf("held dry run: %v", err)
	}
	if !res.Held || !artifactIDs(t)[held] {
		t.Fatal("held dry run touched the artifact")
	}

	if _, err := schedDB.pool.Exec(ctx, `UPDATE legal_holds SET released_at = now() WHERE hold_id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	res, err = RunArtifactRetention(ctx, schedDB.pool, 90, pruneOptions())
	if err != nil {
		t.Fatalf("run after release: %v", err)
	}
	if got := res.Counts["report_artifacts"]; got != 1 {
		t.Fatalf("deleted after release = %d, want 1", got)
	}
	if artifactIDs(t)[held] {
		t.Fatal("artifact survived a released hold")
	}
}

// TestArtifactRetentionDryRunCountsWithoutDeleting: a dry run reports the
// candidate and leaves the row in place.
func TestArtifactRetentionDryRunCountsWithoutDeleting(t *testing.T) {
	resetRetention(t)
	old := seedArtifact(t, "old", 100*24*time.Hour)
	opts := pruneOptions()
	opts.DryRun = true

	res, err := RunArtifactRetention(context.Background(), schedDB.pool, 90, opts)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Counts["report_artifacts"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted row", res)
	}
	if !artifactIDs(t)[old] {
		t.Fatal("dry run deleted the artifact")
	}
}

// TestArtifactRetentionDeletesOldestFirst: with a batch size of one, the first
// batch removes the oldest eligible row. The context is cancelled after that
// batch so exactly one delete executes.
func TestArtifactRetentionDeletesOldestFirst(t *testing.T) {
	resetRetention(t)
	oldest := seedArtifact(t, "oldest", 120*24*time.Hour)
	older := seedArtifact(t, "older", 100*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelAfterFirstExec{DB: retention.Adapt(schedDB.pool), cancel: cancel}
	opts := retention.Options{Interval: time.Hour, BatchSize: 1}
	if _, err := retention.Run(ctx, db, retention.PostgresHolds{DB: retention.Adapt(schedDB.pool)},
		artifactRetentionClass(90), opts, nil); err != nil && ctx.Err() == nil {
		t.Fatalf("first batch: %v", err)
	}

	ids := artifactIDs(t)
	if ids[oldest] {
		t.Fatal("first batch did not delete the oldest row")
	}
	if !ids[older] {
		t.Fatal("first batch deleted a newer row")
	}
}

// cancelAfterFirstExec delegates to a real DB and cancels the run context right
// after its first Exec, so a batched run stops after exactly one batch.
type cancelAfterFirstExec struct {
	retention.DB
	cancel context.CancelFunc
	execs  int
}

func (c *cancelAfterFirstExec) Exec(ctx context.Context, sql string, args ...any) (retention.CommandTag, error) {
	tag, err := c.DB.Exec(ctx, sql, args...)
	c.execs++
	if c.execs == 1 {
		c.cancel()
	}
	return tag, err
}
