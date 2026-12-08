package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func newAssuranceHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE trouble_ticket_events, trouble_tickets, sla_policies, alarms, alarm_groups,
		 order_events, service_order_resources, service_orders, customer_orders,
		 service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func createAlarmForTest(t *testing.T, h http.Handler, req alarmInput, want int) alarmJSON {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, h, "POST", "/alarms", "admin", string(body))
	if w.Code != want {
		t.Fatalf("create alarm = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return alarmJSON{}
	}
	var alarm alarmJSON
	if err := json.Unmarshal(w.Body.Bytes(), &alarm); err != nil {
		t.Fatal(err)
	}
	return alarm
}

func getAlarmGroupForTest(t *testing.T, h http.Handler, id string) alarmGroupJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/alarm-groups/"+id, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get alarm group = %d: %s", w.Code, w.Body.String())
	}
	var group alarmGroupJSON
	if err := json.Unmarshal(w.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	return group
}

func clearAlarmForTest(t *testing.T, h http.Handler, id string) alarmJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/alarms/"+id+"/clear", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("clear alarm = %d: %s", w.Code, w.Body.String())
	}
	var alarm alarmJSON
	if err := json.Unmarshal(w.Body.Bytes(), &alarm); err != nil {
		t.Fatal(err)
	}
	return alarm
}

func TestAlarmCorrelationAndResolution(t *testing.T) {
	h := newAssuranceHandler(t)
	offeringID, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Assured service","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Assured resource","resource_specification_id":%q}`, resourceSpecID))
	serviceID := recordString(service, "service_id")
	resourceID := recordString(resource, "resource_id")

	if w := doJSON(t, h, "POST", "/alarms", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous alarm = %d, want 401", w.Code)
	}
	if w := doJSON(t, h, "POST", "/alarms", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller alarm = %d, want 403", w.Code)
	}
	firstReq := alarmInput{Source: "sbc", ExternalEventID: "event-1", TenantID: testTenantA,
		CorrelationKey: "trunk-down", ServiceID: serviceID, ResourceID: resourceID,
		Severity: "major", Message: "Trunk degraded", RaisedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	first := createAlarmForTest(t, h, firstReq, http.StatusCreated)
	if first.AlarmGroupID == "" || first.ServiceID == nil || *first.ServiceID != serviceID || first.ResourceID == nil {
		t.Fatalf("first alarm: %+v", first)
	}
	group := getAlarmGroupForTest(t, h, first.AlarmGroupID)
	if group.AlarmCount != 1 || group.HighestSeverity != "major" || group.State != "active" {
		t.Fatalf("first group: %+v", group)
	}
	if got := createAlarmForTest(t, h, firstReq, http.StatusOK); got.AlarmID != first.AlarmID {
		t.Fatalf("alarm replay: %+v", got)
	}
	changed := firstReq
	changed.Severity = "critical"
	createAlarmForTest(t, h, changed, http.StatusConflict)

	// raised_at is omitted for the second event and its replay; the defaulting
	// timestamp must not make the replay payload differ.
	secondReq := alarmInput{Source: "sbc", ExternalEventID: "event-2", TenantID: testTenantA,
		CorrelationKey: "trunk-down", Severity: "critical", Message: "Trunk down"}
	second := createAlarmForTest(t, h, secondReq, http.StatusCreated)
	if second.AlarmGroupID != first.AlarmGroupID {
		t.Fatalf("second alarm formed another group: %+v", second)
	}
	createAlarmForTest(t, h, secondReq, http.StatusOK)
	group = getAlarmGroupForTest(t, h, first.AlarmGroupID)
	if group.AlarmCount != 2 || group.HighestSeverity != "critical" || len(group.Alarms) != 2 {
		t.Fatalf("correlated group: %+v", group)
	}
	if got := listAlarmRecordsForTest(t, h, "/alarms?alarm_group_id="+group.AlarmGroupID+"&severity=critical"); len(got) != 1 || got[0].AlarmID != second.AlarmID {
		t.Fatalf("alarm filters: %+v", got)
	}
	if got := listAlarmRecordsForTest(t, h, "/alarms?service_id="+serviceID+"&resource_id="+resourceID); len(got) != 1 || got[0].AlarmID != first.AlarmID {
		t.Fatalf("alarm service/resource filters: %+v", got)
	}

	if got := clearAlarmForTest(t, h, first.AlarmID); got.State != "cleared" || got.ClearedAt == nil {
		t.Fatalf("clear first: %+v", got)
	}
	clearAlarmForTest(t, h, first.AlarmID) // idempotent clear
	if group := getAlarmGroupForTest(t, h, group.AlarmGroupID); group.State != "active" || group.ResolvedAt != nil {
		t.Fatalf("group resolved too early: %+v", group)
	}
	clearAlarmForTest(t, h, second.AlarmID)
	if group := getAlarmGroupForTest(t, h, group.AlarmGroupID); group.State != "resolved" || group.ResolvedAt == nil {
		t.Fatalf("group did not resolve: %+v", group)
	}

	third := createAlarmForTest(t, h, alarmInput{Source: "sbc", ExternalEventID: "event-3",
		TenantID: testTenantA, CorrelationKey: "trunk-down", Severity: "minor", Message: "New incident"}, http.StatusCreated)
	if third.AlarmGroupID == first.AlarmGroupID {
		t.Fatal("alarm after group resolution reused the resolved group")
	}
	badReference := firstReq
	badReference.ExternalEventID = "bad-reference"
	badReference.ServiceID = "00000000-0000-4000-8000-000000000001"
	createAlarmForTest(t, h, badReference, http.StatusBadRequest)
}

func listAlarmRecordsForTest(t *testing.T, h http.Handler, path string) []alarmJSON {
	t.Helper()
	w := doJSON(t, h, "GET", path, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list alarms = %d: %s", w.Code, w.Body.String())
	}
	var alarms []alarmJSON
	if err := json.Unmarshal(w.Body.Bytes(), &alarms); err != nil {
		t.Fatal(err)
	}
	return alarms
}

func createPolicyForTest(t *testing.T, h http.Handler, name string, response, resolution int64) slaPolicyJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/sla-policies", "admin", fmt.Sprintf(
		`{"name":%q,"response_seconds":%d,"resolution_seconds":%d}`, name, response, resolution))
	if w.Code != http.StatusCreated {
		t.Fatalf("create SLA policy = %d: %s", w.Code, w.Body.String())
	}
	var policy slaPolicyJSON
	if err := json.Unmarshal(w.Body.Bytes(), &policy); err != nil {
		t.Fatal(err)
	}
	return policy
}

