package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"
)

const (
	testTMFTroubleTicketPath = "/tmf-api/troubleTicket/v5/troubleTicket"
	testTMFEventPath         = "/tmf-api/event/v4/event"
)

type tmfTicketTestEntity struct {
	ID           string `json:"id"`
	Role         string `json:"role"`
	Type         string `json:"@type"`
	ReferredType string `json:"@referredType"`
}

type tmfTicketTestParty struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Type string `json:"@type"`
}

type tmfTicketTestTicket struct {
	ID                     string                `json:"id"`
	Href                   string                `json:"href"`
	Name                   string                `json:"name"`
	Description            string                `json:"description"`
	Severity               string                `json:"severity"`
	Status                 string                `json:"status"`
	RelatedEntity          []tmfTicketTestEntity `json:"relatedEntity"`
	RelatedParty           []tmfTicketTestParty  `json:"relatedParty"`
	ResponseDueDate        time.Time             `json:"responseDueDate"`
	ExpectedResolutionDate time.Time             `json:"expectedResolutionDate"`
	ResponseDate           *time.Time            `json:"responseDate"`
	ResolutionDate         *time.Time            `json:"resolutionDate"`
	CloseDate              *time.Time            `json:"closeDate"`
	SLAStatus              string                `json:"slaStatus"`
	ResponseBreached       bool                  `json:"responseBreached"`
	ResolutionBreached     bool                  `json:"resolutionBreached"`
	CreationDate           time.Time             `json:"creationDate"`
	LastUpdate             time.Time             `json:"lastUpdate"`
	Type                   string                `json:"@type"`
}

type tmfTicketTestEventDetail struct {
	TroubleTicket tmfOrderTestRef `json:"troubleTicket"`
	FromStatus    string          `json:"fromStatus"`
	ToStatus      string          `json:"toStatus"`
	Reason        string          `json:"reason"`
}

type tmfTicketTestEvent struct {
	ID          string                   `json:"id"`
	Href        string                   `json:"href"`
	EventTime   time.Time                `json:"eventTime"`
	EventType   string                   `json:"eventType"`
	Title       string                   `json:"title"`
	Description string                   `json:"description"`
	Event       tmfTicketTestEventDetail `json:"event"`
	Type        string                   `json:"@type"`
}

