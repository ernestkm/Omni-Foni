package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func createIncidentForTest(t *testing.T, h http.Handler, body string, want int) incidentJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/incidents", "admin", body)
	if w.Code != want {
		t.Fatalf("create incident = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return incidentJSON{}
	}
	var incident incidentJSON
	if err := json.Unmarshal(w.Body.Bytes(), &incident); err != nil {
		t.Fatal(err)
	}
	return incident
}

func createProblemForTest(t *testing.T, h http.Handler, body string, want int) problemJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/problems", "admin", body)
	if w.Code != want {
		t.Fatalf("create problem = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return problemJSON{}
	}
	var problem problemJSON
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	return problem
}

func patchIncidentForTest(t *testing.T, h http.Handler, id, body string, want int) incidentJSON {
	t.Helper()
	w := doJSON(t, h, "PATCH", "/incidents/"+id, "admin", body)
	if w.Code != want {
		t.Fatalf("patch incident = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var incident incidentJSON
	if want == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &incident); err != nil {
			t.Fatal(err)
		}
	}
	return incident
}

func patchProblemForTest(t *testing.T, h http.Handler, id, body string, want int) problemJSON {
	t.Helper()
	w := doJSON(t, h, "PATCH", "/problems/"+id, "admin", body)
	if w.Code != want {
		t.Fatalf("patch problem = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var problem problemJSON
	if want == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
			t.Fatal(err)
		}
	}
	return problem
}

func incidentEventsForTest(t *testing.T, h http.Handler, id string) []incidentEventJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/incidents/"+id+"/events", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("incident events = %d: %s", w.Code, w.Body.String())
	}
	var events []incidentEventJSON
	if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	return events
}

func problemEventsForTest(t *testing.T, h http.Handler, id string) []problemEventJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/problems/"+id+"/events", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("problem events = %d: %s", w.Code, w.Body.String())
	}
	var events []problemEventJSON
	if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	return events
}

