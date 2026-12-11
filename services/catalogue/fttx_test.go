package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
)

func newFTTXHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE fttx_access_events, fttx_access_lines CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func TestFTTXAccessLifecycle(t *testing.T) {
	h := newFTTXHandler(t)
	const tenant = "00000000-0000-4000-8000-000000000001"
	body := fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve",
		"circuit_id":"OS-12345","street_address":"1 Main Street","ont_serial":"ONT-1"}`, tenant)

	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "", "k0", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "reseller", "k0", body); w.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "", body); w.Code != http.StatusBadRequest {
		t.Fatalf("missing idempotency key %d, want 400", w.Code)
	}

	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", w.Code, w.Body)
	}
	var created fttxAccessJSON
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.AccessID == "" || created.AccessStatus != "available" || created.FTTXType != "ftth" {
		t.Fatalf("created = %+v", created)
	}

	// Identical replay returns the same line, a changed payload conflicts.
	w = doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replay %d: %s", w.Code, w.Body)
	}
	var replayed fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &replayed)
	if replayed.AccessID != created.AccessID {
		t.Fatalf("replay id %s, want %s", replayed.AccessID, created.AccessID)
	}
	changed := fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve",
		"circuit_id":"OS-12345","street_address":"2 Main Street","ont_serial":"ONT-1"}`, tenant)
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", changed); w.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", w.Code)
	}

	// Type-specific elements and enumerations are enforced.
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-bad-type",
		fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"fttx","fno_code":"x","circuit_id":"c","street_address":"s"}`, tenant)); w.Code != http.StatusBadRequest {
		t.Fatalf("bad type %d, want 400", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-no-cabinet",
		fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"fttc","fno_code":"x","circuit_id":"c2","street_address":"s"}`, tenant)); w.Code != http.StatusBadRequest {
		t.Fatalf("fttc without cabinet %d, want 400", w.Code)
	}

	if w := doJSONKey(t, h, "GET", "/fttx-accesses?fttx_type=ftth&tenant_id="+tenant, "admin", "", ""); w.Code != http.StatusOK {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	} else {
		var rows []fttxAccessJSON
		_ = json.Unmarshal(w.Body.Bytes(), &rows)
		if len(rows) != 1 || rows[0].AccessID != created.AccessID {
			t.Fatalf("list = %+v", rows)
		}
	}

	// available -> active is illegal; the forward path is provisioning then active.
	if w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
		`{"access_status":"active"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("skip transition %d, want 400", w.Code)
	}
	for _, step := range []struct{ status, reason string }{
		{"provisioning", "fno accepted"}, {"active", "fno activated"},
	} {
		w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
			fmt.Sprintf(`{"access_status":%q,"reason":%q}`, step.status, step.reason))
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", step.status, w.Code, w.Body)
		}
	}

	w = doJSONKey(t, h, "GET", "/fttx-accesses/"+created.AccessID+"/events", "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("events %d: %s", w.Code, w.Body)
	}
	var events []fttxEventJSON
	_ = json.Unmarshal(w.Body.Bytes(), &events)
	if len(events) != 3 { // created + two transitions
		t.Fatalf("events = %d, want 3: %+v", len(events), events)
	}
	if events[2].ToStatus != "active" || events[2].Reason != "fno activated" {
		t.Fatalf("last event = %+v", events[2])
	}

	if w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
		`{"access_status":"available"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("active -> available %d, want 400", w.Code)
	}
	if w := doJSONKey(t, h, "GET", "/fttx-accesses/00000000-0000-4000-8000-0000000000ff", "admin", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing %d, want 404", w.Code)
	}
}

