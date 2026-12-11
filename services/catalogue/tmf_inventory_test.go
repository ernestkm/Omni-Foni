package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
)

const (
	tmfServicePath  = tmfServiceBase
	tmfResourcePath = tmfResourceBase
)

func seedTMFServices(t *testing.T, h http.Handler) (serviceSpecID, resourceSpecID string) {
	t.Helper()
	spec := createInventoryRecord(t, h, "/service-specifications", `{"name":"Voice service spec"}`)
	serviceSpecID = recordString(spec, "service_specification_id")
	activateInventory(t, h, "/service-specifications/"+serviceSpecID)
	resourceSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"Number resource spec"}`)
	resourceSpecID = recordString(resourceSpec, "resource_specification_id")
	activateInventory(t, h, "/resource-specifications/"+resourceSpecID)
	return serviceSpecID, resourceSpecID
}

func serviceBody(name, serviceSpecID, tenantID string) string {
	return fmt.Sprintf(
		`{"name":%q,"serviceSpecification":{"id":%q},"relatedParty":[{"id":%q,"role":"tenant"}]}`,
		name, serviceSpecID, tenantID)
}

func createTMFService(t *testing.T, h http.Handler, key, body string) tmfService {
	t.Helper()
	w := doTMF(t, h, "POST", tmfServicePath, "admin", key, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create service = %d: %s", w.Code, w.Body.String())
	}
	var out tmfService
	decodeTMF(t, w, &out)
	return out
}

func createTMFResource(t *testing.T, h http.Handler, key, body string) tmfResource {
	t.Helper()
	w := doTMF(t, h, "POST", tmfResourcePath, "admin", key, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create resource = %d: %s", w.Code, w.Body.String())
	}
	var out tmfResource
	decodeTMF(t, w, &out)
	return out
}

func TestTMFInventoryAuth(t *testing.T) {
	h := newInventoryHandler(t)

	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfResourcePath, "reseller", "", ""), http.StatusForbidden)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "", `{"name":"x"}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfResourcePath, "admin", "", `{"name":"x"}`),
		http.StatusBadRequest)
}

func TestTMFServiceIdempotencyScopedByTenant(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)
	bodyA := serviceBody("Tenant A service", specID, testTenantA)

	first := createTMFService(t, h, "svc-key-1", bodyA)
	if first.State != "designed" || first.Type != "Service" {
		t.Fatalf("created = %+v", first)
	}
	if first.Href != tmfServicePath+"/"+first.ID {
		t.Fatalf("href = %q", first.Href)
	}
	if first.ServiceSpecification.ID != specID || first.ServiceSpecification.Type != "ServiceSpecificationRef" {
		t.Fatalf("serviceSpecification = %+v", first.ServiceSpecification)
	}
	if len(first.RelatedParty) != 1 || first.RelatedParty[0].Role != "tenant" ||
		first.RelatedParty[0].ID != testTenantA || first.RelatedParty[0].Type != "RelatedParty" {
		t.Fatalf("relatedParty = %+v", first.RelatedParty)
	}
	if first.SupportingResource == nil || len(first.SupportingResource) != 0 {
		t.Fatalf("supportingResource = %+v, want empty array", first.SupportingResource)
	}

	w := doTMF(t, h, "POST", tmfServicePath, "admin", "svc-key-1", bodyA)
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d: %s", w.Code, w.Body.String())
	}
	var replay tmfService
	decodeTMF(t, w, &replay)
	if replay.ID != first.ID {
		t.Fatalf("replay id = %q, want %q", replay.ID, first.ID)
	}

	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-key-1",
		serviceBody("Changed", specID, testTenantA)), http.StatusConflict)

	// The same key for another tenant is an independent request.
	other := createTMFService(t, h, "svc-key-1", serviceBody("Tenant B service", specID, testTenantB))
	if other.ID == first.ID || other.RelatedParty[0].ID != testTenantB {
		t.Fatalf("other tenant service = %+v", other)
	}

	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM services`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("rows = %d, want 2", count)
	}
}

func TestTMFServiceConcurrentReplay(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)
	body := serviceBody("Concurrent", specID, testTenantA)

	const workers = 4
	ids := make([]string, workers)
	codes := make([]int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := doTMF(t, h, "POST", tmfServicePath, "admin", "svc-race", body)
			codes[i] = w.Code
			if w.Code == http.StatusCreated || w.Code == http.StatusOK {
				var out tmfService
				_ = json.Unmarshal(w.Body.Bytes(), &out)
				ids[i] = out.ID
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
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM services`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}
}

func TestTMFServiceLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)
	created := createTMFService(t, h, "svc-life", serviceBody("Lifecycle", specID, testTenantA))
	path := tmfServicePath + "/" + created.ID

	w := doTMF(t, h, "PATCH", path, "admin", "", `{"name":"Renamed","description":"d","state":"active"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", w.Code, w.Body.String())
	}
	var active tmfService
	decodeTMF(t, w, &active)
	if active.Name != "Renamed" || active.Description != "d" || active.State != "active" {
		t.Fatalf("activated = %+v", active)
	}

	w = doTMF(t, h, "PATCH", path, "admin", "", `{"state":"inactive"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("suspend = %d: %s", w.Code, w.Body.String())
	}
	var suspended tmfService
	decodeTMF(t, w, &suspended)
	if suspended.State != "inactive" {
		t.Fatalf("suspended = %+v", suspended)
	}
	if w := doTMF(t, h, "PATCH", path, "admin", "", `{"state":"active"}`); w.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", w.Code, w.Body.String())
	}

	// designed is not reachable from active; unknown states and fields are 400.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"state":"designed"}`),
		http.StatusConflict)
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"state":"Unknown"}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"unknown":true}`),
		http.StatusBadRequest)

	w = doTMF(t, h, "PATCH", path, "admin", "", `{"state":"terminated"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("terminate = %d: %s", w.Code, w.Body.String())
	}
	var terminated tmfService
	decodeTMF(t, w, &terminated)
	if terminated.State != "terminated" || terminated.EndDate == nil {
		t.Fatalf("terminated = %+v", terminated)
	}

	// Terminal service is immutable.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"name":"nope"}`),
		http.StatusConflict)
}

func TestTMFServiceRelatedPartyAndReferences(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)

	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-no-spec",
		`{"name":"No spec","relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}]}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-no-tenant",
		`{"name":"No tenant","serviceSpecification":{"id":"`+specID+`"},"relatedParty":[]}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-bad-role",
		`{"name":"Bad role","serviceSpecification":{"id":"`+specID+`"},"relatedParty":[{"id":"`+testTenantA+`","role":"tenant"},{"id":"x","role":"partner"}]}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-missing-spec",
		serviceBody("Missing spec", "00000000-0000-4000-8000-0000000000ff", testTenantA)),
		http.StatusBadRequest)

	// An optional customer relatedParty becomes account_id.
	withCustomer := `{"name":"With customer","serviceSpecification":{"id":"` + specID +
		`"},"relatedParty":[{"id":"` + testTenantA + `","role":"tenant"},{"id":"acc-a","role":"customer"}]}`
	service := createTMFService(t, h, "svc-customer", withCustomer)
	if len(service.RelatedParty) != 2 ||
		service.RelatedParty[1].Role != "customer" || service.RelatedParty[1].ID != "acc-a" {
		t.Fatalf("relatedParty = %+v", service.RelatedParty)
	}

	// An optional productOffering reference is resolved and echoed.
	productSpec := createInventoryRecord(t, h, "/product-specifications", `{"name":"Product"}`)
	offering := createInventoryRecord(t, h, "/product-offerings",
		fmt.Sprintf(`{"name":"Product offering","product_specification_id":%q}`,
			recordString(productSpec, "product_specification_id")))
	offeringID := recordString(offering, "product_offering_id")
	withOffering := `{"name":"With offering","serviceSpecification":{"id":"` + specID +
		`"},"productOffering":{"id":"` + offeringID + `"},"relatedParty":[{"id":"` + testTenantA + `","role":"tenant"}]}`
	service = createTMFService(t, h, "svc-offering", withOffering)
	if service.ProductOffering == nil || service.ProductOffering.ID != offeringID ||
		service.ProductOffering.Name != "Product offering" ||
		service.ProductOffering.Href != tmfProductOfferingBase+"/"+offeringID ||
		service.ProductOffering.Type != "ProductOfferingRef" {
		t.Fatalf("productOffering = %+v", service.ProductOffering)
	}

	// A retired specification cannot back a new service.
	retiredSpec := createInventoryRecord(t, h, "/service-specifications", `{"name":"Retired spec"}`)
	retiredSpecID := recordString(retiredSpec, "service_specification_id")
	patchInventoryRecord(t, h, "/service-specifications/"+retiredSpecID, `{"state":"retired"}`, http.StatusOK)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-retired-spec",
		serviceBody("Retired spec", retiredSpecID, testTenantA)), http.StatusConflict)
}