func tmfTroubleTicketBody(t *testing.T, groupID, policyID, name, owner string) string {
	t.Helper()
	parties := []map[string]string{}
	if owner != "" {
		parties = append(parties, map[string]string{"id": owner, "role": "owner"})
	}
	body, err := json.Marshal(map[string]any{
		"name":        name,
		"description": "Investigate",
		"relatedEntity": []map[string]string{
			{"id": groupID, "role": "alarmGroup"},
			{"id": policyID, "role": "slaPolicy"},
		},
		"relatedParty": parties,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func createTMFTroubleTicketForTest(t *testing.T, h http.Handler, key, body string, want int) tmfTicketTestTicket {
	t.Helper()
	w := doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", key, body)
	if w.Code != want {
		t.Fatalf("create TMF trouble ticket = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return tmfTicketTestTicket{}
	}
	var ticket tmfTicketTestTicket
	decodeTMF(t, w, &ticket)
	return ticket
}

func getTMFTroubleTicketForTest(t *testing.T, h http.Handler, id string) tmfTicketTestTicket {
	t.Helper()
	w := doTMF(t, h, "GET", testTMFTroubleTicketPath+"/"+id, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get TMF trouble ticket = %d: %s", w.Code, w.Body.String())
	}
	var ticket tmfTicketTestTicket
	decodeTMF(t, w, &ticket)
	return ticket
}

func patchTMFTroubleTicketForTest(t *testing.T, h http.Handler, id, body string, want int) tmfTicketTestTicket {
	t.Helper()
	w := doTMF(t, h, "PATCH", testTMFTroubleTicketPath+"/"+id, "admin", "", body)
	if w.Code != want {
		t.Fatalf("patch TMF trouble ticket = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusOK {
		return tmfTicketTestTicket{}
	}
	var ticket tmfTicketTestTicket
	decodeTMF(t, w, &ticket)
	return ticket
}

func TestTMFTroubleTicketCreateReplayAndRead(t *testing.T) {
	h := newAssuranceHandler(t)
	groupID := newAlarmGroupForTicket(t, h, "tmf-ticket-create")
	policy := createPolicyForTest(t, h, "TMF create policy", 3600, 7200)
	body := tmfTroubleTicketBody(t, groupID, policy.SLAPolicyID, "Trunk outage", "noc")

	created := createTMFTroubleTicketForTest(t, h, "tmf-ticket-key-1", body, http.StatusCreated)
	if created.ID == "" || created.Href != testTMFTroubleTicketPath+"/"+created.ID ||
		created.Name != "Trunk outage" || created.Description != "Investigate" ||
		created.Severity != "critical" || created.Status != "new" || created.Type != "TroubleTicket" ||
		created.CreationDate.IsZero() || created.LastUpdate.IsZero() || created.SLAStatus != "on_track" ||
		created.ResponseDueDate.IsZero() || created.ExpectedResolutionDate.IsZero() ||
		created.ResponseDate != nil || created.ResolutionDate != nil || created.CloseDate != nil {
		t.Fatalf("created ticket = %+v", created)
	}
	if len(created.RelatedEntity) != 2 {
		t.Fatalf("relatedEntity = %+v", created.RelatedEntity)
	}
	entities := map[string]tmfTicketTestEntity{}
	for _, entity := range created.RelatedEntity {
		entities[entity.Role] = entity
		if entity.Type != "RelatedEntity" {
			t.Fatalf("entity type = %+v", entity)
		}
	}
	if entities["alarmGroup"].ID != groupID || entities["alarmGroup"].ReferredType != "AlarmGroup" ||
		entities["slaPolicy"].ID != policy.SLAPolicyID || entities["slaPolicy"].ReferredType != "SLAPolicy" {
		t.Fatalf("relatedEntity = %+v", created.RelatedEntity)
	}
	if len(created.RelatedParty) != 2 || created.RelatedParty[0].ID != testTenantA ||
		created.RelatedParty[0].Role != "tenant" || created.RelatedParty[1].ID != "noc" ||
		created.RelatedParty[1].Role != "owner" || created.RelatedParty[1].Type != "RelatedParty" {
		t.Fatalf("relatedParty = %+v", created.RelatedParty)
	}

	replayed := createTMFTroubleTicketForTest(t, h, "tmf-ticket-key-1", body, http.StatusOK)
	if replayed.ID != created.ID {
		t.Fatalf("replay = %+v, want id %s", replayed, created.ID)
	}
	changed := tmfTroubleTicketBody(t, groupID, policy.SLAPolicyID, "Changed title", "noc")
	createTMFTroubleTicketForTest(t, h, "tmf-ticket-key-1", changed, http.StatusConflict)
	createTMFTroubleTicketForTest(t, h, "tmf-ticket-other-key", body, http.StatusConflict)

	// Keys are scoped by alarm group, so another group may reuse the key.
	secondGroup := newAlarmGroupForTicket(t, h, "tmf-ticket-create-second")
	second := createTMFTroubleTicketForTest(t, h, "tmf-ticket-key-1",
		tmfTroubleTicketBody(t, secondGroup, policy.SLAPolicyID, "Second outage", "noc"), http.StatusCreated)
	if second.ID == created.ID {
		t.Fatalf("second group replayed first ticket = %+v", second)
	}

	legacy := getTicketForTest(t, h, created.ID)
	if legacy.TroubleTicketID != created.ID || legacy.Title != created.Name || legacy.Owner != "noc" {
		t.Fatalf("legacy view = %+v", legacy)
	}
}

func TestTMFTroubleTicketConcurrentReplay(t *testing.T) {
	h := newAssuranceHandler(t)
	groupID := newAlarmGroupForTicket(t, h, "tmf-ticket-race")
	policy := createPolicyForTest(t, h, "TMF race policy", 3600, 7200)
	body := tmfTroubleTicketBody(t, groupID, policy.SLAPolicyID, "Concurrent ticket", "noc")

	const workers = 4
	codes := make([]int, workers)
	ids := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "tmf-ticket-race-key", body)
			codes[i] = w.Code
			if w.Code == http.StatusCreated || w.Code == http.StatusOK {
				var ticket tmfTicketTestTicket
				_ = json.Unmarshal(w.Body.Bytes(), &ticket)
				ids[i] = ticket.ID
			}
		}(i)
	}
	wg.Wait()

	created := 0
	for i, code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("worker %d = %d, want 200 or 201", i, code)
		}
		if ids[i] != ids[0] {
			t.Fatalf("worker %d id = %q, want %q", i, ids[i], ids[0])
		}
	}
	if created != 1 {
		t.Fatalf("created = %d, want exactly 1", created)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM trouble_tickets`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("tickets = %d, want 1", count)
	}
}

func TestTMFTroubleTicketValidationAndLegacyReplay(t *testing.T) {
	h := newAssuranceHandler(t)
	groupID := newAlarmGroupForTicket(t, h, "tmf-ticket-validation")
	policy := createPolicyForTest(t, h, "TMF validation policy", 3600, 7200)
	validBody := tmfTroubleTicketBody(t, groupID, policy.SLAPolicyID, "Valid ticket", "noc")

	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFEventPath, "reseller", "", ""), http.StatusForbidden)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "", validBody), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "missing-entities",
		`{"name":"Missing entities"}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "bad-entity-role",
		`{"name":"Bad entity","relatedEntity":[{"id":"`+groupID+`","role":"service"},{"id":"`+policy.SLAPolicyID+`","role":"slaPolicy"}]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "missing-group",
		tmfTroubleTicketBody(t, "00000000-0000-4000-8000-0000000000ff", policy.SLAPolicyID, "Missing group", "noc")), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "bad-status",
		`{"name":"Bad status","status":"acknowledged","relatedEntity":[{"id":"`+groupID+`","role":"alarmGroup"},{"id":"`+policy.SLAPolicyID+`","role":"slaPolicy"}]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFTroubleTicketPath, "admin", "tenant-supplied",
		`{"name":"Tenant supplied","relatedEntity":[{"id":"`+groupID+`","role":"alarmGroup"},{"id":"`+policy.SLAPolicyID+`","role":"slaPolicy"}],"relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}]}`), http.StatusBadRequest)

	// Legacy creation has no key column; an identical TMF request can still
	// replay it through the existing alarm-group constraint and request hash.
	legacy := createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Valid ticket", http.StatusCreated)
	replayed := createTMFTroubleTicketForTest(t, h, "legacy-tmf-replay", validBody, http.StatusOK)
	if replayed.ID != legacy.TroubleTicketID {
		t.Fatalf("legacy replay = %+v, want %s", replayed, legacy.TroubleTicketID)
	}

	clearOwner := patchTMFTroubleTicketForTest(t, h, legacy.TroubleTicketID,
		`{"relatedParty":[]}`, http.StatusOK)
	if len(clearOwner.RelatedParty) != 1 || clearOwner.RelatedParty[0].Role != "tenant" {
		t.Fatalf("cleared owner = %+v", clearOwner.RelatedParty)
	}
}

