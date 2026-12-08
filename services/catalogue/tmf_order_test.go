package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

const (
	testTMFProductOrderPath = "/tmf-api/productOrderingManagement/v4/productOrder"
	testTMFServiceOrderPath = "/tmf-api/serviceOrderingManagement/v4/serviceOrder"
)

type tmfOrderTestRef struct {
	ID   string `json:"id"`
	Href string `json:"href"`
	Name string `json:"name"`
	Type string `json:"@type"`
}

type tmfOrderTestItem struct {
	ID                   string            `json:"id"`
	Name                 string            `json:"name"`
	State                string            `json:"state"`
	Action               string            `json:"action"`
	Service              tmfOrderTestRef   `json:"service"`
	ServiceSpecification tmfOrderTestRef   `json:"serviceSpecification"`
	ProductOffering      *tmfOrderTestRef  `json:"productOffering"`
	SupportingResource   []tmfOrderTestRef `json:"supportingResource"`
	Type                 string            `json:"@type"`
}

type tmfOrderTestOrder struct {
	ID               string             `json:"id"`
	Href             string             `json:"href"`
	State            string             `json:"state"`
	OrderDate        time.Time          `json:"orderDate"`
	CompletionDate   *time.Time         `json:"completionDate"`
	LastUpdate       time.Time          `json:"lastUpdate"`
	RelatedParty     []tmfRelatedParty  `json:"relatedParty"`
	ProductOrder     *tmfOrderTestRef   `json:"productOrder"`
	ProductOrderItem []tmfOrderTestItem `json:"productOrderItem"`
	ServiceOrderItem []tmfOrderTestItem `json:"serviceOrderItem"`
	Type             string             `json:"@type"`
}