func TestIncidentLifecycleIdempotencyAndScoping(t *testing.T) {
	h := newITILHandler(t)
	ciA := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Voice platform","ci_type":"service"}`, testTenantA), http.StatusCreated)
	ciB := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Foreign platform","ci_type":"service"}`, testTenantB), http.StatusCreated)

	if w := doJSON(t, h, "GET", "/incidents", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", w.Code)
	}
	if w := doJSON(t, h, "GET", "/incidents", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", w.Code)
	}
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"No key","severity":"major","cis":[]}`, testTenantA), http.StatusBadRequest)
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Bad severity","severity":"urgent","idempotency_key":"k"}`, testTenantA), http.StatusBadRequest)
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Cross tenant","severity":"major","idempotency_key":"k","cis":[{"ci_id":%q}]}`,
		testTenantA, ciB.CIID), http.StatusBadRequest)
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Missing","severity":"major","idempotency_key":"k","cis":[{"ci_id":"00000000-0000-4000-8000-000000000999"}]}`,
		testTenantA), http.StatusBadRequest)
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Duplicate","severity":"major","idempotency_key":"k","cis":[{"ci_id":%q},{"ci_id":%q}]}`,
		testTenantA, ciA.CIID, ciA.CIID), http.StatusBadRequest)
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Bad impact","severity":"major","idempotency_key":"k","cis":[{"ci_id":%q,"impact":"severe"}]}`,
		testTenantA, ciA.CIID), http.StatusBadRequest)

	body := fmt.Sprintf(
		`{"tenant_id":%q,"title":"SIP trunk down","description":"no audio","severity":"critical","owner":"noc",`+
			`"idempotency_key":"inc-1","cis":[{"ci_id":%q,"impact":"primary"}]}`, testTenantA, ciA.CIID)
	incident := createIncidentForTest(t, h, body, http.StatusCreated)
	if incident.State != "new" || incident.TenantID != testTenantA || len(incident.CIs) != 1 ||
		incident.CIs[0].CIID != ciA.CIID || incident.CIs[0].Impact != "primary" {
		t.Fatalf("created incident: %+v", incident)
	}
	replay := createIncidentForTest(t, h, body, http.StatusOK)
	if replay.IncidentID != incident.IncidentID {
		t.Fatalf("replay id = %s, want %s", replay.IncidentID, incident.IncidentID)
	}
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"SIP trunk down","description":"changed","severity":"critical","idempotency_key":"inc-1"}`,
		testTenantA), http.StatusConflict)
	// Same key is reusable for a different tenant.
	createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"SIP trunk down","severity":"critical","idempotency_key":"inc-1"}`, testTenantB),
		http.StatusCreated)

	if w := doJSON(t, h, "GET", "/incidents?tenant_id="+testTenantA, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list by tenant = %d: %s", w.Code, w.Body.String())
	} else {
		var incidents []incidentJSON
		_ = json.Unmarshal(w.Body.Bytes(), &incidents)
		if len(incidents) != 1 || incidents[0].IncidentID != incident.IncidentID {
			t.Fatalf("tenant A incidents: %+v", incidents)
		}
	}
	if w := doJSON(t, h, "GET", "/incidents?ci_id="+ciA.CIID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list by ci = %d: %s", w.Code, w.Body.String())
	} else {
		var incidents []incidentJSON
		_ = json.Unmarshal(w.Body.Bytes(), &incidents)
		if len(incidents) != 1 {
			t.Fatalf("ci incidents: %+v", incidents)
		}
	}
	if w := doJSON(t, h, "GET", "/incidents?state=new&severity=critical", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("filter list = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "GET", "/incidents?tenant_id=nope", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad tenant filter = %d, want 400", w.Code)
	}

	if got := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"closed"}`, http.StatusConflict); got.IncidentID != "" {
		t.Fatal("new -> closed accepted")
	}
	acked := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"acknowledged","owner":"oncall"}`, http.StatusOK)
	if acked.State != "acknowledged" || acked.Owner != "oncall" || acked.AcknowledgedAt == nil {
		t.Fatalf("acknowledged: %+v", acked)
	}
	patchIncidentForTest(t, h, incident.IncidentID, `{"state":"in_progress"}`, http.StatusOK)
	resolved := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"resolved","description":"rca pending"}`, http.StatusOK)
	if resolved.ResolvedAt == nil || resolved.Description != "rca pending" {
		t.Fatalf("resolved: %+v", resolved)
	}
	reopened := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"in_progress"}`, http.StatusOK)
	if reopened.ResolvedAt != nil {
		t.Fatalf("reopen kept resolved_at: %+v", reopened)
	}
	patchIncidentForTest(t, h, incident.IncidentID, `{"state":"resolved"}`, http.StatusOK)
	closed := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"closed"}`, http.StatusOK)
	if closed.ClosedAt == nil {
		t.Fatalf("closed: %+v", closed)
	}
	if got := patchIncidentForTest(t, h, incident.IncidentID, `{"state":"in_progress"}`, http.StatusConflict); got.IncidentID != "" {
		t.Fatal("closed incident reopened")
	}
	if got := patchIncidentForTest(t, h, incident.IncidentID, `{"cis":[]}`, http.StatusConflict); got.IncidentID != "" {
		t.Fatal("closed incident cis changed")
	}
	events := incidentEventsForTest(t, h, incident.IncidentID)
	// new, acknowledged, in_progress, resolved, in_progress (reopen), resolved, closed.
	if len(events) != 7 {
		t.Fatalf("incident events: %+v", events)
	}
	if events[0].FromState != nil || events[0].ToState != "new" || events[4].ToState != "in_progress" ||
		events[4].Reason != nil {
		t.Fatalf("event shape: %+v", events)
	}

	// CI links are replaceable while the incident is open.
	foreign := createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Tracked","severity":"minor","idempotency_key":"inc-2","cis":[{"ci_id":%q}]}`,
		testTenantA, ciA.CIID), http.StatusCreated)
	updated := patchIncidentForTest(t, h, foreign.IncidentID, `{"cis":[]}`, http.StatusOK)
	if len(updated.CIs) != 0 {
		t.Fatalf("cis not cleared: %+v", updated.CIs)
	}
	if w := doJSON(t, h, "GET", "/incidents/"+foreign.IncidentID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("get incident = %d", w.Code)
	}
	if w := doJSON(t, h, "GET", "/incidents/00000000-0000-4000-8000-000000000999", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing incident = %d, want 404", w.Code)
	}
	if w := doJSON(t, h, "GET", "/incidents/00000000-0000-4000-8000-000000000999/events", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing incident events = %d, want 404", w.Code)
	}
}

