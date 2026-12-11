package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func newOrderHandler(t *testing.T) http.Handler {
	t.Helper()
	return newOrderHandlerWith(t)
}

func newOrderHandlerWith(t *testing.T, opts ...HTTPOption) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE order_events, service_order_resources, service_orders, customer_orders,
		 service_resources, services, resources, product_offerings,
		 resource_specifications, service_specifications, product_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL, opts...)
}

func createCustomerOrder(t *testing.T, h http.Handler, req customerOrderInput, want int) customerOrderJSON {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, h, "POST", "/customer-orders", "admin", string(body))
	if w.Code != want {
		t.Fatalf("create customer order = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return customerOrderJSON{}
	}
	var order customerOrderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &order); err != nil {
		t.Fatal(err)
	}
	return order
}

func getCustomerOrder(t *testing.T, h http.Handler, id string) customerOrderJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/customer-orders/"+id, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get customer order = %d: %s", w.Code, w.Body.String())
	}
	var order customerOrderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &order); err != nil {
		t.Fatal(err)
	}
	return order
}

func provisionOrder(t *testing.T, h http.Handler, id string, want int) customerOrderJSON {
	t.Helper()
	w := doJSON(t, h, "POST", "/customer-orders/"+id+"/provision", "admin", "")
	if w.Code != want {
		t.Fatalf("provision order = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusOK {
		return customerOrderJSON{}
	}
	var order customerOrderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &order); err != nil {
		t.Fatal(err)
	}
	return order
}

func orderEvents(t *testing.T, h http.Handler, id string) []orderEventJSON {
	t.Helper()
	w := doJSON(t, h, "GET", "/customer-orders/"+id+"/events", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("order events = %d: %s", w.Code, w.Body.String())
	}
	var events []orderEventJSON
	if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	return events
}

func eventStates(events []orderEventJSON) string {
	out := ""
	for i, event := range events {
		if i > 0 {
			out += ","
		}
		out += event.ToState
	}
	return out
}

