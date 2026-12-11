package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"

	mnogatewaypb "omnifoni/mnogateway/gen/mnogatewaypb"
)

// fakeDispatcher records the MNO gateway submissions provisioning makes.
type fakeDispatcher struct {
	mu       sync.Mutex
	calls    []*mnogatewaypb.SubmitOperationRequest
	fnoCalls []*mnogatewaypb.FNOOperationRequest
	err      error
}

func (f *fakeDispatcher) SubmitOperation(_ context.Context, in *mnogatewaypb.SubmitOperationRequest, _ ...grpc.CallOption) (*mnogatewaypb.SubmitOperationResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	return &mnogatewaypb.SubmitOperationResponse{
		Operation: &mnogatewaypb.Operation{RequestId: "fake", State: "queued"}}, nil
}

func (f *fakeDispatcher) SubmitFNOOperation(_ context.Context, in *mnogatewaypb.FNOOperationRequest, _ ...grpc.CallOption) (*mnogatewaypb.FNOOperationResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fnoCalls = append(f.fnoCalls, in)
	if f.err != nil {
		return nil, f.err
	}
	return &mnogatewaypb.FNOOperationResponse{
		Operation: &mnogatewaypb.FNOOperation{RequestId: "fake-fno", State: "queued"}}, nil
}

func (f *fakeDispatcher) fnoSnapshot() []*mnogatewaypb.FNOOperationRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*mnogatewaypb.FNOOperationRequest(nil), f.fnoCalls...)
}

func (f *fakeDispatcher) snapshot() []*mnogatewaypb.SubmitOperationRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*mnogatewaypb.SubmitOperationRequest(nil), f.calls...)
}

func newMobileHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE mobile_resource_events, mobile_resources, service_resources, services,
		 resources, resource_specifications CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

// doJSONKey is doJSON with an Idempotency-Key header.
func doJSONKey(t *testing.T, h http.Handler, method, path, token, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func createMobile(t *testing.T, h http.Handler, specID, tenantID, iccid, key string, want int) mobileResourceJSON {
	t.Helper()
	// A distinct IMSI per ICCID keeps the identifier indexes independent.
	imsi := "65501" + iccid[len(iccid)-10:]
	body := fmt.Sprintf(`{"resource_kind":"sim_card","resource_specification_id":%q,
		"iccid":%q,"imsi":%q,"tenant_id":%q,"mno_code":"mtn"}`, specID, iccid, imsi, tenantID)
	w := doJSONKey(t, h, "POST", "/mobile-resources", "admin", key, body)
	if w.Code != want {
		t.Fatalf("create mobile = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return mobileResourceJSON{}
	}
	var record mobileResourceJSON
	if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestMobileResourceLifecycle(t *testing.T) {
	h := newMobileHandler(t)
	resourceSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"SIM card"}`)
	resourceSpecID := recordString(resourceSpec, "resource_specification_id")
	activateInventory(t, h, "/resource-specifications/"+resourceSpecID)

	if w := doJSONKey(t, h, "POST", "/mobile-resources", "", "k0", `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous create = %d, want 401", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/mobile-resources", "reseller", "k0", `{}`); w.Code != http.StatusForbidden {
		t.Fatalf("reseller create = %d, want 403", w.Code)
	}
	body := fmt.Sprintf(`{"resource_kind":"sim_card","resource_specification_id":%q,
		"iccid":"8927000000000000001","imsi":"655010000000001","tenant_id":%q}`, resourceSpecID, testTenantA)
	if w := doJSONKey(t, h, "POST", "/mobile-resources", "admin", "", body); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key = %d, want 400", w.Code)
	}

	created := createMobile(t, h, resourceSpecID, testTenantA, "8927000000000000001", "sim-1", http.StatusCreated)
	if created.LifecycleState != "available" || created.ResourceKind != "sim_card" || created.TenantID != testTenantA {
		t.Fatalf("created: %+v", created)
	}
	replayed := createMobile(t, h, resourceSpecID, testTenantA, "8927000000000000001", "sim-1", http.StatusOK)
	if replayed.ResourceID != created.ResourceID {
		t.Fatal("replay returned a different resource")
	}
	if w := doJSONKey(t, h, "POST", "/mobile-resources", "admin", "sim-1", strings.Replace(body, "8927000000000000001", "8927000000000000009", 1)); w.Code != http.StatusConflict {
		t.Fatalf("changed payload = %d, want 409", w.Code)
	}
	// A second key cannot reallocate the same ICCID.
	if w := doJSONKey(t, h, "POST", "/mobile-resources", "admin", "sim-2", body); w.Code != http.StatusConflict {
		t.Fatalf("duplicate iccid = %d, want 409: %s", w.Code, w.Body.String())
	}

	patch := func(body string, want int) mobileResourceJSON {
		t.Helper()
		w := doJSON(t, h, "PATCH", "/mobile-resources/"+created.ResourceID, "admin", body)
		if w.Code != want {
			t.Fatalf("patch %s = %d, want %d: %s", body, w.Code, want, w.Body.String())
		}
		if want != http.StatusOK {
			return mobileResourceJSON{}
		}
		var record mobileResourceJSON
		if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		return record
	}
	for _, state := range []string{"reserved", "rica_pending", "active"} {
		if got := patch(`{"lifecycle_state":"`+state+`"}`, http.StatusOK); got.LifecycleState != state {
			t.Fatalf("lifecycle = %s, want %s", got.LifecycleState, state)
		}
	}
	// SID summary follows the detailed lifecycle.
	w := doJSON(t, h, "GET", "/resources/"+created.ResourceID, "admin", "")
	var resource inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &resource); err != nil {
		t.Fatal(err)
	}
	if recordString(resource, "state") != "active" {
		t.Fatalf("resources.state = %q, want active", recordString(resource, "state"))
	}
	patch(`{"lifecycle_state":"available"}`, http.StatusConflict)
	patch(`{"port_in_status":"requested"}`, http.StatusOK)
	patch(`{"port_in_status":"ported"}`, http.StatusConflict)
	patch(`{"port_in_status":"in_progress"}`, http.StatusOK)
	patch(`{"lifecycle_state":"retired"}`, http.StatusOK)
	patch(`{"lifecycle_state":"active"}`, http.StatusConflict)

	w = doJSON(t, h, "GET", "/mobile-resources/"+created.ResourceID+"/events", "admin", "")
	var events []mobileResourceEventJSON
	if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	if len(events) < 6 || events[0].FromState != nil || events[0].ToState != "available" {
		t.Fatalf("events: %+v", events)
	}

	w = doJSON(t, h, "GET", "/mobile-resources?lifecycle_state=retired&tenant_id="+testTenantA, "admin", "")
	var list []mobileResourceJSON
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ResourceID != created.ResourceID {
		t.Fatalf("filtered list: %+v", list)
	}
}