func TestTMFTroubleTicketLifecycleAndEvents(t *testing.T) {
	h := newAssuranceHandler(t)
	groupID := newAlarmGroupForTicket(t, h, "tmf-ticket-lifecycle")
	policy := createPolicyForTest(t, h, "TMF lifecycle policy", 3600, 7200)
	created := createTMFTroubleTicketForTest(t, h, "tmf-ticket-lifecycle-key",
		tmfTroubleTicketBody(t, groupID, policy.SLAPolicyID, "Lifecycle", "noc"), http.StatusCreated)

	updated := patchTMFTroubleTicketForTest(t, h, created.ID,
		`{"relatedParty":[{"id":"team-a","role":"owner"}]}`, http.StatusOK)
	if len(updated.RelatedParty) != 2 || updated.RelatedParty[1].ID != "team-a" {
		t.Fatalf("owner update = %+v", updated.RelatedParty)
	}
	updated = patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"acknowledged"}`, http.StatusOK)
	if updated.Status != "acknowledged" || updated.ResponseDate == nil {
		t.Fatalf("acknowledged = %+v", updated)
	}
	responseDate := updated.ResponseDate
	updated = patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"inProgress"}`, http.StatusOK)
	if updated.Status != "inProgress" {
		t.Fatalf("inProgress = %+v", updated)
	}
	updated = patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"resolved"}`, http.StatusOK)
	if updated.ResolutionDate == nil || updated.SLAStatus != "met" {
		t.Fatalf("resolved = %+v", updated)
	}
	updated = patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"inProgress"}`, http.StatusOK)
	if updated.ResolutionDate != nil || updated.ResponseDate == nil || !updated.ResponseDate.Equal(*responseDate) {
		t.Fatalf("reopened = %+v", updated)
	}
	patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"resolved"}`, http.StatusOK)
	updated = patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"closed"}`, http.StatusOK)
	if updated.CloseDate == nil || updated.SLAStatus != "met" {
		t.Fatalf("closed = %+v", updated)
	}
	patchTMFTroubleTicketForTest(t, h, created.ID, `{"status":"acknowledged"}`, http.StatusConflict)
	patchTMFTroubleTicketForTest(t, h, created.ID, `{"name":"not mutable"}`, http.StatusBadRequest)

	w := doTMF(t, h, "GET", testTMFEventPath+"?troubleTicketId="+created.ID, "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "8" {
		t.Fatalf("events = %d total %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var events []tmfTicketTestEvent
	decodeTMF(t, w, &events)
	if len(events) != 8 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].EventType != "TroubleTicketCreated" || events[0].Event.ToStatus != "new" ||
		events[0].Event.FromStatus != "" || events[0].Event.TroubleTicket.ID != created.ID ||
		events[0].Event.TroubleTicket.Href != created.Href || events[0].Type != "TroubleTicketEvent" ||
		events[0].Href != testTMFEventPath+"/"+events[0].ID || events[0].EventTime.IsZero() {
		t.Fatalf("created event = %+v", events[0])
	}
	if events[1].EventType != "TroubleTicketOwnerUpdated" || events[1].Event.Reason != "owner updated" ||
		events[1].Description != "owner updated" {
		t.Fatalf("owner event = %+v", events[1])
	}
	for i, event := range events[2:] {
		if event.EventType != "TroubleTicketStateChanged" {
			t.Fatalf("event %d = %+v", i+2, event)
		}
	}
	if events[2].Event.FromStatus != "new" || events[2].Event.ToStatus != "acknowledged" ||
		events[7].Event.ToStatus != "closed" {
		t.Fatalf("state events = %+v", events)
	}

	w = doTMF(t, h, "GET", testTMFEventPath+"?eventType=TroubleTicketOwnerUpdated&troubleTicketId="+created.ID, "admin", "", "")
	if w.Header().Get("X-Total-Count") != "1" {
		t.Fatalf("owner event total = %q, want 1", w.Header().Get("X-Total-Count"))
	}
	decodeTMF(t, w, &events)
	if len(events) != 1 || events[0].EventType != "TroubleTicketOwnerUpdated" {
		t.Fatalf("filtered events = %+v", events)
	}
	w = doTMF(t, h, "GET", testTMFEventPath+"/"+events[0].ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get event = %d: %s", w.Code, w.Body.String())
	}
	var event tmfTicketTestEvent
	decodeTMF(t, w, &event)
	if event.ID != events[0].ID || event.EventType != "TroubleTicketOwnerUpdated" {
		t.Fatalf("event = %+v", event)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFEventPath+"/bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFEventPath+"/999999999", "admin", "", ""), http.StatusNotFound)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFEventPath+"?eventType=Unknown", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFEventPath+"?troubleTicketId=bad", "admin", "", ""), http.StatusBadRequest)

	// The legacy append-only event sequence is unchanged.
	if got := ticketEventStatesForTest(t, h, created.ID); got != "new,new,acknowledged,in_progress,resolved,in_progress,resolved,closed" {
		t.Fatalf("legacy events = %s", got)
	}
}

func TestTMFTroubleTicketListFiltersAndSLA(t *testing.T) {
	h := newAssuranceHandler(t)
	policy := createPolicyForTest(t, h, "TMF list policy", 3600, 7200)
	firstGroup := newAlarmGroupForTicket(t, h, "tmf-list-first")
	secondGroup := newAlarmGroupForTicket(t, h, "tmf-list-second")
	thirdAlarm := createAlarmForTest(t, h, alarmInput{Source: "assurance-test", ExternalEventID: "tmf-list-third",
		TenantID: testTenantB, CorrelationKey: "tmf-list-third", Severity: "minor", Message: "Minor alarm"}, http.StatusCreated)
	first := createTMFTroubleTicketForTest(t, h, "list-ticket-1",
		tmfTroubleTicketBody(t, firstGroup, policy.SLAPolicyID, "First", "noc-a"), http.StatusCreated)
	second := createTMFTroubleTicketForTest(t, h, "list-ticket-2",
		tmfTroubleTicketBody(t, secondGroup, policy.SLAPolicyID, "Second", "noc-b"), http.StatusCreated)
	third := createTMFTroubleTicketForTest(t, h, "list-ticket-3",
		tmfTroubleTicketBody(t, thirdAlarm.AlarmGroupID, policy.SLAPolicyID, "Third", "noc-a"), http.StatusCreated)
	patchTMFTroubleTicketForTest(t, h, second.ID, `{"status":"acknowledged"}`, http.StatusOK)

	w := doTMF(t, h, "GET", testTMFTroubleTicketPath+"?limit=1&offset=1", "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "3" {
		t.Fatalf("ticket page = %d total %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var page []tmfTicketTestTicket
	decodeTMF(t, w, &page)
	if len(page) != 1 || page[0].ID != second.ID {
		t.Fatalf("ticket page = %+v", page)
	}
	w = doTMF(t, h, "GET", testTMFTroubleTicketPath+"?status=acknowledged&ownerId=noc-b&severity=critical&tenantId="+
		testTenantA+"&alarmGroupId="+secondGroup+"&slaPolicyId="+policy.SLAPolicyID, "admin", "", "")
	decodeTMF(t, w, &page)
	if len(page) != 1 || page[0].ID != second.ID {
		t.Fatalf("filtered tickets = %+v", page)
	}
	w = doTMF(t, h, "GET", testTMFTroubleTicketPath+"?severity=minor&tenantId="+testTenantB, "admin", "", "")
	decodeTMF(t, w, &page)
	if len(page) != 1 || page[0].ID != third.ID {
		t.Fatalf("minor tickets = %+v", page)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"?status=in_progress", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"?severity=unknown", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"?tenantId=bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"?limit=0", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"/bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFTroubleTicketPath+"/00000000-0000-4000-8000-0000000000ff", "admin", "", ""), http.StatusNotFound)

	if _, err := pool.Exec(context.Background(),
		`UPDATE trouble_tickets SET response_due_at = now() - interval '2 hours',
		 resolution_due_at = now() - interval '1 hour' WHERE trouble_ticket_id = $1::uuid`, first.ID); err != nil {
		t.Fatal(err)
	}
	breached := getTMFTroubleTicketForTest(t, h, first.ID)
	if breached.SLAStatus != "resolution_breached" || !breached.ResponseBreached || !breached.ResolutionBreached {
		t.Fatalf("breached ticket = %+v", breached)
	}
}