func TestFTTXRates(t *testing.T) {
	h := newFTTXHandler(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE fttx_rate_cards`); err != nil {
		t.Fatal(err)
	}
	body := `{"fttx_type":"ftth","speed_profile":"100/100","monthly_rental_minor":50000,
		"data_cap_bytes":0,"fup_throttle_kbps":2048,"installation_minor":15000,
		"activation_minor":5000,"wholesale_rate_minor":"2.5","retail_rate_minor":"5"}`
	if w := doJSON(t, h, "POST", "/fttx-rates", "reseller", body); w.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", w.Code)
	}
	if w := doJSON(t, h, "POST", "/fttx-rates", "admin", body); w.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "GET", "/fttx-rates?fttx_type=ftth&active=true", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	} else if !strings.Contains(w.Body.String(), `"speed_profile":"100/100"`) {
		t.Fatalf("list body = %s", w.Body)
	}
	if w := doJSON(t, h, "POST", "/fttx-rates", "admin", `{"fttx_type":"fttx"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad type %d, want 400", w.Code)
	}
}

func TestFTTXCMDBTopology(t *testing.T) {
	h := newFTTXHandler(t)
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE ci_relationships, configuration_items CASCADE`); err != nil {
		t.Fatal(err)
	}
	const tenant = "00000000-0000-4000-8000-000000000001"
	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "cmdb-1", fmt.Sprintf(
		`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve","circuit_id":"OS-CMDB-1","street_address":"1 Main Street"}`, tenant))
	if w.Code != http.StatusCreated {
		t.Fatalf("create access %d: %s", w.Code, w.Body)
	}
	var access fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &access)

	w = doJSON(t, h, "POST", "/configuration-items", "admin", fmt.Sprintf(
		`{"tenant_id":%q,"name":"FTTN node 1","ci_type":"network"}`, tenant))
	if w.Code != http.StatusCreated {
		t.Fatalf("create parent ci %d: %s", w.Code, w.Body)
	}
	var parent struct {
		CIID string `json:"ci_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &parent)

	w = doJSON(t, h, "POST", "/fttx-accesses/"+access.AccessID+"/configuration-item", "admin",
		fmt.Sprintf(`{"parent_ci_id":%q,"ci_type":"network"}`, parent.CIID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create fttx ci %d: %s", w.Code, w.Body)
	}
	var created fttxCIResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.CIID == "" || created.RelationshipID == "" {
		t.Fatalf("ci response = %+v", created)
	}
	// A replay returns the same CI instead of a duplicate.
	w = doJSON(t, h, "POST", "/fttx-accesses/"+access.AccessID+"/configuration-item", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("replay %d: %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "GET", "/fttx-topology?tenant_id="+tenant, "admin", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), created.CIID) || !strings.Contains(w.Body.String(), parent.CIID) {
		t.Fatalf("topology %d: %s", w.Code, w.Body)
	}
	// The parent's impact includes the FTTx access item it hosts.
	if w := doJSON(t, h, "GET", "/configuration-items/"+parent.CIID+"/impact", "admin", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), created.CIID) {
		t.Fatalf("impact %d: %s", w.Code, w.Body)
	}
}

func TestFTTXServiceLifecycleDispatchesFNO(t *testing.T) {
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}
	h := NewHTTPHandler(pool, fakeIdentity(t).URL, WithMNOGateway(dispatcher))
	offeringID, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"FTTx service","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	serviceID := recordString(service, "service_id")
	if _, err := pool.Exec(context.Background(),
		`UPDATE services SET fttx_type='ftth', fno_code='openserve' WHERE service_id=$1::uuid`, serviceID); err != nil {
		t.Fatal(err)
	}
	activateInventory(t, h, "/services/"+serviceID)
	patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"suspended"}`, http.StatusOK)
	activateInventory(t, h, "/services/"+serviceID)
	patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"terminated"}`, http.StatusOK)

	got := []string{}
	for _, c := range dispatcher.fnoSnapshot() {
		got = append(got, c.GetOperation())
	}
	want := "provision_service,suspend_service,resume_service,cease_service"
	if strings.Join(got, ",") != want {
		t.Fatalf("fno calls = %v, want %s", got, want)
	}

	// A gateway failure rolls the lifecycle change back (fail closed).
	second := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"FTTx fail closed","tenant_id":%q,"service_specification_id":%q}`, testTenantA, serviceSpecID))
	secondID := recordString(second, "service_id")
	if _, err := pool.Exec(context.Background(),
		`UPDATE services SET fttx_type='fttp', fno_code='openserve' WHERE service_id=$1::uuid`, secondID); err != nil {
		t.Fatal(err)
	}
	activateInventory(t, h, "/services/"+secondID)
	dispatcher.err = errors.New("fno down")
	patchInventoryRecord(t, h, "/services/"+secondID, `{"state":"suspended"}`, http.StatusBadGateway)
	var state string
	if err := pool.QueryRow(context.Background(),
		`SELECT state FROM services WHERE service_id = $1::uuid`, secondID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "active" {
		t.Fatalf("state after failed dispatch = %s, want active", state)
	}
}