func TestMobileOrderRICAGate(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	h := newOrderHandlerWith(t, WithMNOGateway(dispatcher))
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	resourceSpec := createInventoryRecord(t, h, "/resource-specifications", `{"name":"MSISDN"}`)
	mobileSpecID := recordString(resourceSpec, "resource_specification_id")
	activateInventory(t, h, "/resource-specifications/"+mobileSpecID)

	iccid := 0
	newMobile := func() string {
		iccid++
		return createMobile(t, h, mobileSpecID, testTenantA,
			fmt.Sprintf("89270000000000000%02d", iccid), fmt.Sprintf("m-%d", iccid),
			http.StatusCreated).ResourceID
	}
	orderFor := func(resourceID, party, key string) customerOrderInput {
		return customerOrderInput{TenantID: testTenantA, AccountID: "acc-a",
			CustomerPartyID: party, IdempotencyKey: key,
			Items: []orderItemInput{{Name: "Mobile line", ServiceSpecificationID: serviceSpecID,
				ResourceIDs: []string{resourceID}}}}
	}

	// Missing party fails closed before anything is created.
	if w := doJSON(t, h, "POST", "/customer-orders", "admin", mustJSON(t,
		orderFor(newMobile(), "", "mobile-no-party"))); w.Code != http.StatusBadRequest {
		t.Fatalf("missing party = %d, want 400", w.Code)
	}
	// Verified but expired RICA is refused.
	if w := doJSON(t, h, "POST", "/customer-orders", "admin", mustJSON(t,
		orderFor(newMobile(), testExpiredPartyID, "mobile-expired"))); w.Code != http.StatusForbidden {
		t.Fatalf("expired rica = %d, want 403: %s", w.Code, w.Body.String())
	}

	resourceID := newMobile()
	created := createCustomerOrder(t, h, orderFor(resourceID, testPartyID, "mobile-ok"), http.StatusCreated)
	if created.RICAVerificationID == nil || created.RICAExpiresAt == nil {
		t.Fatalf("order did not snapshot rica: %+v", created)
	}
	provisioned := provisionOrder(t, h, created.CustomerOrderID, http.StatusOK)
	if provisioned.State != "completed" {
		t.Fatalf("provisioned order: %+v", provisioned)
	}
	w := doJSON(t, h, "GET", "/mobile-resources/"+resourceID, "admin", "")
	var mobile mobileResourceJSON
	if err := json.Unmarshal(w.Body.Bytes(), &mobile); err != nil {
		t.Fatal(err)
	}
	if mobile.LifecycleState != "active" || mobile.ServiceID == nil {
		t.Fatalf("mobile after provisioning: %+v", mobile)
	}
	calls := dispatcher.snapshot()
	if len(calls) != 1 || calls[0].GetOperation() != "activate_subscriber" ||
		calls[0].GetMnoCode() != "mtn" || !strings.HasPrefix(calls[0].GetIdempotencyKey(), "activate:") {
		t.Fatalf("dispatched: %+v", calls)
	}

	// An accepted order whose verification expires before provisioning fails
	// closed at activation instead of activating the SIM.
	lateID := newMobile()
	late := createCustomerOrder(t, h, orderFor(lateID, testPartyID, "mobile-late"), http.StatusCreated)
	if _, err := pool.Exec(context.Background(),
		`UPDATE customer_orders SET rica_expires_at = now() - interval '1 hour' WHERE customer_order_id = $1::uuid`,
		late.CustomerOrderID); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "POST", "/customer-orders/"+late.CustomerOrderID+"/provision", "admin", ""); w.Code != http.StatusConflict {
		t.Fatalf("late provisioning = %d, want 409: %s", w.Code, w.Body.String())
	}
	failed := getCustomerOrder(t, h, late.CustomerOrderID)
	if failed.State != "failed" || len(failed.ServiceOrders) != 1 ||
		failed.ServiceOrders[0].LastError == nil || *failed.ServiceOrders[0].LastError != "rica_unverified" {
		t.Fatalf("failed order: %+v", failed)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