func TestTMFServiceWindowSemantics(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)
	body := `{"name":"Window","serviceSpecification":{"id":"` + specID +
		`"},"relatedParty":[{"id":"` + testTenantA + `","role":"tenant"}],` +
		`"startDate":"2026-02-01T00:00:00Z","endDate":"2026-03-01T00:00:00Z"}`
	created := createTMFService(t, h, "svc-window", body)
	if created.EndDate == nil {
		t.Fatalf("created endDate = %v, want value", created.EndDate)
	}
	path := tmfServicePath + "/" + created.ID

	// Replacing the window without endDate clears the end.
	w := doTMF(t, h, "PATCH", path, "admin", "",
		`{"startDate":"2026-02-01T00:00:00Z"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear end = %d: %s", w.Code, w.Body.String())
	}
	var cleared tmfService
	decodeTMF(t, w, &cleared)
	if cleared.EndDate != nil {
		t.Fatalf("endDate = %v, want nil", cleared.EndDate)
	}

	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "",
		`{"endDate":"2026-01-01T00:00:00Z"}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfServicePath, "admin", "svc-bad-window",
		`{"name":"Bad","serviceSpecification":{"id":"`+specID+`"},"relatedParty":[{"id":"`+testTenantA+
			`","role":"tenant"}],"startDate":"2026-05-01T00:00:00Z","endDate":"2026-04-01T00:00:00Z"}`),
		http.StatusBadRequest)
}