func TestFTTXAssurance(t *testing.T) {
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE trouble_ticket_events, trouble_tickets, sla_policies, alarm_groups, alarms,
		 service_resources, services, resources, product_offerings, resource_specifications,
		 service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	h := NewHTTPHandler(pool, fakeIdentity(t).URL)
	offeringID, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"FTTH assured","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	serviceID := recordString(service, "service_id")

	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "assure-1", fmt.Sprintf(
		`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve","circuit_id":"OS-ASSURED-1",
		  "street_address":"1 Main Street","service_id":%q}`, testTenantA, serviceID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create access %d: %s", w.Code, w.Body)
	}
	var access fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &access)

	w = doJSON(t, h, "POST", "/alarms", "admin", fmt.Sprintf(
		`{"source":"olt","external_event_id":"evt-assure-1","tenant_id":%q,"correlation_key":"ftth-1",
		  "severity":"critical","message":"loss of signal","service_id":%q}`, testTenantA, serviceID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create alarm %d: %s", w.Code, w.Body)
	}
	var alarm alarmJSON
	_ = json.Unmarshal(w.Body.Bytes(), &alarm)

	w = doJSON(t, h, "POST", "/sla-policies", "admin",
		`{"name":"FTTx gold","response_seconds":3600,"resolution_seconds":7200}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create policy %d: %s", w.Code, w.Body)
	}
	var policy struct {
		SLAPolicyID string `json:"sla_policy_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &policy)

	w = doJSON(t, h, "POST", "/trouble-tickets", "admin", fmt.Sprintf(
		`{"alarm_group_id":%q,"sla_policy_id":%q,"title":"FTTH LOS","description":"loss of signal"}`,
		alarm.AlarmGroupID, policy.SLAPolicyID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create ticket %d: %s", w.Code, w.Body)
	}

	w = doJSON(t, h, "GET", "/fttx-accesses/"+access.AccessID+"/assurance", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("assurance %d: %s", w.Code, w.Body)
	}
	var assurance fttxAssuranceJSON
	if err := json.Unmarshal(w.Body.Bytes(), &assurance); err != nil {
		t.Fatal(err)
	}
	if len(assurance.Alarms) != 1 || len(assurance.Tickets) != 1 ||
		assurance.AlarmGroupIDs[0] != alarm.AlarmGroupID {
		t.Fatalf("assurance = %+v", assurance)
	}
	if assurance.ResponseBreached || assurance.ResolutionBreached {
		t.Fatalf("unexpected breach: %+v", assurance)
	}

	// A ceased access line with no service still answers an empty view.
	if _, err := pool.Exec(context.Background(),
		`UPDATE fttx_access_lines SET service_id = NULL WHERE access_id = $1::uuid`, access.AccessID); err != nil {
		t.Fatal(err)
	}
	w = doJSON(t, h, "GET", "/fttx-accesses/"+access.AccessID+"/assurance", "admin", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sla_status":"none"`) {
		t.Fatalf("unlinked assurance %d: %s", w.Code, w.Body)
	}
}

func TestListFTTXBillables(t *testing.T) {
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE fttx_access_events, fttx_access_lines, fttx_rate_cards,
		 service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	h := NewHTTPHandler(pool, fakeIdentity(t).URL)
	offeringID, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"FTTH billed","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	serviceID := recordString(service, "service_id")
	activateInventory(t, h, "/services/"+serviceID)

	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "billable-1", fmt.Sprintf(
		`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve","circuit_id":"OS-BILL-1",
		  "street_address":"1 Main Street","service_id":%q}`, testTenantA, serviceID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create access %d: %s", w.Code, w.Body)
	}
	var access fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &access)
	for _, step := range []string{"provisioning", "active"} {
		w = doJSON(t, h, "PATCH", "/fttx-accesses/"+access.AccessID, "admin",
			fmt.Sprintf(`{"access_status":%q}`, step))
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s %d: %s", step, w.Code, w.Body)
		}
	}
	if w := doJSON(t, h, "POST", "/fttx-rates", "admin",
		`{"fttx_type":"ftth","speed_profile":"100/100","monthly_rental_minor":12345,
		  "wholesale_rate_minor":"1","retail_rate_minor":"2"}`); w.Code != http.StatusCreated {
		t.Fatalf("create rate %d: %s", w.Code, w.Body)
	}

	resp, err := NewServer(pool).ListFTTXBillables(context.Background(),
		&cataloguepb.ListFTTXBillablesRequest{Period: "2026-12"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetBillables()) != 1 {
		t.Fatalf("billables = %+v", resp.GetBillables())
	}
	got := resp.GetBillables()[0]
	if got.GetAccountId() != "acc-a" || got.GetMonthlyRentalMinor() != 12345 ||
		got.GetSpeedProfile() != "100/100" || got.GetPeriod() != "2026-12" {
		t.Fatalf("billable = %+v", got)
	}
	if _, err := NewServer(pool).ListFTTXBillables(context.Background(),
		&cataloguepb.ListFTTXBillablesRequest{Period: "2026-13"}); err == nil {
		t.Fatal("invalid period must fail")
	}
}
