package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// newITILHandler resets the catalogue contexts touched by the ITIL slice so a
// test starts from an empty CMDB, incident and problem ledger.
func newITILHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE problem_events, problem_incidents, problems,
		 incident_events, incident_cis, incidents,
		 ci_relationships, configuration_items,
		 trouble_ticket_events, trouble_tickets, sla_policies, alarms, alarm_groups,
		 order_events, service_order_resources, service_orders, customer_orders,
		 service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications,
		 change_events CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func createCIForTest(t *testing.T, h http.Handler, body string, want int) configurationItemJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/configuration-items", "admin", body)
	if w.Code != want {
		t.Fatalf("create configuration item = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated {
		return configurationItemJSON{}
	}
	var item configurationItemJSON
	if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func createRelationshipForTest(t *testing.T, h http.Handler, body string, want int) ciRelationshipJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/ci-relationships", "admin", body)
	if w.Code != want {
		t.Fatalf("create relationship = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated {
		return ciRelationshipJSON{}
	}
	var relationship ciRelationshipJSON
	if err := json.Unmarshal(w.Body.Bytes(), &relationship); err != nil {
		t.Fatal(err)
	}
	return relationship
}

func TestConfigurationItemCRUDAndTenantScope(t *testing.T) {
	h := newITILHandler(t)
	offeringID, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	serviceA := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Voice platform","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	serviceB := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Other platform","tenant_id":%q,"account_id":"acc-b","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantB, serviceSpecID, offeringID))
	serviceAID, serviceBID := recordString(serviceA, "service_id"), recordString(serviceB, "service_id")

	if w := doJSON(t, h, "GET", "/configuration-items", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", w.Code)
	}
	if w := doJSON(t, h, "GET", "/configuration-items", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", w.Code)
	}
	if got := createCIForTest(t, h, `{"tenant_id":"`+testTenantA+`","name":"bad","ci_type":"spaceship"}`, http.StatusBadRequest); got.CIID != "" {
		t.Fatal("invalid ci_type accepted")
	}
	if got := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"mixed","ci_type":"service","service_id":%q,"resource_id":"00000000-0000-4000-8000-000000000001"}`,
		testTenantA, serviceAID), http.StatusBadRequest); got.CIID != "" {
		t.Fatal("service and resource link accepted")
	}
	if got := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"cross-tenant","ci_type":"service","service_id":%q}`,
		testTenantA, serviceBID), http.StatusBadRequest); got.CIID != "" {
		t.Fatal("cross-tenant service link accepted")
	}
	if got := createCIForTest(t, h, `{"tenant_id":"`+testTenantA+`","name":"attributes","ci_type":"other","attributes":[1]}`, http.StatusBadRequest); got.CIID != "" {
		t.Fatal("non-object attributes accepted")
	}

	platform := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Voice platform","description":"SIP core","ci_type":"service","service_id":%q,"attributes":{"region":"eu"}}`,
		testTenantA, serviceAID), http.StatusCreated)
	if platform.Status != "active" || platform.ServiceID == nil || *platform.ServiceID != serviceAID ||
		string(platform.Attributes) != `{"region":"eu"}` {
		t.Fatalf("created item: %+v", platform)
	}
	createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Voice platform","ci_type":"other"}`, testTenantA), http.StatusConflict)

	createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"SBC cluster","ci_type":"hardware"}`, testTenantA), http.StatusCreated)
	createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Other SBC","ci_type":"hardware"}`, testTenantB), http.StatusCreated)

	if w := doJSON(t, h, "GET", "/configuration-items?tenant_id="+testTenantA, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list by tenant = %d: %s", w.Code, w.Body.String())
	} else {
		var items []configurationItemJSON
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 2 {
			t.Fatalf("tenant A items = %v, %v", items, err)
		}
	}
	if w := doJSON(t, h, "GET", "/configuration-items?ci_type=hardware&status=active", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("filter list = %d: %s", w.Code, w.Body.String())
	} else {
		var items []configurationItemJSON
		_ = json.Unmarshal(w.Body.Bytes(), &items)
		if len(items) != 2 {
			t.Fatalf("hardware items = %+v", items)
		}
	}
	if w := doJSON(t, h, "GET", "/configuration-items?tenant_id=nope", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad tenant filter = %d, want 400", w.Code)
	}

	if w := doJSON(t, h, "PATCH", "/configuration-items/"+platform.CIID, "admin",
		`{"name":"Voice core","description":"updated","attributes":{"region":"za"},"status":"maintenance"}`); w.Code != http.StatusOK {
		t.Fatalf("patch = %d: %s", w.Code, w.Body.String())
	} else {
		var updated configurationItemJSON
		_ = json.Unmarshal(w.Body.Bytes(), &updated)
		if updated.Name != "Voice core" || updated.Status != "maintenance" || string(updated.Attributes) != `{"region":"za"}` {
			t.Fatalf("patched item: %+v", updated)
		}
	}
	if w := doJSON(t, h, "PATCH", "/configuration-items/"+platform.CIID, "admin", `{"status":"active"}`); w.Code != http.StatusOK {
		t.Fatalf("reactivate = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "PATCH", "/configuration-items/"+platform.CIID, "admin", `{"status":"retired"}`); w.Code != http.StatusOK {
		t.Fatalf("retire = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "PATCH", "/configuration-items/"+platform.CIID, "admin", `{"name":"immutable"}`); w.Code != http.StatusConflict {
		t.Fatalf("retired patch = %d, want 409", w.Code)
	}
	if w := doJSON(t, h, "PATCH", "/configuration-items/"+platform.CIID, "admin", `{"service_id":"`+serviceAID+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("link patch = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "GET", "/configuration-items/00000000-0000-4000-8000-000000000999", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing item = %d, want 404", w.Code)
	}

	// Every CI mutation is in the change-control trail with the real operator.
	w := doJSON(t, h, "GET", "/changes?entity_type=configuration_item", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list changes = %d: %s", w.Code, w.Body.String())
	}
	var trail struct {
		Changes []struct {
			Action     string          `json:"action"`
			ActorID    string          `json:"actor_id"`
			ActorEmail string          `json:"actor_email"`
			EntityKey  string          `json:"entity_key"`
			Before     json.RawMessage `json:"before"`
			After      json.RawMessage `json:"after"`
		} `json:"changes"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &trail); err != nil {
		t.Fatal(err)
	}
	if trail.Count != 6 {
		t.Fatalf("configuration_item change count = %d, want 6: %+v", trail.Count, trail.Changes)
	}
	creates, updates := 0, 0
	for _, change := range trail.Changes {
		if change.ActorID != "u-admin" || change.ActorEmail != "a@x" {
			t.Fatalf("actor attribution: %+v", change)
		}
		switch change.Action {
		case "create":
			creates++
			if string(change.Before) != "null" || string(change.After) == "null" {
				t.Fatalf("create before/after: %+v", change)
			}
		case "update":
			updates++
			if string(change.Before) == "null" || string(change.After) == "null" {
				t.Fatalf("update before/after: %+v", change)
			}
		}
	}
	if creates != 3 || updates != 3 {
		t.Fatalf("trail shape create=%d update=%d", creates, updates)
	}
}

func TestCIRelationshipsCycleAndImpact(t *testing.T) {
	h := newITILHandler(t)
	ci := func(name string, want int) configurationItemJSON {
		return createCIForTest(t, h, fmt.Sprintf(`{"tenant_id":%q,"name":%q,"ci_type":"other"}`, testTenantA, name), want)
	}
	database := ci("Database", http.StatusCreated)
	api := ci("API", http.StatusCreated)
	portal := ci("Portal", http.StatusCreated)
	otherTenant := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Foreign","ci_type":"other"}`, testTenantB), http.StatusCreated)

	createRelationshipForTest(t, h, `{"from_ci_id":"`+api.CIID+`","to_ci_id":"`+api.CIID+`","relationship_type":"depends_on"}`, http.StatusBadRequest)
	createRelationshipForTest(t, h, `{"from_ci_id":"`+api.CIID+`","to_ci_id":"`+otherTenant.CIID+`","relationship_type":"depends_on"}`, http.StatusBadRequest)
	createRelationshipForTest(t, h, `{"from_ci_id":"`+api.CIID+`","to_ci_id":"`+database.CIID+`","relationship_type":"sideways"}`, http.StatusBadRequest)

	apiOnDB := createRelationshipForTest(t, h, `{"from_ci_id":"`+api.CIID+`","to_ci_id":"`+database.CIID+`","relationship_type":"depends_on"}`, http.StatusCreated)
	if apiOnDB.TenantID != testTenantA || apiOnDB.FromCIID != api.CIID {
		t.Fatalf("relationship: %+v", apiOnDB)
	}
	createRelationshipForTest(t, h, `{"from_ci_id":"`+api.CIID+`","to_ci_id":"`+database.CIID+`","relationship_type":"depends_on"}`, http.StatusConflict)
	// database -> api would close the api -> database hierarchy cycle.
	createRelationshipForTest(t, h, `{"from_ci_id":"`+database.CIID+`","to_ci_id":"`+api.CIID+`","relationship_type":"depends_on"}`, http.StatusConflict)
	// connected_to is not a hierarchy edge and may loop.
	createRelationshipForTest(t, h, `{"from_ci_id":"`+database.CIID+`","to_ci_id":"`+api.CIID+`","relationship_type":"connected_to"}`, http.StatusCreated)

	createRelationshipForTest(t, h, `{"from_ci_id":"`+portal.CIID+`","to_ci_id":"`+api.CIID+`","relationship_type":"depends_on"}`, http.StatusCreated)
	createRelationshipForTest(t, h, `{"from_ci_id":"`+portal.CIID+`","to_ci_id":"`+database.CIID+`","relationship_type":"part_of"}`, http.StatusCreated)

	if w := doJSON(t, h, "GET", "/ci-relationships?to_ci_id="+database.CIID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list relationships = %d: %s", w.Code, w.Body.String())
	} else {
		var relationships []ciRelationshipJSON
		_ = json.Unmarshal(w.Body.Bytes(), &relationships)
		if len(relationships) != 2 {
			t.Fatalf("relationships to database: %+v", relationships)
		}
	}
	if w := doJSON(t, h, "GET", "/ci-relationships?relationship_type=bogus", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad relationship filter = %d, want 400", w.Code)
	}

	w := doJSON(t, h, "GET", "/configuration-items/"+database.CIID+"/impact", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("impact = %d: %s", w.Code, w.Body.String())
	}
	var impact struct {
		CIID     string                      `json:"ci_id"`
		Impacted []impactedConfigurationItem `json:"impacted"`
		Count    int                         `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &impact); err != nil {
		t.Fatal(err)
	}
	if impact.CIID != database.CIID || impact.Count != 2 {
		t.Fatalf("impact of database: %+v", impact)
	}
	// Both are direct edges (api depends_on, portal part_of) so both sit at
	// depth 1; the portal is also reachable through the api at depth 2.
	depth := map[string]int{}
	for _, item := range impact.Impacted {
		depth[item.Name] = item.Depth
	}
	if depth["API"] != 1 || depth["Portal"] != 1 {
		t.Fatalf("impact depths: %+v", depth)
	}

	if w := doJSON(t, h, "DELETE", "/ci-relationships/"+apiOnDB.RelationshipID, "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete relationship = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/ci-relationships/"+apiOnDB.RelationshipID, "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", w.Code)
	}
	if w := doJSON(t, h, "GET", "/changes?entity_type=ci_relationship&action=delete", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("relationship trail = %d: %s", w.Code, w.Body.String())
	} else {
		var trail struct {
			Count int `json:"count"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &trail)
		if trail.Count != 1 {
			t.Fatalf("relationship delete events = %d", trail.Count)
		}
	}

	if got := createCIForTest(t, h, fmt.Sprintf(
		`{"tenant_id":%q,"name":"Attributes","ci_type":"other","attributes":{"updated_at":%q}}`,
		testTenantA, time.Now()), http.StatusCreated); string(got.Attributes) == "" {
		t.Fatalf("attributes dropped: %+v", got)
	}
}