func TestTMFServiceSupportingResources(t *testing.T) {
	h := newInventoryHandler(t)
	specID, resourceSpecID := seedTMFServices(t, h)
	service := createTMFService(t, h, "svc-links", serviceBody("Linked", specID, testTenantA))
	resource := createTMFResource(t, h, "res-link",
		`{"name":"MSISDN","resourceSpecification":{"id":"`+resourceSpecID+`"}}`)

	w := doJSON(t, h, "POST", "/services/"+service.ID+"/resources", "admin",
		`{"resource_id":"`+resource.ID+`","relationship_role":"supporting"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("link = %d: %s", w.Code, w.Body.String())
	}

	w = doTMF(t, h, "GET", tmfServicePath+"/"+service.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", w.Code, w.Body.String())
	}
	var got tmfService
	decodeTMF(t, w, &got)
	if len(got.SupportingResource) != 1 || got.SupportingResource[0].ID != resource.ID ||
		got.SupportingResource[0].Name != "MSISDN" ||
		got.SupportingResource[0].Href != tmfResourcePath+"/"+resource.ID ||
		got.SupportingResource[0].Type != "ResourceRef" {
		t.Fatalf("supportingResource = %+v", got.SupportingResource)
	}

	w = doTMF(t, h, "GET", tmfServicePath+"?tenantId="+testTenantA, "admin", "", "")
	var listed []tmfService
	decodeTMF(t, w, &listed)
	if len(listed) != 1 || len(listed[0].SupportingResource) != 1 {
		t.Fatalf("listed = %+v", listed)
	}
}

func TestTMFResourceLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	_, resourceSpecID := seedTMFServices(t, h)

	assertTMFFailing(t, doTMF(t, h, "POST", tmfResourcePath, "admin", "res-no-spec",
		`{"name":"No spec"}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfResourcePath, "admin", "res-bad-status",
		`{"name":"Bad","resourceSpecification":{"id":"`+resourceSpecID+`"},"resourceStatus":"active"}`),
		http.StatusBadRequest)

	created := createTMFResource(t, h, "res-life",
		`{"name":"Resource","resourceSpecification":{"id":"`+resourceSpecID+`"}}`)
	if created.ResourceStatus != "available" || created.Type != "Resource" ||
		created.Href != tmfResourcePath+"/"+created.ID ||
		created.ResourceSpecification.ID != resourceSpecID ||
		created.ResourceSpecification.Type != "ResourceSpecificationRef" {
		t.Fatalf("created = %+v", created)
	}
	path := tmfResourcePath + "/" + created.ID

	// available cannot jump straight to active.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"resourceStatus":"active"}`),
		http.StatusConflict)
	if w := doTMF(t, h, "PATCH", path, "admin", "", `{"resourceStatus":"reserved"}`); w.Code != http.StatusOK {
		t.Fatalf("reserve = %d: %s", w.Code, w.Body.String())
	}
	if w := doTMF(t, h, "PATCH", path, "admin", "", `{"resourceStatus":"active"}`); w.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", w.Code, w.Body.String())
	}
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"resourceStatus":"bogus"}`),
		http.StatusBadRequest)

	w := doTMF(t, h, "PATCH", path, "admin", "", `{"resourceStatus":"terminated"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("terminate = %d: %s", w.Code, w.Body.String())
	}
	var terminated tmfResource
	decodeTMF(t, w, &terminated)
	if terminated.ResourceStatus != "terminated" || terminated.EndDate == nil {
		t.Fatalf("terminated = %+v", terminated)
	}
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"name":"nope"}`),
		http.StatusConflict)

	// A retired resource specification cannot back a new resource.
	retiredSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"Retired resource spec"}`)
	retiredSpecID := recordString(retiredSpec, "resource_specification_id")
	patchInventoryRecord(t, h, "/resource-specifications/"+retiredSpecID, `{"state":"retired"}`, http.StatusOK)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfResourcePath, "admin", "res-retired-spec",
		`{"name":"Retired","resourceSpecification":{"id":"`+retiredSpecID+`"}}`), http.StatusConflict)
}