func createTicketForTest(t *testing.T, h http.Handler, groupID, policyID, title string, want int) troubleTicketJSON {
	t.Helper()
	body := fmt.Sprintf(`{"alarm_group_id":%q,"sla_policy_id":%q,"title":%q,"description":"Investigate","owner":"noc"}`,
		groupID, policyID, title)
	w := doJSON(t, h, "POST", "/trouble-tickets", "admin", body)
	if w.Code != want {
		t.Fatalf("create ticket = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return troubleTicketJSON{}
	}
	var ticket troubleTicketJSON
	if err := json.Unmarshal(w.Body.Bytes(), &ticket); err != nil {
		t.Fatal(err)
	}
	return ticket
}

func patchTicketForTest(t *testing.T, h http.Handler, id, body string, want int) troubleTicketJSON {
	t.Helper()
	w := doJSON(t, h, "PATCH", "/trouble-tickets/"+id, "admin", body)
	if w.Code != want {
		t.Fatalf("patch ticket = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusOK {
		return troubleTicketJSON{}
	}
	var ticket troubleTicketJSON
	if err := json.Unmarshal(w.Body.Bytes(), &ticket); err != nil {
		t.Fatal(err)
	}
	return ticket
}

func getTicketForTest(t *testing.T, h http.Handler, id string) troubleTicketJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/trouble-tickets/"+id, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get ticket = %d: %s", w.Code, w.Body.String())
	}
	var ticket troubleTicketJSON
	if err := json.Unmarshal(w.Body.Bytes(), &ticket); err != nil {
		t.Fatal(err)
	}
	return ticket
}

func ticketEventStatesForTest(t *testing.T, h http.Handler, id string) string {
	t.Helper()
	w := doJSON(t, h, "GET", "/trouble-tickets/"+id+"/events", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("ticket events = %d: %s", w.Code, w.Body.String())
	}
	var events []troubleTicketEventJSON
	if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	out := ""
	for i, event := range events {
		if i > 0 {
			out += ","
		}
		out += event.ToState
	}
	return out
}

func newAlarmGroupForTicket(t *testing.T, h http.Handler, eventID string) string {
	t.Helper()
	alarm := createAlarmForTest(t, h, alarmInput{Source: "assurance-test", ExternalEventID: eventID,
		TenantID: testTenantA, CorrelationKey: "ticket-" + eventID,
		Severity: "critical", Message: "Ticket alarm"}, http.StatusCreated)
	return alarm.AlarmGroupID
}