func tmfProductOrderBody(t *testing.T, tenantID, accountID, serviceSpecID, offeringID string, resourceIDs ...string) string {
	t.Helper()
	parties := []map[string]string{{"id": tenantID, "role": "tenant"}}
	if accountID != "" {
		parties = append(parties, map[string]string{"id": accountID, "role": "customer"})
	}
	resources := make([]map[string]string, 0, len(resourceIDs))
	for _, id := range resourceIDs {
		resources = append(resources, map[string]string{"id": id})
	}
	item := map[string]any{
		"name":                 "Voice service",
		"serviceSpecification": map[string]string{"id": serviceSpecID},
		"supportingResource":   resources,
	}
	if offeringID != "" {
		item["productOffering"] = map[string]string{"id": offeringID}
	}
	body, err := json.Marshal(map[string]any{
		"relatedParty":     parties,
		"productOrderItem": []any{item},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func createTMFProductOrderForTest(t *testing.T, h http.Handler, key, body string, want int) tmfOrderTestOrder {
	t.Helper()
	w := doTMF(t, h, "POST", testTMFProductOrderPath, "admin", key, body)
	if w.Code != want {
		t.Fatalf("create product order = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return tmfOrderTestOrder{}
	}
	var order tmfOrderTestOrder
	decodeTMF(t, w, &order)
	return order
}

func getTMFOrderForTest(t *testing.T, h http.Handler, path string) tmfOrderTestOrder {
	t.Helper()
	w := doTMF(t, h, "GET", path, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get %s = %d: %s", path, w.Code, w.Body.String())
	}
	var order tmfOrderTestOrder
	decodeTMF(t, w, &order)
	return order
}

func provisionTMFProductOrder(t *testing.T, h http.Handler, id string, want int) tmfOrderTestOrder {
	t.Helper()
	w := doTMF(t, h, "POST", testTMFProductOrderPath+"/"+id+"/provision", "admin", "", "")
	if w.Code != want {
		t.Fatalf("provision product order = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusOK {
		return tmfOrderTestOrder{}
	}
	var order tmfOrderTestOrder
	decodeTMF(t, w, &order)
	return order
}

func TestTMFProductOrderCreateReplayAndServiceOrderRead(t *testing.T) {
	h := newOrderHandler(t)
	offeringID, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Ordered number","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	body := tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, offeringID, resourceID)

	created := createTMFProductOrderForTest(t, h, "tmf-order-1", body, http.StatusCreated)
	if created.ID == "" || created.Href != testTMFProductOrderPath+"/"+created.ID ||
		created.State != "acknowledged" || created.Type != "ProductOrder" ||
		created.OrderDate.IsZero() || created.LastUpdate.IsZero() || created.CompletionDate != nil {
		t.Fatalf("created product order = %+v", created)
	}
	if len(created.RelatedParty) != 2 || created.RelatedParty[0].Role != "tenant" ||
		created.RelatedParty[0].ID != testTenantA || created.RelatedParty[1].Role != "customer" ||
		created.RelatedParty[1].ID != "acc-a" {
		t.Fatalf("relatedParty = %+v", created.RelatedParty)
	}
	if len(created.ProductOrderItem) != 1 {
		t.Fatalf("productOrderItem = %+v", created.ProductOrderItem)
	}
	item := created.ProductOrderItem[0]
	if item.ID == "" || item.Name != "Voice service" || item.State != "acknowledged" ||
		item.Action != "add" || item.Type != "ProductOrderItem" ||
		item.Service.ID == "" || item.Service.Href != tmfServicePath+"/"+item.Service.ID ||
		item.ServiceSpecification.ID != serviceSpecID ||
		item.ProductOffering == nil || item.ProductOffering.ID != offeringID ||
		item.ProductOffering.Href != tmfOfferingPath+"/"+offeringID ||
		len(item.SupportingResource) != 1 || item.SupportingResource[0].ID != resourceID ||
		item.SupportingResource[0].Href != tmfResourcePath+"/"+resourceID {
		t.Fatalf("product order item = %+v", item)
	}

	replayed := createTMFProductOrderForTest(t, h, "tmf-order-1", body, http.StatusOK)
	if replayed.ID != created.ID || replayed.ProductOrderItem[0].ID != item.ID {
		t.Fatalf("replay = %+v, want id %s item %s", replayed, created.ID, item.ID)
	}
	changed := tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, offeringID)
	createTMFProductOrderForTest(t, h, "tmf-order-1", changed, http.StatusConflict)

	// Keys retain the existing per-tenant scope.
	other := createTMFProductOrderForTest(t, h, "tmf-order-1",
		tmfProductOrderBody(t, testTenantB, "acc-b", serviceSpecID, ""), http.StatusCreated)
	if other.ID == created.ID || other.RelatedParty[0].ID != testTenantB {
		t.Fatalf("other tenant order = %+v", other)
	}

	serviceOrder := getTMFOrderForTest(t, h, testTMFServiceOrderPath+"/"+item.ID)
	if serviceOrder.ID != item.ID || serviceOrder.Href != testTMFServiceOrderPath+"/"+item.ID ||
		serviceOrder.State != "acknowledged" || serviceOrder.Type != "ServiceOrder" ||
		serviceOrder.ProductOrder == nil || serviceOrder.ProductOrder.ID != created.ID ||
		serviceOrder.ProductOrder.Href != created.Href || len(serviceOrder.ServiceOrderItem) != 1 {
		t.Fatalf("service order = %+v", serviceOrder)
	}
	serviceItem := serviceOrder.ServiceOrderItem[0]
	if serviceItem.Type != "ServiceOrderItem" || serviceItem.Service.ID != item.Service.ID ||
		serviceItem.ServiceSpecification.ID != serviceSpecID || len(serviceItem.SupportingResource) != 1 {
		t.Fatalf("service order item = %+v", serviceItem)
	}

	var orderCount, serviceCount int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM customer_orders`).Scan(&orderCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM services`).Scan(&serviceCount); err != nil {
		t.Fatal(err)
	}
	if orderCount != 2 || serviceCount != 2 {
		t.Fatalf("rows: orders=%d services=%d, want 2 and 2", orderCount, serviceCount)
	}
}

func TestTMFProductOrderConcurrentReplay(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	body := tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "")

	const workers = 4
	codes := make([]int, workers)
	ids := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "tmf-order-race", body)
			codes[i] = w.Code
			if w.Code == http.StatusCreated || w.Code == http.StatusOK {
				var order tmfOrderTestOrder
				_ = json.Unmarshal(w.Body.Bytes(), &order)
				ids[i] = order.ID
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
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM customer_orders`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("orders = %d, want 1", count)
	}
}

func TestTMFProductOrderValidationAndReferences(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)

	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath, "reseller", "", ""), http.StatusForbidden)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "", `{}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-no-items",
		`{"relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}],"productOrderItem":[]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-no-spec",
		`{"relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}],"productOrderItem":[{"name":"No spec"}]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-bad-role",
		`{"relatedParty":[{"id":"`+testTenantA+`","role":"partner"}],"productOrderItem":[{"name":"Bad role","serviceSpecification":{"id":"`+serviceSpecID+`"}}]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-bad-account",
		tmfProductOrderBody(t, testTenantA, "acc-missing", serviceSpecID, "")), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-bad-state",
		`{"state":"inProgress","relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}],"productOrderItem":[{"name":"Bad state","serviceSpecification":{"id":"`+serviceSpecID+`"}}]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-bad-action",
		`{"relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}],"productOrderItem":[{"name":"Bad action","action":"delete","serviceSpecification":{"id":"`+serviceSpecID+`"}}]}`), http.StatusBadRequest)

	draft := createInventoryRecord(t, h, "/service-specifications", `{"name":"Draft specification"}`)
	draftID := recordString(draft, "service_specification_id")
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-draft-spec",
		tmfProductOrderBody(t, testTenantA, "acc-a", draftID, "")), http.StatusConflict)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-missing-spec",
		tmfProductOrderBody(t, testTenantA, "acc-a", "00000000-0000-4000-8000-0000000000ff", "")), http.StatusBadRequest)

	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Shared resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	duplicateResources := fmt.Sprintf(`{"relatedParty":[{"id":%q,"role":"tenant"}],"productOrderItem":[`+
		`{"name":"One","serviceSpecification":{"id":%q},"supportingResource":[{"id":%q}]},`+
		`{"name":"Two","serviceSpecification":{"id":%q},"supportingResource":[{"id":%q}]}]}`,
		testTenantA, serviceSpecID, resourceID, serviceSpecID, resourceID)
	assertTMFFailing(t, doTMF(t, h, "POST", testTMFProductOrderPath, "admin", "order-duplicate-resource",
		duplicateResources), http.StatusBadRequest)

	// Customer is optional; the tenant remains mandatory and is echoed.
	withoutCustomer := createTMFProductOrderForTest(t, h, "order-no-customer",
		tmfProductOrderBody(t, testTenantA, "", serviceSpecID, ""), http.StatusCreated)
	if len(withoutCustomer.RelatedParty) != 1 || withoutCustomer.RelatedParty[0].Role != "tenant" {
		t.Fatalf("relatedParty without customer = %+v", withoutCustomer.RelatedParty)
	}
}