func TestTMFInventoryListing(t *testing.T) {
	h := newInventoryHandler(t)
	specID, resourceSpecID := seedTMFServices(t, h)

	createTMFService(t, h, "list-1", serviceBody("Alpha", specID, testTenantA))
	second := createTMFService(t, h, "list-2", serviceBody("Beta", specID, testTenantB))
	createTMFService(t, h, "list-3", serviceBody("Gamma", specID, testTenantA))
	if w := doTMF(t, h, "PATCH", tmfServicePath+"/"+second.ID, "admin", "", `{"state":"active"}`); w.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", w.Code, w.Body.String())
	}

	w := doTMF(t, h, "GET", tmfServicePath+"?limit=2&offset=1", "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Total-Count"); got != "3" {
		t.Fatalf("X-Total-Count = %q, want 3", got)
	}
	var page []tmfService
	decodeTMF(t, w, &page)
	if len(page) != 2 || page[0].Name != "Beta" || page[1].Name != "Gamma" {
		t.Fatalf("page = %+v", page)
	}

	w = doTMF(t, h, "GET", tmfServicePath+"?state=active", "admin", "", "")
	var active []tmfService
	decodeTMF(t, w, &active)
	if len(active) != 1 || active[0].ID != second.ID {
		t.Fatalf("state filter = %+v", active)
	}

	w = doTMF(t, h, "GET", tmfServicePath+"?tenantId="+testTenantB, "admin", "", "")
	var byTenant []tmfService
	decodeTMF(t, w, &byTenant)
	if len(byTenant) != 1 || byTenant[0].Name != "Beta" {
		t.Fatalf("tenant filter = %+v", byTenant)
	}

	w = doTMF(t, h, "GET", tmfServicePath+"?serviceSpecificationId="+specID, "admin", "", "")
	var bySpec []tmfService
	decodeTMF(t, w, &bySpec)
	if len(bySpec) != 3 {
		t.Fatalf("specification filter = %+v", bySpec)
	}

	w = doTMF(t, h, "GET", tmfServicePath+"?name=Gamma", "admin", "", "")
	var byName []tmfService
	decodeTMF(t, w, &byName)
	if len(byName) != 1 || byName[0].Name != "Gamma" {
		t.Fatalf("name filter = %+v", byName)
	}

	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath+"?limit=0", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath+"?state=Nope", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath+"?tenantId=bad", "admin", "", ""),
		http.StatusBadRequest)

	// Resource filters and pagination.
	createTMFResource(t, h, "res-1", `{"name":"Port","resourceSpecification":{"id":"`+resourceSpecID+`"}}`)
	secondResource := createTMFResource(t, h, "res-2", `{"name":"Trunk","resourceSpecification":{"id":"`+resourceSpecID+`"}}`)
	if w := doTMF(t, h, "PATCH", tmfResourcePath+"/"+secondResource.ID, "admin", "",
		`{"resourceStatus":"reserved"}`); w.Code != http.StatusOK {
		t.Fatalf("reserve = %d: %s", w.Code, w.Body.String())
	}

	w = doTMF(t, h, "GET", tmfResourcePath+"?resourceStatus=reserved", "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("resource list = %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Total-Count"); got != "1" {
		t.Fatalf("resource X-Total-Count = %q, want 1", got)
	}
	var resources []tmfResource
	decodeTMF(t, w, &resources)
	if len(resources) != 1 || resources[0].ID != secondResource.ID {
		t.Fatalf("resource filter = %+v", resources)
	}

	w = doTMF(t, h, "GET", tmfResourcePath+"?resourceSpecificationId="+resourceSpecID, "admin", "", "")
	var byResourceSpec []tmfResource
	decodeTMF(t, w, &byResourceSpec)
	if len(byResourceSpec) != 2 {
		t.Fatalf("resource specification filter = %+v", byResourceSpec)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", tmfResourcePath+"?resourceStatus=bogus", "admin", "", ""),
		http.StatusBadRequest)
}

func TestTMFInventoryLookup(t *testing.T) {
	h := newInventoryHandler(t)
	specID, resourceSpecID := seedTMFServices(t, h)
	service := createTMFService(t, h, "lookup-svc", serviceBody("Lookup", specID, testTenantA))
	resource := createTMFResource(t, h, "lookup-res",
		`{"name":"Lookup","resourceSpecification":{"id":"`+resourceSpecID+`"}}`)

	w := doTMF(t, h, "GET", tmfServicePath+"/"+service.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get service = %d: %s", w.Code, w.Body.String())
	}
	var got tmfService
	decodeTMF(t, w, &got)
	if got.ID != service.ID {
		t.Fatalf("service id = %q", got.ID)
	}

	w = doTMF(t, h, "GET", tmfResourcePath+"/"+resource.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get resource = %d: %s", w.Code, w.Body.String())
	}
	var gotResource tmfResource
	decodeTMF(t, w, &gotResource)
	if gotResource.ID != resource.ID {
		t.Fatalf("resource id = %q", gotResource.ID)
	}

	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath+"/not-a-uuid", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfServicePath+"/00000000-0000-4000-8000-0000000000ff", "admin", "", ""),
		http.StatusNotFound)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfResourcePath+"/"+service.ID, "admin", "", ""),
		http.StatusNotFound)
}

