package main

import (
	"context"
	"testing"
	"time"
)

func TestSLAInterval(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	if interval, err := slaInterval(get); err != nil || interval != 0 {
		t.Fatalf("unset = %v, %v; want disabled", interval, err)
	}
	env["CATALOGUE_SLA_INTERVAL"] = "1m"
	if interval, err := slaInterval(get); err != nil || interval != time.Minute {
		t.Fatalf("1m = %v, %v", interval, err)
	}
	for _, bad := range []string{"-1m", "soon"} {
		env["CATALOGUE_SLA_INTERVAL"] = bad
		if _, err := slaInterval(get); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func resetSLA(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE trouble_ticket_events, trouble_tickets, alarm_groups, sla_policies CASCADE`); err != nil {
		t.Fatal(err)
	}
}

// seedSLATicket inserts one SLA policy, alarm group and ticket. Nil response or
// resolved times mean "not yet happened".
func seedSLATicket(t *testing.T, responseDue, resolutionDue time.Time, responseAt, resolvedAt *time.Time) string {
	t.Helper()
	var policyID, groupID, ticketID string
	ctx := context.Background()
	if err := pool.QueryRow(ctx,
		`INSERT INTO sla_policies (name, response_seconds, resolution_seconds)
		 VALUES ('sla-test-' || clock_timestamp()::text, 60, 60)
		 RETURNING sla_policy_id::text`).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO alarm_groups (tenant_id, correlation_key, highest_severity, alarm_count,
		    first_raised_at, last_raised_at)
		 VALUES ($1::uuid, 'corr-' || clock_timestamp()::text, 'major', 1, now(), now()) RETURNING alarm_group_id::text`,
		testTenantA).Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO trouble_tickets (alarm_group_id, sla_policy_id, request_hash, title, severity,
		    response_due_at, resolution_due_at, response_at, resolved_at)
		 VALUES ($1::uuid, $2::uuid, 'hash', 'SLA ticket', 'major', $3, $4, $5, $6)
		 RETURNING trouble_ticket_id::text`,
		groupID, policyID, responseDue, resolutionDue, responseAt, resolvedAt).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	return ticketID
}

func countBreachEvents(t *testing.T, ticketID, reason string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM trouble_ticket_events WHERE trouble_ticket_id = $1::uuid AND reason = $2`,
		ticketID, reason).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSLATickRecordsBreachesOnce: both misses get exactly one event, and a
// second tick writes nothing.
func TestSLATickRecordsBreachesOnce(t *testing.T) {
	resetSLA(t)
	now := time.Now()
	ticketID := seedSLATicket(t, now.Add(-time.Hour), now.Add(-time.Minute), nil, nil)

	response, resolution, err := RunSLATick(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if response != 1 || resolution != 1 {
		t.Fatalf("tick = %d/%d, want 1/1", response, resolution)
	}
	if n := countBreachEvents(t, ticketID, slaResponseBreach); n != 1 {
		t.Fatalf("response events = %d, want 1", n)
	}
	if n := countBreachEvents(t, ticketID, slaResolutionBreach); n != 1 {
		t.Fatalf("resolution events = %d, want 1", n)
	}

	response, resolution, err = RunSLATick(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if response != 0 || resolution != 0 {
		t.Fatalf("second tick = %d/%d, want 0/0", response, resolution)
	}
	if n := countBreachEvents(t, ticketID, slaResponseBreach); n != 1 {
		t.Fatalf("response events after retick = %d, want 1", n)
	}
}

// TestSLATickSkipsMetWindows: nothing is written while both windows are open or
// met in time.
func TestSLATickSkipsMetWindows(t *testing.T) {
	resetSLA(t)
	now := time.Now()
	responded := now.Add(-2 * time.Hour)
	resolved := now.Add(-90 * time.Minute)
	seedSLATicket(t, now.Add(time.Hour), now.Add(2*time.Hour), nil, nil)
	seedSLATicket(t, now.Add(-time.Hour), now.Add(-time.Hour), &responded, &resolved)

	response, resolution, err := RunSLATick(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if response != 0 || resolution != 0 {
		t.Fatalf("tick = %d/%d, want 0/0", response, resolution)
	}
}

// TestSLATickLateResponseAndResolution: a late response breaches only the
// response window, and a late resolution is recorded separately.
func TestSLATickLateResponseAndResolution(t *testing.T) {
	resetSLA(t)
	now := time.Now()
	lateResponse := now.Add(-30 * time.Minute)
	ticketID := seedSLATicket(t, now.Add(-time.Hour), now.Add(time.Hour), &lateResponse, nil)

	response, resolution, err := RunSLATick(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if response != 1 || resolution != 0 {
		t.Fatalf("tick = %d/%d, want 1/0", response, resolution)
	}
	if n := countBreachEvents(t, ticketID, slaResponseBreach); n != 1 {
		t.Fatalf("response events = %d, want 1", n)
	}
	if n := countBreachEvents(t, ticketID, slaResolutionBreach); n != 0 {
		t.Fatalf("resolution events = %d, want 0", n)
	}
}