func TestTMFProductOrderProvisionFailureRetryAndCompletion(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Reserved elsewhere","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	created := createTMFProductOrderForTest(t, h, "order-retry",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)
	path := testTMFProductOrderPath + "/" + created.ID

	assertTMFFailing(t, doTMF(t, h, "POST", path+"/provision", "admin", "", ""), http.StatusConflict)
	failed := getTMFOrderForTest(t, h, path)
	if failed.State != "failed" || len(failed.ProductOrderItem) != 1 ||
		failed.ProductOrderItem[0].State != "failed" {
		t.Fatalf("failed order = %+v", failed)
	}
	serviceOrder := getTMFOrderForTest(t, h, testTMFServiceOrderPath+"/"+created.ProductOrderItem[0].ID)
	if serviceOrder.State != "failed" || serviceOrder.ServiceOrderItem[0].State != "failed" {
		t.Fatalf("failed service order = %+v", serviceOrder)
	}
	if service := getInventoryRecordForOrder(t, h, created.ProductOrderItem[0].Service.ID); recordString(service, "state") != "pending" {
		t.Fatalf("failed provisioning changed service = %+v", service)
	}

	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"available"}`, http.StatusOK)
	completed := provisionTMFProductOrder(t, h, created.ID, http.StatusOK)
	if completed.State != "completed" || completed.CompletionDate == nil ||
		completed.ProductOrderItem[0].State != "completed" {
		t.Fatalf("completed order = %+v", completed)
	}
	if service := getInventoryRecordForOrder(t, h, created.ProductOrderItem[0].Service.ID); recordString(service, "state") != "active" {
		t.Fatalf("provisioned service = %+v", service)
	}
	if resource := getInventoryRecordForOrder(t, h, resourceID); recordString(resource, "state") != "active" {
		t.Fatalf("provisioned resource = %+v", resource)
	}
	again := provisionTMFProductOrder(t, h, created.ID, http.StatusOK)
	if again.State != "completed" {
		t.Fatalf("completed replay = %+v", again)
	}
	var attempts int
	if err := pool.QueryRow(context.Background(), `SELECT attempt_count FROM service_orders WHERE service_order_id = $1::uuid`,
		created.ProductOrderItem[0].ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2 after failure and retry", attempts)
	}
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"state":"cancelled"}`), http.StatusConflict)
}