// TestTMFLegacyServiceRoutesUntouched: the legacy SID routes keep their
// snake_case payloads and do not require Idempotency-Key.
func TestTMFLegacyServiceRoutesUntouched(t *testing.T) {
	h := newInventoryHandler(t)
	specID, _ := seedTMFServices(t, h)

	w := doJSON(t, h, "POST", "/services", "admin",
		fmt.Sprintf(`{"name":"Legacy","service_specification_id":%q,"tenant_id":%q}`, specID, testTenantA))
	if w.Code != http.StatusCreated {
		t.Fatalf("legacy create = %d: %s", w.Code, w.Body.String())
	}
	var legacy inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if recordString(legacy, "state") != "pending" {
		t.Fatalf("legacy record = %+v", legacy)
	}
	if _, ok := legacy["relatedParty"]; ok {
		t.Fatalf("legacy record leaked TMF field: %+v", legacy)
	}
	if _, ok := legacy["idempotency_key"]; ok {
		t.Fatalf("legacy record leaked idempotency column: %+v", legacy)
	}
}

// TestTMFInventoryFTTXCharacteristics: FTTx attributes ride on the standard
// TMF638 serviceCharacteristic and TMF639 resourceCharacteristic arrays.
func TestTMFInventoryFTTXCharacteristics(t *testing.T) {
	h := newInventoryHandler(t)
	serviceSpecID, resourceSpecID := seedTMFServices(t, h)
	svc := createTMFService(t, h, "fttx-svc-1", serviceBody("FTTx line", serviceSpecID, testTenantA))
	if _, err := pool.Exec(context.Background(),
		`UPDATE services SET fttx_type='ftth', fno_code='openserve', coverage_status='covered',
		     sla_tier='gold', street_address='1 Main Street'
		 WHERE service_id = $1::uuid`, svc.ID); err != nil {
		t.Fatal(err)
	}
	res := createTMFResource(t, h, "fttx-res-1", fmt.Sprintf(
		`{"name":"ONT","resourceSpecification":{"id":%q}}`, resourceSpecID))
	if w := doJSON(t, h, "POST", "/services/"+svc.ID+"/resources", "admin",
		fmt.Sprintf(`{"resource_id":%q,"relationship_role":"primary"}`, res.ID)); w.Code != http.StatusCreated {
		t.Fatalf("link resource = %d: %s", w.Code, w.Body.String())
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO fttx_access_lines (tenant_id, service_id, fttx_type, fno_code, circuit_id, street_address)
		 VALUES ($1::uuid, $2::uuid, 'ftth', 'openserve', 'OS-TMF-1', '1 Main Street')`,
		testTenantA, svc.ID); err != nil {
		t.Fatal(err)
	}

	w := doTMF(t, h, "GET", tmfServicePath+"/"+svc.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("service = %d: %s", w.Code, w.Body.String())
	}
	var service tmfService
	decodeTMF(t, w, &service)
	characteristics := map[string]any{}
	for _, c := range service.ServiceCharacteristic {
		characteristics[c.Name] = c.Value
	}
	if characteristics["fttxType"] != "ftth" || characteristics["fnoCode"] != "openserve" ||
		characteristics["slaTier"] != "gold" {
		t.Fatalf("service characteristics = %v", characteristics)
	}

	w = doTMF(t, h, "GET", tmfResourcePath+"/"+res.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("resource = %d: %s", w.Code, w.Body.String())
	}
	var resource tmfResource
	decodeTMF(t, w, &resource)
	resourceCharacteristics := map[string]any{}
	for _, c := range resource.ResourceCharacteristic {
		resourceCharacteristics[c.Name] = c.Value
	}
	if resourceCharacteristics["circuitId"] != "OS-TMF-1" || resourceCharacteristics["fttxType"] != "ftth" {
		t.Fatalf("resource characteristics = %v", resourceCharacteristics)
	}
}
