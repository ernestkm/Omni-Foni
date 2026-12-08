package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// tmfCall is call() with the extra header surface TMF needs (Idempotency-Key).
func tmfCall(t *testing.T, h http.Handler, method, path, token string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func tmfBootstrap(t *testing.T, h http.Handler, tenantName, email string) (string, string) {
	t.Helper()
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": tenantName, "email": email, "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		TenantID     string `json:"tenant_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	return boot.TenantID, boot.SessionToken
}

func tmfUserToken(t *testing.T, h http.Handler, adminToken, tenantID, email, role string) string {
	t.Helper()
	rec := call(t, h, "POST", "/users", adminToken, map[string]any{
		"tenant_id": tenantID, "email": email, "password": "password123", "role": role})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s %d: %s", role, rec.Code, rec.Body)
	}
	var created struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &created)
	return created.SessionToken
}

type tmfPeriodBody struct {
	StartDateTime *time.Time `json:"startDateTime"`
	EndDateTime   *time.Time `json:"endDateTime"`
}

type tmfPartyBody struct {
	ID       string        `json:"id"`
	Href     string        `json:"href"`
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	ValidFor tmfPeriodBody `json:"validFor"`
	Type     string        `json:"@type"`
}

type tmfCustomerBody struct {
	ID           string        `json:"id"`
	Href         string        `json:"href"`
	Name         string        `json:"name"`
	Status       string        `json:"status"`
	ValidFor     tmfPeriodBody `json:"validFor"`
	EngagedParty struct {
		ID   string `json:"id"`
		Href string `json:"href"`
		Name string `json:"name"`
		Type string `json:"@type"`
	} `json:"engagedParty"`
	Accounts []struct {
		ID       string        `json:"id"`
		Name     string        `json:"name"`
		Status   string        `json:"status"`
		ValidFor tmfPeriodBody `json:"validFor"`
		Type     string        `json:"@type"`
	} `json:"accounts"`
	Type string `json:"@type"`
}

type tmfErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Type    string `json:"@type"`
}

func createTMFParty(t *testing.T, h http.Handler, token, tenantID, kind, key, name string) tmfPartyBody {
	t.Helper()
	path := "/tmf-api/party/v5/" + kind
	if tenantID != "" {
		path += "?tenant_id=" + tenantID
	}
	rec := tmfCall(t, h, "POST", path, token,
		map[string]any{"name": name}, map[string]string{"Idempotency-Key": key})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s %d: %s", kind, rec.Code, rec.Body)
	}
	var party tmfPartyBody
	decode(t, rec, &party)
	return party
}

func createTMFCustomer(t *testing.T, h http.Handler, token, tenantID, key, name, engagedType string) tmfCustomerBody {
	t.Helper()
	body := map[string]any{"name": name}
	if engagedType != "" {
		body["engagedParty"] = map[string]any{"@type": engagedType}
	}
	path := "/tmf-api/customer/v5/customer"
	if tenantID != "" {
		path += "?tenant_id=" + tenantID
	}
	rec := tmfCall(t, h, "POST", path, token,
		body, map[string]string{"Idempotency-Key": key})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create customer %d: %s", rec.Code, rec.Body)
	}
	var customer tmfCustomerBody
	decode(t, rec, &customer)
	return customer
}

// TestTMFPartyTypeIsolation: an Individual is invisible to the Organization
// endpoints and vice versa, on both read and patch.
func TestTMFPartyTypeIsolation(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")

	individual := createTMFParty(t, h, admin, tenantID, "individual", "iso-1", "Ada Lovelace")
	if individual.Type != "Individual" || individual.Status != "active" ||
		individual.Href != "/tmf-api/party/v5/individual/"+individual.ID {
		t.Fatalf("individual body: %+v", individual)
	}

	if rec := call(t, h, "GET", "/tmf-api/party/v5/organization/"+individual.ID, admin, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("org read of individual: %d, want 404", rec.Code)
	}
	if rec := tmfCall(t, h, "PATCH", "/tmf-api/party/v5/organization/"+individual.ID, admin,
		map[string]any{"name": "nope"}, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("org patch of individual: %d, want 404", rec.Code)
	}

	rec := call(t, h, "GET", "/tmf-api/party/v5/organization?tenant_id="+tenantID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list orgs %d: %s", rec.Code, rec.Body)
	}
	var orgs []tmfPartyBody
	decode(t, rec, &orgs)
	if len(orgs) != 0 {
		t.Fatalf("organization list leaked individuals: %+v", orgs)
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual/"+individual.ID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("individual read %d: %s", rec.Code, rec.Body)
	}
}

// TestTMFCustomerEmbedsPartyAndAccounts: the customer ID is the role ID, the
// engaged party keeps its SID kind, and billing accounts ride along.
func TestTMFCustomerEmbedsPartyAndAccounts(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")

	customer := createTMFCustomer(t, h, admin, tenantID, "cust-1", "Initech", "Organization")
	if customer.Type != "Customer" || customer.Status != "active" ||
		customer.Href != "/tmf-api/customer/v5/customer/"+customer.ID {
		t.Fatalf("customer body: %+v", customer)
	}
	if customer.EngagedParty.Type != "Organization" || customer.EngagedParty.Name != "Initech" ||
		customer.EngagedParty.ID == "" {
		t.Fatalf("engaged party: %+v", customer.EngagedParty)
	}
	if customer.Accounts == nil || len(customer.Accounts) != 0 {
		t.Fatalf("accounts should be an empty array, got %#v", customer.Accounts)
	}

	rec := call(t, h, "POST", "/billing-accounts", admin, map[string]any{
		"tenant_id": tenantID, "party_id": customer.EngagedParty.ID, "name": "Initech main"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("billing account %d: %s", rec.Code, rec.Body)
	}

	rec = call(t, h, "GET", "/tmf-api/customer/v5/customer/"+customer.ID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("customer read %d: %s", rec.Code, rec.Body)
	}
	var got tmfCustomerBody
	decode(t, rec, &got)
	if len(got.Accounts) != 1 || got.Accounts[0].Name != "Initech main" ||
		got.Accounts[0].Status != "active" || got.Accounts[0].Type != "BillingAccount" {
		t.Fatalf("accounts: %+v", got.Accounts)
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/organization/"+customer.EngagedParty.ID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("engaged party is not an organization: %d %s", rec.Code, rec.Body)
	}
}

// TestTMFIdempotency covers the required key, the 200 replay, the 409 payload
// conflict, and the cross-kind conflict.
func TestTMFIdempotency(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")

	if rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Ada"}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key: %d, want 400", rec.Code)
	}
	if rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Ada"}, map[string]string{"Idempotency-Key": strings.Repeat("k", 201)}); rec.Code != http.StatusBadRequest {
		t.Fatalf("overlong key: %d, want 400", rec.Code)
	}

	first := createTMFParty(t, h, admin, tenantID, "individual", "dup-1", "Ada")

	rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Ada"}, map[string]string{"Idempotency-Key": "dup-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("replay: %d, want 200 (%s)", rec.Code, rec.Body)
	}
	var replay tmfPartyBody
	decode(t, rec, &replay)
	if replay.ID != first.ID {
		t.Fatalf("replay id = %s, want %s", replay.ID, first.ID)
	}

	rec = tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Grace"}, map[string]string{"Idempotency-Key": "dup-1"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("changed payload: %d, want 409", rec.Code)
	}

	// Same key, same name, different party kind is a different operation.
	rec = tmfCall(t, h, "POST", "/tmf-api/party/v5/organization?tenant_id="+tenantID, admin,
		map[string]any{"name": "Ada"}, map[string]string{"Idempotency-Key": "dup-1"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("cross-kind key reuse: %d, want 409", rec.Code)
	}

	var count int
	if err := pool.QueryRow(t.Context(),
		`SELECT count(*) FROM parties WHERE display_name = 'Ada'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("parties named Ada = %d, want 1", count)
	}
}