func TestTMFProductOrderCancelOnlyPatch(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	created := createTMFProductOrderForTest(t, h, "order-cancel",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)
	path := testTMFProductOrderPath + "/" + created.ID

	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"state":"inProgress"}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"name":"not mutable"}`), http.StatusBadRequest)
	w := doTMF(t, h, "PATCH", path, "admin", "", `{"state":"cancelled"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", w.Code, w.Body.String())
	}
	var cancelled tmfOrderTestOrder
	decodeTMF(t, w, &cancelled)
	if cancelled.State != "cancelled" || cancelled.ProductOrderItem[0].State != "cancelled" {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	if service := getInventoryRecordForOrder(t, h, created.ProductOrderItem[0].Service.ID); recordString(service, "state") != "terminated" {
		t.Fatalf("cancelled service = %+v", service)
	}
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"state":"cancelled"}`), http.StatusConflict)
	assertTMFFailing(t, doTMF(t, h, "POST", path+"/provision", "admin", "", ""), http.StatusConflict)
}

func TestTMFOrderListingFiltersAndPagination(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	first := createTMFProductOrderForTest(t, h, "list-order-1",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)
	second := createTMFProductOrderForTest(t, h, "list-order-2",
		tmfProductOrderBody(t, testTenantB, "acc-b", serviceSpecID, ""), http.StatusCreated)
	third := createTMFProductOrderForTest(t, h, "list-order-3",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)
	provisionTMFProductOrder(t, h, second.ID, http.StatusOK)

	w := doTMF(t, h, "GET", testTMFProductOrderPath+"?limit=1&offset=1", "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "3" {
		t.Fatalf("product order page = %d total %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var page []tmfOrderTestOrder
	decodeTMF(t, w, &page)
	if len(page) != 1 || page[0].ID != second.ID {
		t.Fatalf("product order page = %+v", page)
	}
	w = doTMF(t, h, "GET", testTMFProductOrderPath+"?tenantId="+testTenantA+"&accountId=acc-a&state=acknowledged", "admin", "", "")
	var acknowledged []tmfOrderTestOrder
	decodeTMF(t, w, &acknowledged)
	if len(acknowledged) != 2 || acknowledged[0].ID != first.ID || acknowledged[1].ID != third.ID {
		t.Fatalf("filtered product orders = %+v", acknowledged)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath+"?state=pending", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath+"?tenantId=bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath+"?limit=0", "admin", "", ""), http.StatusBadRequest)

	w = doTMF(t, h, "GET", testTMFServiceOrderPath+"?productOrderId="+second.ID+"&state=completed&serviceId="+
		second.ProductOrderItem[0].Service.ID, "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "1" {
		t.Fatalf("service order filter = %d total %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var serviceOrders []tmfOrderTestOrder
	decodeTMF(t, w, &serviceOrders)
	if len(serviceOrders) != 1 || serviceOrders[0].ID != second.ProductOrderItem[0].ID ||
		serviceOrders[0].State != "completed" {
		t.Fatalf("filtered service orders = %+v", serviceOrders)
	}
	w = doTMF(t, h, "GET", testTMFServiceOrderPath+"?limit=2&offset=1", "admin", "", "")
	if w.Header().Get("X-Total-Count") != "3" {
		t.Fatalf("service order total = %q, want 3", w.Header().Get("X-Total-Count"))
	}
	decodeTMF(t, w, &serviceOrders)
	if len(serviceOrders) != 2 {
		t.Fatalf("service order page = %+v", serviceOrders)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath+"?state=pending", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath+"?productOrderId=bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath+"?serviceId=bad", "admin", "", ""), http.StatusBadRequest)
}

func TestTMFOrderLookupAndLegacyCompatibility(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	created := createTMFProductOrderForTest(t, h, "lookup-order",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)

	got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID)
	if got.ID != created.ID {
		t.Fatalf("lookup = %+v", got)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath+"/bad", "admin", "", ""), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath+"/bad", "admin", "", ""), http.StatusBadRequest)
	missing := "00000000-0000-4000-8000-0000000000ff"
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFProductOrderPath+"/"+missing, "admin", "", ""), http.StatusNotFound)
	assertTMFFailing(t, doTMF(t, h, "GET", testTMFServiceOrderPath+"/"+missing, "admin", "", ""), http.StatusNotFound)

	// The same rows remain available through the unchanged legacy contract.
	legacy := getCustomerOrder(t, h, created.ID)
	if legacy.CustomerOrderID != created.ID || legacy.State != "acknowledged" ||
		len(legacy.ServiceOrders) != 1 || legacy.ServiceOrders[0].ServiceOrderID != created.ProductOrderItem[0].ID {
		t.Fatalf("legacy view = %+v", legacy)
	}
	legacyCreated := createCustomerOrder(t, h, customerOrderInput{
		TenantID: testTenantB, AccountID: "acc-b", IdempotencyKey: "legacy-order",
		Items: []orderItemInput{{Name: "Voice service", ServiceSpecificationID: serviceSpecID}},
	}, http.StatusCreated)
	tmfView := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+legacyCreated.CustomerOrderID)
	if tmfView.ID != legacyCreated.CustomerOrderID || tmfView.ProductOrderItem[0].Name != "Voice service" {
		t.Fatalf("TMF view of legacy order = %+v", tmfView)
	}

	// Omitted legacy resource_ids and omitted TMF supportingResource have the
	// same canonical fingerprint, so either surface can replay the other's create.
	replayed := createTMFProductOrderForTest(t, h, "legacy-order",
		tmfProductOrderBody(t, testTenantB, "acc-b", serviceSpecID, ""), http.StatusOK)
	if replayed.ID != legacyCreated.CustomerOrderID {
		t.Fatalf("cross-surface replay = %+v, want %s", replayed, legacyCreated.CustomerOrderID)
	}
}