func TestTroubleTicketLifecycleAndSLA(t *testing.T) {
	h := newAssuranceHandler(t)
	groupID := newAlarmGroupForTicket(t, h, "ticket-lifecycle")
	policy := createPolicyForTest(t, h, "Business hours", 3600, 7200)
	if w := doJSON(t, h, "POST", "/sla-policies", "admin",
		`{"name":"Business hours","response_seconds":3600,"resolution_seconds":7200}`); w.Code != http.StatusConflict {
		t.Fatalf("duplicate policy = %d, want 409", w.Code)
	}
	if w := doJSON(t, h, "POST", "/sla-policies", "admin",
		`{"name":"Invalid","response_seconds":0,"resolution_seconds":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid policy = %d, want 400", w.Code)
	}

	ticket := createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Trunk outage", http.StatusCreated)
	if ticket.State != "new" || ticket.Severity != "critical" || ticket.SLAStatus != "on_track" ||
		!ticket.ResponseDueAt.After(ticket.CreatedAt) || !ticket.ResolutionDueAt.After(ticket.ResponseDueAt) {
		t.Fatalf("new ticket: %+v", ticket)
	}
	if got := createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Trunk outage", http.StatusOK); got.TroubleTicketID != ticket.TroubleTicketID {
		t.Fatalf("ticket replay: %+v", got)
	}
	createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Different title", http.StatusConflict)

	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"owner":"team-a"}`, http.StatusOK)
	if ticket.Owner != "team-a" {
		t.Fatalf("owner update: %+v", ticket)
	}
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"acknowledged"}`, http.StatusOK)
	if ticket.ResponseAt == nil {
		t.Fatalf("acknowledgement has no response_at: %+v", ticket)
	}
	responseAt := ticket.ResponseAt
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"in_progress"}`, http.StatusOK)
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"resolved"}`, http.StatusOK)
	if ticket.ResolvedAt == nil || ticket.SLAStatus != "met" {
		t.Fatalf("resolved ticket: %+v", ticket)
	}
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"in_progress"}`, http.StatusOK)
	if ticket.ResolvedAt != nil || ticket.ResponseAt == nil || !ticket.ResponseAt.Equal(*responseAt) {
		t.Fatalf("reopened ticket: %+v", ticket)
	}
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"resolved"}`, http.StatusOK)
	ticket = patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"closed"}`, http.StatusOK)
	if ticket.ClosedAt == nil || ticket.SLAStatus != "met" {
		t.Fatalf("closed ticket: %+v", ticket)
	}
	patchTicketForTest(t, h, ticket.TroubleTicketID, `{"owner":"nobody"}`, http.StatusConflict)
	if got := ticketEventStatesForTest(t, h, ticket.TroubleTicketID); got != "new,new,acknowledged,in_progress,resolved,in_progress,resolved,closed" {
		t.Fatalf("ticket events = %s", got)
	}
	if got := listTicketsForTest(t, h, "/trouble-tickets?state=closed&sla_status=met"); len(got) != 1 {
		t.Fatalf("ticket filters: %+v", got)
	}
}

func listTicketsForTest(t *testing.T, h http.Handler, path string) []troubleTicketJSON {
	t.Helper()
	w := doJSON(t, h, "GET", path, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list tickets = %d: %s", w.Code, w.Body.String())
	}
	var tickets []troubleTicketJSON
	if err := json.Unmarshal(w.Body.Bytes(), &tickets); err != nil {
		t.Fatal(err)
	}
	return tickets
}

func TestTroubleTicketSLABreaches(t *testing.T) {
	h := newAssuranceHandler(t)
	policy := createPolicyForTest(t, h, "Breach policy", 3600, 7200)
	groupID := newAlarmGroupForTicket(t, h, "resolution-breach")
	ticket := createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Late resolution", http.StatusCreated)
	if _, err := pool.Exec(context.Background(),
		`UPDATE trouble_tickets SET response_due_at = now() - interval '2 hours',
		 resolution_due_at = now() - interval '1 hour' WHERE trouble_ticket_id = $1::uuid`, ticket.TroubleTicketID); err != nil {
		t.Fatal(err)
	}
	breached := getTicketForTest(t, h, ticket.TroubleTicketID)
	if breached.SLAStatus != "resolution_breached" || !breached.ResponseBreached || !breached.ResolutionBreached {
		t.Fatalf("active breach: %+v", breached)
	}
	if got := listTicketsForTest(t, h, "/trouble-tickets?sla_status=resolution_breached"); len(got) != 1 {
		t.Fatalf("breach filter: %+v", got)
	}
	patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"acknowledged"}`, http.StatusOK)
	patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"in_progress"}`, http.StatusOK)
	resolved := patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"resolved"}`, http.StatusOK)
	if resolved.SLAStatus != "resolution_breached" || !resolved.ResolutionBreached {
		t.Fatalf("late resolution did not remain breached: %+v", resolved)
	}

	secondGroup := newAlarmGroupForTicket(t, h, "response-breach")
	second := createTicketForTest(t, h, secondGroup, policy.SLAPolicyID, "Late response", http.StatusCreated)
	if _, err := pool.Exec(context.Background(),
		`UPDATE trouble_tickets SET response_due_at = now() - interval '1 hour'
		 WHERE trouble_ticket_id = $1::uuid`, second.TroubleTicketID); err != nil {
		t.Fatal(err)
	}
	responseBreach := getTicketForTest(t, h, second.TroubleTicketID)
	if responseBreach.SLAStatus != "response_breached" || !responseBreach.ResponseBreached || responseBreach.ResolutionBreached {
		t.Fatalf("response breach: %+v", responseBreach)
	}
	patchTicketForTest(t, h, second.TroubleTicketID, `{"state":"in_progress"}`, http.StatusOK)
	resolved = patchTicketForTest(t, h, second.TroubleTicketID, `{"state":"resolved"}`, http.StatusOK)
	if resolved.SLAStatus != "response_breached" || resolved.ResolutionBreached {
		t.Fatalf("late response after resolution: %+v", resolved)
	}
}