func TestProblemLifecycleAndIncidentLinks(t *testing.T) {
	h := newITILHandler(t)
	first := createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Trunk down","severity":"critical","idempotency_key":"inc-a"}`, testTenantA),
		http.StatusCreated)
	second := createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Trunk flapping","severity":"major","idempotency_key":"inc-b"}`, testTenantA),
		http.StatusCreated)
	foreign := createIncidentForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Foreign","severity":"major","idempotency_key":"inc-c"}`, testTenantB),
		http.StatusCreated)

	createProblemForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"No key","severity":"major"}`, testTenantA), http.StatusBadRequest)
	createProblemForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Cross tenant","severity":"major","idempotency_key":"p","incident_ids":[%q]}`,
		testTenantA, foreign.IncidentID), http.StatusBadRequest)
	createProblemForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Duplicate","severity":"major","idempotency_key":"p","incident_ids":[%q,%q]}`,
		testTenantA, first.IncidentID, first.IncidentID), http.StatusBadRequest)

	body := fmt.Sprintf(
		`{"tenant_id":%q,"title":"Carrier outage","description":"upstream","severity":"critical",`+
			`"idempotency_key":"prob-1","incident_ids":[%q,%q]}`,
		testTenantA, second.IncidentID, first.IncidentID)
	problem := createProblemForTest(t, h, body, http.StatusCreated)
	if problem.State != "new" || problem.TenantID != testTenantA || len(problem.Incidents) != 2 {
		t.Fatalf("created problem: %+v", problem)
	}
	// Incidents come back in creation order regardless of input order.
	if problem.Incidents[0].IncidentID != first.IncidentID || problem.Incidents[1].IncidentID != second.IncidentID {
		t.Fatalf("problem incidents: %+v", problem.Incidents)
	}
	replay := createProblemForTest(t, h, body, http.StatusOK)
	if replay.ProblemID != problem.ProblemID {
		t.Fatalf("replay id = %s, want %s", replay.ProblemID, problem.ProblemID)
	}
	createProblemForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"title":"Carrier outage","severity":"critical","idempotency_key":"prob-1","incident_ids":[%q]}`,
		testTenantA, first.IncidentID), http.StatusConflict)

	if w := doJSON(t, h, "GET", "/problems?incident_id="+first.IncidentID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list by incident = %d: %s", w.Code, w.Body.String())
	} else {
		var problems []problemJSON
		_ = json.Unmarshal(w.Body.Bytes(), &problems)
		if len(problems) != 1 || problems[0].ProblemID != problem.ProblemID {
			t.Fatalf("incident problems: %+v", problems)
		}
	}
	if w := doJSON(t, h, "GET", "/problems?state=new&severity=critical&tenant_id="+testTenantA, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("filter list = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "GET", "/problems?incident_id=nope", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad incident filter = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "GET", "/problems", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", w.Code)
	}

	if got := patchProblemForTest(t, h, problem.ProblemID, `{"state":"resolved"}`, http.StatusConflict); got.ProblemID != "" {
		t.Fatal("new -> resolved accepted")
	}
	if got := patchProblemForTest(t, h, problem.ProblemID, `{"title":"nope"}`, http.StatusBadRequest); got.ProblemID != "" {
		t.Fatal("immutable title accepted")
	}
	patchProblemForTest(t, h, problem.ProblemID, `{"state":"investigating","owner":"problem-mgr"}`, http.StatusOK)
	known := patchProblemForTest(t, h, problem.ProblemID,
		`{"state":"known_error","root_cause":"carrier fibre cut","workaround":"route via backup trunk"}`, http.StatusOK)
	if known.RootCause != "carrier fibre cut" || known.Workaround != "route via backup trunk" || known.Owner != "problem-mgr" {
		t.Fatalf("known_error: %+v", known)
	}
	resolved := patchProblemForTest(t, h, problem.ProblemID, `{"state":"resolved"}`, http.StatusOK)
	if resolved.ResolvedAt == nil {
		t.Fatalf("resolved: %+v", resolved)
	}
	reopened := patchProblemForTest(t, h, problem.ProblemID, `{"state":"investigating"}`, http.StatusOK)
	if reopened.ResolvedAt != nil {
		t.Fatalf("reopen kept resolved_at: %+v", reopened)
	}
	patchProblemForTest(t, h, problem.ProblemID, `{"state":"known_error"}`, http.StatusOK)
	patchProblemForTest(t, h, problem.ProblemID, `{"state":"resolved"}`, http.StatusOK)
	closed := patchProblemForTest(t, h, problem.ProblemID, `{"state":"closed"}`, http.StatusOK)
	if closed.ClosedAt == nil {
		t.Fatalf("closed: %+v", closed)
	}
	if got := patchProblemForTest(t, h, problem.ProblemID, `{"state":"investigating"}`, http.StatusConflict); got.ProblemID != "" {
		t.Fatal("closed problem reopened")
	}
	events := problemEventsForTest(t, h, problem.ProblemID)
	// new, investigating, known_error, resolved, investigating (reopen), known_error, resolved, closed.
	if len(events) != 8 || events[0].ToState != "new" || events[7].ToState != "closed" {
		t.Fatalf("problem events: %+v", events)
	}
	if w := doJSON(t, h, "GET", "/problems/00000000-0000-4000-8000-000000000999", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing problem = %d, want 404", w.Code)
	}
	if w := doJSON(t, h, "GET", "/problems/00000000-0000-4000-8000-000000000999/events", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing problem events = %d, want 404", w.Code)
	}
	// Problems are operational records: they do not write change-control events.
	if w := doJSON(t, h, "GET", "/changes?entity_type=incident", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("incident change trail = %d", w.Code)
	} else {
		var trail struct {
			Count int `json:"count"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &trail)
		if trail.Count != 0 {
			t.Fatalf("incidents leaked into change trail: %d", trail.Count)
		}
	}
}