// TestTMFIdempotencyConcurrent: the DB unique index, not a read-then-write
// check, arbitrates concurrent identical requests.
func TestTMFIdempotencyConcurrent(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")

	const workers = 6
	codes := make([]int, workers)
	ids := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
				map[string]any{"name": "Race"}, map[string]string{"Idempotency-Key": "race-1"})
			codes[i] = rec.Code
			var body tmfPartyBody
			if rec.Code == http.StatusCreated || rec.Code == http.StatusOK {
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				ids[i] = body.ID
			}
		}(i)
	}
	wg.Wait()

	created, replayed := 0, 0
	for i, code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
			replayed++
		default:
			t.Fatalf("worker %d: %d", i, code)
		}
		if ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("worker %d id = %q, want %q", i, ids[i], ids[0])
		}
	}
	if created != 1 || replayed != workers-1 {
		t.Fatalf("created=%d replayed=%d, want 1/%d", created, replayed, workers-1)
	}
	var count int
	if err := pool.QueryRow(t.Context(),
		`SELECT count(*) FROM parties WHERE idempotency_key = 'race-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows for race-1 = %d, want 1", count)
	}
}

// TestTMFTenantScoping: resellers are pinned to their own tenant and plain
// users are rejected, matching the SID management surface.
func TestTMFTenantScoping(t *testing.T) {
	h, _ := newServer(t)
	tenantA, admin := tmfBootstrap(t, h, "a", "root@a.example")
	resellerA := tmfUserToken(t, h, admin, tenantA, "res@a.example", "reseller")
	plainUser := tmfUserToken(t, h, admin, tenantA, "user@a.example", "user")

	rec := call(t, h, "POST", "/tenants", admin, map[string]any{"name": "b"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tenant b %d: %s", rec.Code, rec.Body)
	}
	var tenantB struct {
		TenantID string `json:"tenant_id"`
	}
	decode(t, rec, &tenantB)
	resellerB := tmfUserToken(t, h, admin, tenantB.TenantID, "res@b.example", "reseller")

	inA := createTMFParty(t, h, admin, tenantA, "individual", "scope-a", "Tenant A person")

	// A reseller of tenant B asking for tenant A still writes tenant B.
	rec = tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantA, resellerB,
		map[string]any{"name": "Reseller person"}, map[string]string{"Idempotency-Key": "scope-b"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("reseller create %d: %s", rec.Code, rec.Body)
	}
	var resellerParty tmfPartyBody
	decode(t, rec, &resellerParty)

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual", admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin tenant-less list %d: %s", rec.Code, rec.Body)
	}
	var all []tmfPartyBody
	decode(t, rec, &all)
	if len(all) != 2 {
		t.Fatalf("admin list = %+v, want 2 parties", all)
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual?tenant_id="+tenantB.TenantID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin tenant B list %d: %s", rec.Code, rec.Body)
	}
	var tenantBPersons []tmfPartyBody
	decode(t, rec, &tenantBPersons)
	if len(tenantBPersons) != 1 || tenantBPersons[0].ID != resellerParty.ID {
		t.Fatalf("tenant B list: %+v", tenantBPersons)
	}

	// Tenant A's reseller sees tenant A parties only and 404s on tenant B's.
	rec = call(t, h, "GET", "/tmf-api/party/v5/individual", resellerA, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reseller list %d: %s", rec.Code, rec.Body)
	}
	var resellerList []tmfPartyBody
	decode(t, rec, &resellerList)
	if len(resellerList) != 1 || resellerList[0].ID != inA.ID {
		t.Fatalf("reseller A list: %+v", resellerList)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual/"+resellerParty.ID, resellerA, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant read: %d, want 404", rec.Code)
	}

	if rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual", plainUser,
		map[string]any{"name": "Nope"}, map[string]string{"Idempotency-Key": "plain-1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user create: %d, want 403", rec.Code)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual", plainUser, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user list: %d, want 403", rec.Code)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual/"+inA.ID, plainUser, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user read: %d, want 403", rec.Code)
	}
}

// TestTMFCustomerTenantIsolation: a customer role from another tenant is a
// 404, not a 403, so IDs do not leak existence.
func TestTMFCustomerTenantIsolation(t *testing.T) {
	h, _ := newServer(t)
	tenantA, admin := tmfBootstrap(t, h, "a", "root@a.example")
	resellerA := tmfUserToken(t, h, admin, tenantA, "res@a.example", "reseller")
	customer := createTMFCustomer(t, h, admin, tenantA, "cust-iso", "Tenant A customer", "")

	if rec := call(t, h, "GET", "/tmf-api/customer/v5/customer/"+customer.ID, resellerA, nil); rec.Code != http.StatusOK {
		t.Fatalf("reseller read own customer %d: %s", rec.Code, rec.Body)
	}

	rec := call(t, h, "POST", "/tenants", admin, map[string]any{"name": "b"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant b %d: %s", rec.Code, rec.Body)
	}
	var tenantB struct {
		TenantID string `json:"tenant_id"`
	}
	decode(t, rec, &tenantB)
	resellerB := tmfUserToken(t, h, admin, tenantB.TenantID, "res@b.example", "reseller")

	if rec := call(t, h, "GET", "/tmf-api/customer/v5/customer/"+customer.ID, resellerB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant customer read: %d, want 404", rec.Code)
	}
	if rec := tmfCall(t, h, "PATCH", "/tmf-api/customer/v5/customer/"+customer.ID, resellerB,
		map[string]any{"name": "hijack"}, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant customer patch: %d, want 404", rec.Code)
	}
}

// TestTMFPaginationAndNameFilter pins offset/limit, X-Total-Count, and the
// exact-name filter.
func TestTMFPaginationAndNameFilter(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")
	for i, name := range []string{"One", "Two", "Three"} {
		createTMFParty(t, h, admin, tenantID, "individual", "page-"+string(rune('a'+i)), name)
	}

	rec := call(t, h, "GET", "/tmf-api/party/v5/individual?offset=1&limit=2", admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("page %d: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("X-Total-Count"); got != "3" {
		t.Fatalf("X-Total-Count = %q, want 3", got)
	}
	var page []tmfPartyBody
	decode(t, rec, &page)
	if len(page) != 2 {
		t.Fatalf("page size = %d, want 2", len(page))
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual?name=Two", admin, nil)
	var filtered []tmfPartyBody
	decode(t, rec, &filtered)
	if len(filtered) != 1 || filtered[0].Name != "Two" {
		t.Fatalf("name filter: %+v", filtered)
	}

	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual?limit=0", admin, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("limit=0: %d, want 400", rec.Code)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual?limit=1001", admin, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("limit=1001: %d, want 400", rec.Code)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual?offset=-1", admin, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("offset=-1: %d, want 400", rec.Code)
	}
	if rec := call(t, h, "GET", "/tmf-api/party/v5/individual?tenant_id=nope", admin, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tenant_id: %d, want 400", rec.Code)
	}
}

// TestTMFPatchValidationAndSemantics: empty patches, empty names and inverted
// windows are rejected; name-only keeps the window; a validFor replaces it.
func TestTMFPatchValidationAndSemantics(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")
	party := createTMFParty(t, h, admin, tenantID, "individual", "patch-1", "Before")

	path := "/tmf-api/party/v5/individual/" + party.ID
	if rec := tmfCall(t, h, "PATCH", path, admin, map[string]any{}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty patch: %d, want 400", rec.Code)
	}
	if rec := tmfCall(t, h, "PATCH", path, admin, map[string]any{"name": "   "}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank name: %d, want 400", rec.Code)
	}
	rec := tmfCall(t, h, "PATCH", path, admin, map[string]any{
		"validFor": map[string]any{
			"startDateTime": "2026-01-02T00:00:00Z",
			"endDateTime":   "2026-01-01T00:00:00Z",
		}}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("inverted window: %d, want 400", rec.Code)
	}
	if rec := tmfCall(t, h, "PATCH", "/tmf-api/party/v5/individual/not-a-uuid", admin,
		map[string]any{"name": "x"}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad id: %d, want 400", rec.Code)
	}

	rec = tmfCall(t, h, "PATCH", path, admin, map[string]any{"name": "After"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename %d: %s", rec.Code, rec.Body)
	}
	var renamed tmfPartyBody
	decode(t, rec, &renamed)
	if renamed.Name != "After" || renamed.ValidFor.StartDateTime == nil ||
		!renamed.ValidFor.StartDateTime.Equal(*party.ValidFor.StartDateTime) {
		t.Fatalf("name-only patch changed the window: %+v", renamed)
	}

	rec = tmfCall(t, h, "PATCH", path, admin, map[string]any{
		"validFor": map[string]any{"startDateTime": "2030-01-01T00:00:00Z"}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("window patch %d: %s", rec.Code, rec.Body)
	}
	var future tmfPartyBody
	decode(t, rec, &future)
	if future.Status != "initialized" || future.ValidFor.EndDateTime != nil {
		t.Fatalf("future window: %+v", future)
	}
}

// TestTMFValidForStatus: status is derived from the window at response time.
func TestTMFValidForStatus(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")

	future := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	rec := tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Future", "validFor": map[string]any{"startDateTime": future}},
		map[string]string{"Idempotency-Key": "future-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("future create %d: %s", rec.Code, rec.Body)
	}
	var initialized tmfPartyBody
	decode(t, rec, &initialized)
	if initialized.Status != "initialized" {
		t.Fatalf("status = %q, want initialized", initialized.Status)
	}

	start := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	end := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	rec = tmfCall(t, h, "POST", "/tmf-api/party/v5/individual?tenant_id="+tenantID, admin,
		map[string]any{"name": "Past", "validFor": map[string]any{
			"startDateTime": start, "endDateTime": end}},
		map[string]string{"Idempotency-Key": "past-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("past create %d: %s", rec.Code, rec.Body)
	}
	var terminated tmfPartyBody
	decode(t, rec, &terminated)
	if terminated.Status != "terminated" {
		t.Fatalf("status = %q, want terminated", terminated.Status)
	}
}

// TestTMFCustomerPatchKeepsPartyWindow: the customer role window moves, the
// engaged party's own window does not.
func TestTMFCustomerPatchKeepsPartyWindow(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")
	customer := createTMFCustomer(t, h, admin, tenantID, "cust-patch", "Old Name", "Individual")

	rec := tmfCall(t, h, "PATCH", "/tmf-api/customer/v5/customer/"+customer.ID, admin,
		map[string]any{"name": "New Name"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("customer patch %d: %s", rec.Code, rec.Body)
	}
	var renamed tmfCustomerBody
	decode(t, rec, &renamed)
	if renamed.Name != "New Name" || renamed.EngagedParty.Name != "New Name" ||
		!renamed.ValidFor.StartDateTime.Equal(*customer.ValidFor.StartDateTime) {
		t.Fatalf("renamed customer: %+v", renamed)
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual/"+customer.EngagedParty.ID, admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("party read %d: %s", rec.Code, rec.Body)
	}
	var party tmfPartyBody
	decode(t, rec, &party)
	if party.Name != "New Name" || !party.ValidFor.StartDateTime.Equal(*customer.ValidFor.StartDateTime) {
		t.Fatalf("party window changed with the role: %+v", party)
	}

	year := "2031-06-01T00:00:00Z"
	rec = tmfCall(t, h, "PATCH", "/tmf-api/customer/v5/customer/"+customer.ID, admin,
		map[string]any{"validFor": map[string]any{"startDateTime": year}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("role window patch %d: %s", rec.Code, rec.Body)
	}
	var rewound tmfCustomerBody
	decode(t, rec, &rewound)
	if rewound.Status != "initialized" || rewound.ValidFor.EndDateTime != nil {
		t.Fatalf("role window: %+v", rewound)
	}

	rec = call(t, h, "GET", "/tmf-api/party/v5/individual/"+customer.EngagedParty.ID, admin, nil)
	decode(t, rec, &party)
	if party.Status != "active" {
		t.Fatalf("party status moved with the role: %+v", party)
	}
}

// TestTMFIdempotentCustomerReplay: the replay returns the same customer ID and
// re-embeds the party and accounts.
func TestTMFIdempotentCustomerReplay(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")
	customer := createTMFCustomer(t, h, admin, tenantID, "cust-dup", "Replay Co", "")

	rec := tmfCall(t, h, "POST", "/tmf-api/customer/v5/customer?tenant_id="+tenantID, admin,
		map[string]any{"name": "Replay Co"}, map[string]string{"Idempotency-Key": "cust-dup"})
	if rec.Code != http.StatusOK {
		t.Fatalf("customer replay %d: %s", rec.Code, rec.Body)
	}
	var replay tmfCustomerBody
	decode(t, rec, &replay)
	if replay.ID != customer.ID || replay.EngagedParty.ID != customer.EngagedParty.ID {
		t.Fatalf("replay: %+v, want %+v", replay, customer)
	}

	rec = tmfCall(t, h, "POST", "/tmf-api/customer/v5/customer?tenant_id="+tenantID, admin,
		map[string]any{"name": "Replay Co", "engagedParty": map[string]any{"@type": "Organization"}},
		map[string]string{"Idempotency-Key": "cust-dup"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("customer replay with new kind: %d, want 409", rec.Code)
	}
}

// TestTMFErrorShape: TMF routes emit JSON errors while the legacy routes keep
// plain-text errors.
func TestTMFErrorShape(t *testing.T) {
	h, _ := newServer(t)

	rec := call(t, h, "GET", "/tmf-api/party/v5/individual", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated %d, want 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	var body tmfErrorBody
	decode(t, rec, &body)
	if body.Code != "401" || body.Type != "Error" || body.Reason != "unauthorized" || body.Message == "" {
		t.Fatalf("error body: %+v", body)
	}

	rec = call(t, h, "GET", "/parties", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy unauthenticated %d", rec.Code)
	}
	if got := rec.Body.String(); got != "unauthorized\n" {
		t.Fatalf("legacy error body = %q, want plain-text", got)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("legacy content-type = %q", ct)
	}
}

// TestTMFOrganizationCreateAndList: the Organization kind round-trips with the
// British SID storage value but the TMF wire type.
func TestTMFOrganizationCreateAndList(t *testing.T) {
	h, _ := newServer(t)
	tenantID, admin := tmfBootstrap(t, h, "tt", "root@tt.example")
	org := createTMFParty(t, h, admin, tenantID, "organization", "org-1", "Acme")
	if org.Type != "Organization" || org.Href != "/tmf-api/party/v5/organization/"+org.ID {
		t.Fatalf("org: %+v", org)
	}

	rec := call(t, h, "GET", "/tmf-api/party/v5/organization", admin, nil)
	var list []tmfPartyBody
	decode(t, rec, &list)
	if rec.Code != http.StatusOK || len(list) != 1 || list[0].Type != "Organization" {
		t.Fatalf("org list: %d %+v", rec.Code, list)
	}
}