func TestCustomerOrderIdempotencyAndProvision(t *testing.T) {
	h := newOrderHandler(t)
	offeringID, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resourceOne := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Order SBC one","resource_specification_id":%q}`, resourceSpecID))
	resourceTwo := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Order SBC two","resource_specification_id":%q}`, resourceSpecID))
	resourceOneID := recordString(resourceOne, "resource_id")
	resourceTwoID := recordString(resourceTwo, "resource_id")
	req := customerOrderInput{TenantID: testTenantA, AccountID: "acc-a", IdempotencyKey: "order-1",
		Items: []orderItemInput{
			{Name: "Voice one", ServiceSpecificationID: serviceSpecID, ProductOfferingID: offeringID, ResourceIDs: []string{resourceOneID}},
			{Name: "Voice two", ServiceSpecificationID: serviceSpecID, ResourceIDs: []string{resourceTwoID}},
		}}
	if w := doJSON(t, h, "POST", "/customer-orders", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous order = %d, want 401", w.Code)
	}
	if w := doJSON(t, h, "POST", "/customer-orders", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller order = %d, want 403", w.Code)
	}

	created := createCustomerOrder(t, h, req, http.StatusCreated)
	if created.State != "acknowledged" || len(created.ServiceOrders) != 2 {
		t.Fatalf("created order: %+v", created)
	}
	for _, serviceOrder := range created.ServiceOrders {
		if serviceOrder.State != "pending" || serviceOrder.AttemptCount != 0 {
			t.Fatalf("pending service order: %+v", serviceOrder)
		}
		service := getInventoryRecordForOrder(t, h, serviceOrder.ServiceID)
		if recordString(service, "state") != "pending" {
			t.Fatalf("order created non-pending service: %+v", service)
		}
	}

	replayed := createCustomerOrder(t, h, req, http.StatusOK)
	if replayed.CustomerOrderID != created.CustomerOrderID {
		t.Fatalf("idempotent replay created another order: %+v", replayed)
	}
	var serviceCount int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM services`).Scan(&serviceCount); err != nil || serviceCount != 2 {
		t.Fatalf("idempotent replay services = %d, %v", serviceCount, err)
	}
	conflict := req
	conflict.Items = append([]orderItemInput(nil), req.Items...)
	conflict.Items[0].Name = "different payload"
	createCustomerOrder(t, h, conflict, http.StatusConflict)
	badAccount := req
	badAccount.AccountID = "acc-missing"
	badAccount.IdempotencyKey = "bad-account"
	createCustomerOrder(t, h, badAccount, http.StatusBadRequest)

	completed := provisionOrder(t, h, created.CustomerOrderID, http.StatusOK)
	if completed.State != "completed" {
		t.Fatalf("completed order: %+v", completed)
	}
	for _, serviceOrder := range completed.ServiceOrders {
		if serviceOrder.State != "completed" || serviceOrder.AttemptCount != 1 {
			t.Fatalf("completed service order: %+v", serviceOrder)
		}
		service := getInventoryRecordForOrder(t, h, serviceOrder.ServiceID)
		if recordString(service, "state") != "active" {
			t.Fatalf("provisioned service: %+v", service)
		}
		links := listInventoryRecords(t, h, "/services/"+serviceOrder.ServiceID+"/resources")
		if len(links) != 1 || recordString(links[0], "relationship_role") != "primary" {
			t.Fatalf("provisioned links: %+v", links)
		}
	}
	for _, resourceID := range []string{resourceOneID, resourceTwoID} {
		if got := listInventoryRecords(t, h, "/resources?state=active"); len(got) != 2 {
			t.Fatalf("active resources: %+v", got)
		}
		resource := getInventoryRecordForOrder(t, h, resourceID)
		if recordString(resource, "state") != "active" {
			t.Fatalf("provisioned resource %s: %+v", resourceID, resource)
		}
	}
	if got := eventStates(orderEvents(t, h, created.CustomerOrderID)); got != "acknowledged,in_progress,completed" {
		t.Fatalf("completion events = %s", got)
	}

	// Completed provisioning and create replays are read-only, even after the
	// original specification has since retired.
	again := provisionOrder(t, h, created.CustomerOrderID, http.StatusOK)
	for _, serviceOrder := range again.ServiceOrders {
		if serviceOrder.AttemptCount != 1 {
			t.Fatalf("completed replay incremented attempts: %+v", serviceOrder)
		}
	}
	patchInventoryRecord(t, h, "/service-specifications/"+serviceSpecID, `{"state":"retired"}`, http.StatusOK)
	if got := createCustomerOrder(t, h, req, http.StatusOK); got.CustomerOrderID != created.CustomerOrderID {
		t.Fatalf("post-retirement replay: %+v", got)
	}
	if got := listCustomerOrdersForTest(t, h, "/customer-orders?tenant_id="+testTenantA+"&account_id=acc-a&state=completed"); len(got) != 1 {
		t.Fatalf("order filters: %+v", got)
	}
	if w := doJSON(t, h, "GET", "/service-orders/"+created.ServiceOrders[0].ServiceOrderID, "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("get service order = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/customer-orders/"+created.CustomerOrderID+"/cancel", "admin", ""); w.Code != http.StatusConflict {
		t.Fatalf("cancel completed = %d, want 409", w.Code)
	}
}

func getInventoryRecordForOrder(t *testing.T, h http.Handler, id string) inventoryRecord {
	t.Helper()
	for _, path := range []string{"/services/", "/resources/"} {
		w := doJSON(t, h, "GET", path+id, "admin", "")
		if w.Code == http.StatusOK {
			var record inventoryRecord
			if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			return record
		}
	}
	t.Fatalf("inventory %s not found", id)
	return nil
}

func listCustomerOrdersForTest(t *testing.T, h http.Handler, path string) []customerOrderJSON {
	t.Helper()
	w := doJSON(t, h, "GET", path, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list customer orders = %d: %s", w.Code, w.Body.String())
	}
	var orders []customerOrderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &orders); err != nil {
		t.Fatal(err)
	}
	return orders
}

func TestCustomerOrderFailureRetryAndCancel(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	available := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"First item available","resource_specification_id":%q}`, resourceSpecID))
	availableID := recordString(available, "resource_id")
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Reserved elsewhere","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	req := customerOrderInput{TenantID: testTenantA, AccountID: "acc-a", IdempotencyKey: "retry-order",
		Items: []orderItemInput{
			{Name: "First voice", ServiceSpecificationID: serviceSpecID, ResourceIDs: []string{availableID}},
			{Name: "Retry voice", ServiceSpecificationID: serviceSpecID, ResourceIDs: []string{resourceID}},
		}}
	created := createCustomerOrder(t, h, req, http.StatusCreated)

	provisionOrder(t, h, created.CustomerOrderID, http.StatusConflict)
	failed := getCustomerOrder(t, h, created.CustomerOrderID)
	if failed.State != "failed" || len(failed.ServiceOrders) != 2 {
		t.Fatalf("failed order: %+v", failed)
	}
	for _, serviceOrder := range failed.ServiceOrders {
		if serviceOrder.State != "failed" || serviceOrder.AttemptCount != 1 || serviceOrder.LastError == nil {
			t.Fatalf("failed service order: %+v", serviceOrder)
		}
		if service := getInventoryRecordForOrder(t, h, serviceOrder.ServiceID); recordString(service, "state") != "pending" {
			t.Fatalf("failed provisioning changed service: %+v", service)
		}
		if links := listInventoryRecords(t, h, "/services/"+serviceOrder.ServiceID+"/resources"); len(links) != 0 {
			t.Fatalf("failed provisioning left links: %+v", links)
		}
	}
	if first := getInventoryRecordForOrder(t, h, availableID); recordString(first, "state") != "available" {
		t.Fatalf("second-item failure activated first-item resource: %+v", first)
	}
	if resource := getInventoryRecordForOrder(t, h, resourceID); recordString(resource, "state") != "reserved" {
		t.Fatalf("failed provisioning changed resource: %+v", resource)
	}
	if got := eventStates(orderEvents(t, h, created.CustomerOrderID)); got != "acknowledged,in_progress,failed" {
		t.Fatalf("failure events = %s", got)
	}

	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"available"}`, http.StatusOK)
	completed := provisionOrder(t, h, created.CustomerOrderID, http.StatusOK)
	if completed.State != "completed" {
		t.Fatalf("retry order: %+v", completed)
	}
	for _, serviceOrder := range completed.ServiceOrders {
		if serviceOrder.AttemptCount != 2 || serviceOrder.State != "completed" {
			t.Fatalf("retry service order: %+v", serviceOrder)
		}
	}
	if first := getInventoryRecordForOrder(t, h, availableID); recordString(first, "state") != "active" {
		t.Fatalf("retry did not activate first-item resource: %+v", first)
	}
	if got := eventStates(orderEvents(t, h, created.CustomerOrderID)); got != "acknowledged,in_progress,failed,in_progress,completed" {
		t.Fatalf("retry events = %s", got)
	}

	cancelReq := customerOrderInput{TenantID: testTenantB, AccountID: "acc-b", IdempotencyKey: "cancel-order",
		Items: []orderItemInput{{Name: "Cancel voice", ServiceSpecificationID: serviceSpecID}}}
	cancelOrder := createCustomerOrder(t, h, cancelReq, http.StatusCreated)
	w := doJSON(t, h, "POST", "/customer-orders/"+cancelOrder.CustomerOrderID+"/cancel", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", w.Code, w.Body.String())
	}
	cancelled := getCustomerOrder(t, h, cancelOrder.CustomerOrderID)
	if cancelled.State != "cancelled" || cancelled.ServiceOrders[0].State != "cancelled" {
		t.Fatalf("cancelled order: %+v", cancelled)
	}
	if service := getInventoryRecordForOrder(t, h, cancelled.ServiceOrders[0].ServiceID); recordString(service, "state") != "terminated" {
		t.Fatalf("cancelled service: %+v", service)
	}
	if got := eventStates(orderEvents(t, h, cancelOrder.CustomerOrderID)); got != "acknowledged,cancelled" {
		t.Fatalf("cancel events = %s", got)
	}
	provisionOrder(t, h, cancelOrder.CustomerOrderID, http.StatusConflict)
	if w := doJSON(t, h, "POST", "/customer-orders/"+cancelOrder.CustomerOrderID+"/cancel", "admin", ""); w.Code != http.StatusConflict {
		t.Fatalf("second cancel = %d, want 409", w.Code)
	}

	// Missing resource IDs are accepted into the request and fail atomically at
	// provisioning rather than at order creation.
	missingReq := customerOrderInput{
		TenantID: testTenantA, AccountID: "acc-a", IdempotencyKey: "missing-resource",
		Items: []orderItemInput{
			{
				Name: "Missing resource", ServiceSpecificationID: serviceSpecID,
				ResourceIDs: []string{"00000000-0000-4000-8000-000000000001"},
			},
		},
	}
	missing := createCustomerOrder(t, h, missingReq, http.StatusCreated)
	provisionOrder(t, h, missing.CustomerOrderID, http.StatusConflict)
	if got := getCustomerOrder(t, h, missing.CustomerOrderID); got.State != "failed" {
		t.Fatalf("missing-resource order: %+v", got)
	}
}
