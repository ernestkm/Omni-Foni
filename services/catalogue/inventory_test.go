package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

const (
	testTenantA        = "00000000-0000-4000-8000-00000000000a"
	testTenantB        = "00000000-0000-4000-8000-00000000000b"
	testPartyID        = "00000000-0000-4000-8000-0000000000aa"
	testExpiredPartyID = "00000000-0000-4000-8000-0000000000ab"
)

func newInventoryHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func createInventoryRecord(t *testing.T, h http.Handler, path, body string) inventoryRecord {
	t.Helper()
	w := doJSON(t, h, "POST", path, "admin", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create %s = %d: %s", path, w.Code, w.Body.String())
	}
	var record inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func patchInventoryRecord(t *testing.T, h http.Handler, path, body string, want int) inventoryRecord {
	t.Helper()
	w := doJSON(t, h, "PATCH", path, "admin", body)
	if w.Code != want {
		t.Fatalf("patch %s = %d, want %d: %s", path, w.Code, want, w.Body.String())
	}
	if want != http.StatusOK {
		return nil
	}
	var record inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func activateInventory(t *testing.T, h http.Handler, path string) inventoryRecord {
	t.Helper()
	return patchInventoryRecord(t, h, path, `{"state":"active"}`, http.StatusOK)
}

func listInventoryRecords(t *testing.T, h http.Handler, path string) []inventoryRecord {
	t.Helper()
	w := doJSON(t, h, "GET", path, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list %s = %d: %s", path, w.Code, w.Body.String())
	}
	var records []inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestInventorySpecificationAndOfferingLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	if w := doJSON(t, h, "GET", "/product-specifications", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", w.Code)
	}
	if w := doJSON(t, h, "GET", "/product-specifications", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", w.Code)
	}
	if w := doJSON(t, h, "POST", "/product-specifications", "admin", `{"name":"bad","effective_from":"2026-02-01T00:00:00Z","effective_to":"2026-01-01T00:00:00Z"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad effective window = %d, want 400", w.Code)
	}

	future := createInventoryRecord(t, h, "/product-specifications",
		`{"name":"Future draft","effective_from":"2030-01-01T00:00:00Z"}`)
	futureID := recordString(future, "product_specification_id")
	patchInventoryRecord(t, h, "/product-specifications/"+futureID,
		`{"effective_from":"2026-01-01T00:00:00Z"}`, http.StatusBadRequest)
	if got := patchInventoryRecord(t, h, "/product-specifications/"+futureID,
		`{"state":"retired"}`, http.StatusOK); got["effective_to"] == nil {
		t.Fatalf("future terminal inventory has no effective_to: %+v", got)
	}

	spec := createInventoryRecord(t, h, "/product-specifications",
		`{"name":"Voice product","description":"Commercial voice specification","effective_from":"2026-01-01T00:00:00Z"}`)
	specID := recordString(spec, "product_specification_id")
	if specID == "" || recordString(spec, "state") != "draft" {
		t.Fatalf("product specification: %+v", spec)
	}
	offering := createInventoryRecord(t, h, "/product-offerings",
		fmt.Sprintf(`{"name":"Voice standard","product_specification_id":%q}`, specID))
	offeringID := recordString(offering, "product_offering_id")
	patchInventoryRecord(t, h, "/product-offerings/"+offeringID, `{"state":"active"}`, http.StatusConflict)
	activateInventory(t, h, "/product-specifications/"+specID)
	activateInventory(t, h, "/product-offerings/"+offeringID)

	// A second offering can be abandoned directly from draft.
	abandoned := createInventoryRecord(t, h, "/product-offerings",
		fmt.Sprintf(`{"name":"Draft only","product_specification_id":%q}`, specID))
	retired := patchInventoryRecord(t, h, "/product-offerings/"+recordString(abandoned, "product_offering_id"),
		`{"state":"retired"}`, http.StatusOK)
	if retired["effective_to"] == nil {
		t.Fatalf("terminal offering has no effective_to: %+v", retired)
	}
	patchInventoryRecord(t, h, "/product-offerings/"+recordString(abandoned, "product_offering_id"),
		`{"state":"active"}`, http.StatusConflict)

	patchInventoryRecord(t, h, "/product-specifications/"+specID, `{"state":"retired"}`, http.StatusOK)
	patchInventoryRecord(t, h, "/product-specifications/"+specID, `{"state":"active"}`, http.StatusConflict)
	if w := doJSON(t, h, "POST", "/product-offerings", "admin",
		fmt.Sprintf(`{"name":"late","product_specification_id":%q}`, specID)); w.Code != http.StatusConflict {
		t.Fatalf("offering with retired specification = %d, want 409: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "GET", "/product-specifications/"+specID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("get specification = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "GET", "/product-specifications/not-a-uuid", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "GET", "/product-specifications/00000000-0000-4000-8000-000000000001", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing id = %d, want 404", w.Code)
	}
	if got := listInventoryRecords(t, h, "/product-offerings?product_specification_id="+specID); len(got) != 2 {
		t.Fatalf("offering specification filter: %+v", got)
	}
	if got := listInventoryRecords(t, h, "/product-offerings?state=active"); len(got) != 1 || recordString(got[0], "product_offering_id") != offeringID {
		t.Fatalf("offering state filter: %+v", got)
	}
}

// activeOfferingServiceAndResourceSpecs builds the active references needed by
// service and resource instances.
func activeOfferingServiceAndResourceSpecs(t *testing.T, h http.Handler) (offeringID, serviceSpecID, resourceSpecID string) {
	t.Helper()
	productSpec := createInventoryRecord(t, h, "/product-specifications", `{"name":"Service product"}`)
	productSpecID := recordString(productSpec, "product_specification_id")
	activateInventory(t, h, "/product-specifications/"+productSpecID)
	offering := createInventoryRecord(t, h, "/product-offerings",
		fmt.Sprintf(`{"name":"Service offering","product_specification_id":%q}`, productSpecID))
	offeringID = recordString(offering, "product_offering_id")
	activateInventory(t, h, "/product-offerings/"+offeringID)
	serviceSpec := createInventoryRecord(t, h, "/service-specifications", `{"name":"SIP service"}`)
	serviceSpecID = recordString(serviceSpec, "service_specification_id")
	activateInventory(t, h, "/service-specifications/"+serviceSpecID)
	resourceSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"SBC resource"}`)
	resourceSpecID = recordString(resourceSpec, "resource_specification_id")
	activateInventory(t, h, "/resource-specifications/"+resourceSpecID)
	return offeringID, serviceSpecID, resourceSpecID
}

func TestServiceAndResourceLifecycleAndFilters(t *testing.T) {
	h := newInventoryHandler(t)
	offeringID, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)

	draftServiceSpec := createInventoryRecord(t, h, "/service-specifications", `{"name":"Draft service"}`)
	draftServiceSpecID := recordString(draftServiceSpec, "service_specification_id")
	if w := doJSON(t, h, "POST", "/services", "admin", fmt.Sprintf(
		`{"name":"blocked","tenant_id":%q,"service_specification_id":%q}`, testTenantA, draftServiceSpecID)); w.Code != http.StatusConflict {
		t.Fatalf("service with draft specification = %d, want 409: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/services", "admin", fmt.Sprintf(
		`{"name":"missing","tenant_id":%q,"service_specification_id":"00000000-0000-4000-8000-000000000001"}`, testTenantA)); w.Code != http.StatusBadRequest {
		t.Fatalf("service with missing specification = %d, want 400", w.Code)
	}

	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Customer voice","tenant_id":%q,"account_id":"acc-a","service_specification_id":%q,"product_offering_id":%q}`,
		testTenantA, serviceSpecID, offeringID))
	serviceID := recordString(service, "service_id")
	if recordString(service, "state") != "pending" || recordString(service, "account_id") != "acc-a" {
		t.Fatalf("service: %+v", service)
	}
	activateInventory(t, h, "/services/"+serviceID)
	patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"suspended"}`, http.StatusOK)
	activateInventory(t, h, "/services/"+serviceID)
	terminated := patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"terminated"}`, http.StatusOK)
	if terminated["effective_to"] == nil {
		t.Fatalf("terminated service has no effective_to: %+v", terminated)
	}
	patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"active"}`, http.StatusConflict)

	second := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Bare service","tenant_id":%q,"service_specification_id":%q}`, testTenantB, serviceSpecID))
	if second["account_id"] != nil || second["product_offering_id"] != nil {
		t.Fatalf("nullable service references: %+v", second)
	}
	patchInventoryRecord(t, h, "/services/"+recordString(second, "service_id"), `{"state":"terminated"}`, http.StatusOK)
	if got := listInventoryRecords(t, h, "/services?tenant_id="+testTenantA+"&account_id=acc-a"); len(got) != 1 || recordString(got[0], "service_id") != serviceID {
		t.Fatalf("service tenant/account filter: %+v", got)
	}
	if got := listInventoryRecords(t, h, "/services?product_offering_id="+offeringID); len(got) != 1 {
		t.Fatalf("service offering filter: %+v", got)
	}

	draftResourceSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"Draft resource"}`)
	if w := doJSON(t, h, "POST", "/resources", "admin", fmt.Sprintf(
		`{"name":"blocked","resource_specification_id":%q}`, recordString(draftResourceSpec, "resource_specification_id"))); w.Code != http.StatusConflict {
		t.Fatalf("resource with draft specification = %d, want 409", w.Code)
	}
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"SBC one","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"active"}`, http.StatusConflict)
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	activateInventory(t, h, "/resources/"+resourceID)
	retired := patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"retired"}`, http.StatusOK)
	if retired["effective_to"] == nil {
		t.Fatalf("retired resource has no effective_to: %+v", retired)
	}
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"available"}`, http.StatusConflict)

	released := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"SBC two","resource_specification_id":%q}`, resourceSpecID))
	releasedID := recordString(released, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+releasedID, `{"state":"reserved"}`, http.StatusOK)
	patchInventoryRecord(t, h, "/resources/"+releasedID, `{"state":"available"}`, http.StatusOK)
	if got := listInventoryRecords(t, h, "/resources?resource_specification_id="+resourceSpecID+"&state=available"); len(got) != 1 || recordString(got[0], "resource_id") != releasedID {
		t.Fatalf("resource filters: %+v", got)
	}
}

func TestServiceResourceLinks(t *testing.T) {
	h := newInventoryHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	service := createInventoryRecord(t, h, "/services", fmt.Sprintf(
		`{"name":"Linked service","tenant_id":%q,"service_specification_id":%q}`, testTenantA, serviceSpecID))
	serviceID := recordString(service, "service_id")
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Linked resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	other := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Other resource","resource_specification_id":%q}`, resourceSpecID))
	otherID := recordString(other, "resource_id")

	w := doJSON(t, h, "POST", "/services/"+serviceID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"primary"}`, resourceID))
	if w.Code != http.StatusCreated {
		t.Fatalf("link = %d: %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, "POST", "/services/"+serviceID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"supporting"}`, resourceID))
	if w.Code != http.StatusCreated {
		t.Fatalf("relink = %d: %s", w.Code, w.Body.String())
	}
	var links []serviceResourceJSON
	if err := json.Unmarshal(doJSON(t, h, "GET", "/services/"+serviceID+"/resources", "admin", "").Body.Bytes(), &links); err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].RelationshipRole != "supporting" || links[0].ResourceID != resourceID {
		t.Fatalf("links: %+v", links)
	}
	if w := doJSON(t, h, "POST", "/services/"+serviceID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"invalid"}`, resourceID)); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid role = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "DELETE", "/services/"+serviceID+"/resources/"+resourceID, "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("unlink = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/services/"+serviceID+"/resources/"+resourceID, "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("second unlink = %d, want 404", w.Code)
	}

	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"retired"}`, http.StatusOK)
	if w := doJSON(t, h, "POST", "/services/"+serviceID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"primary"}`, resourceID)); w.Code != http.StatusConflict {
		t.Fatalf("retired resource link = %d, want 409", w.Code)
	}
	patchInventoryRecord(t, h, "/services/"+serviceID, `{"state":"terminated"}`, http.StatusOK)
	if w := doJSON(t, h, "POST", "/services/"+serviceID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"primary"}`, otherID)); w.Code != http.StatusConflict {
		t.Fatalf("terminated service link = %d, want 409", w.Code)
	}
	if w := doJSON(t, h, "GET", "/services/00000000-0000-4000-8000-000000000001/resources", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing service links = %d, want 404", w.Code)
	}
}
