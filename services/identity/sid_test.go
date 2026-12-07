package main

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func createSIDParty(t *testing.T, h http.Handler, token, tenantID, name string, roles []string) partyJSON {
	t.Helper()
	rec := call(t, h, "POST", "/parties", token, map[string]any{
		"tenant_id": tenantID, "party_type": "organisation", "display_name": name, "roles": roles})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create party %d: %s", rec.Code, rec.Body)
	}
	var p partyJSON
	decode(t, rec, &p)
	return p
}

func createSIDBillingAccount(t *testing.T, h http.Handler, token, tenantID, partyID, name string) billingAccountJSON {
	t.Helper()
	rec := call(t, h, "POST", "/billing-accounts", token, map[string]any{
		"tenant_id": tenantID, "party_id": partyID, "name": name})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create billing account %d: %s", rec.Code, rec.Body)
	}
	var b billingAccountJSON
	decode(t, rec, &b)
	return b
}

func createSIDUser(t *testing.T, h http.Handler, adminToken, tenantID, email, role string) (string, string) {
	t.Helper()
	rec := call(t, h, "POST", "/users", adminToken, map[string]any{
		"tenant_id": tenantID, "email": email, "password": "password123", "role": role})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user %d: %s", rec.Code, rec.Body)
	}
	var result struct {
		UserID       string `json:"user_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &result)
	return result.UserID, result.SessionToken
}

func createSIDTenant(t *testing.T, h http.Handler, adminToken, name string) string {
	t.Helper()
	rec := call(t, h, "POST", "/tenants", adminToken, map[string]any{"name": name})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tenant %d: %s", rec.Code, rec.Body)
	}
	var result struct {
		TenantID string `json:"tenant_id"`
	}
	decode(t, rec, &result)
	return result.TenantID
}

// TestPartyAndBillingAccountLifecycle covers the SID customer anchor, role
// validation, effective windows, and the active/suspended/closed state machine.
func TestPartyAndBillingAccountLifecycle(t *testing.T) {
	h, _ := newServer(t)
	adminTok, resellerTok, tenantA := bootstrapPair(t, h, "ta")
	tenantB := createSIDTenant(t, h, adminTok, "tb")

	// A reseller cannot place a party into the explicitly requested other tenant.
	party := createSIDParty(t, h, resellerTok, tenantB, "Customer A", nil)
	if party.TenantID != tenantA || len(party.Roles) != 1 || party.Roles[0] != "customer" {
		t.Fatalf("default scoped party: %+v", party)
	}
	rec := call(t, h, "GET", "/parties?tenant_id="+tenantB, resellerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list parties %d: %s", rec.Code, rec.Body)
	}
	var parties []partyJSON
	decode(t, rec, &parties)
	if len(parties) != 1 || parties[0].PartyID != party.PartyID {
		t.Fatalf("reseller parties: %+v", parties)
	}

	supplier := createSIDParty(t, h, adminTok, tenantA, "Supplier only", []string{"supplier"})
	rec = call(t, h, "POST", "/billing-accounts", adminTok, map[string]any{
		"tenant_id": tenantA, "party_id": supplier.PartyID, "name": "not a customer"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("billing account without customer role %d, want 400: %s", rec.Code, rec.Body)
	}

	from := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	to := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	rec = call(t, h, "POST", "/billing-accounts", resellerTok, map[string]any{
		"tenant_id": tenantA, "party_id": party.PartyID, "name": "Customer billing",
		"effective_from": from, "effective_to": to})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create effective billing account %d: %s", rec.Code, rec.Body)
	}
	var billing billingAccountJSON
	decode(t, rec, &billing)
	if billing.State != "active" || !billing.EffectiveFrom.Equal(from) ||
		billing.EffectiveTo == nil || !billing.EffectiveTo.Equal(to) {
		t.Fatalf("effective billing account: %+v", billing)
	}
	rec = call(t, h, "POST", "/billing-accounts", adminTok, map[string]any{
		"tenant_id": tenantA, "party_id": party.PartyID, "name": "bad window",
		"effective_from": to, "effective_to": from})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reversed effective window %d, want 400", rec.Code)
	}

	rec = call(t, h, "GET", "/billing-accounts?party_id="+party.PartyID, adminTok, nil)
	var filtered []billingAccountJSON
	decode(t, rec, &filtered)
	if len(filtered) != 1 || filtered[0].BillingAccountID != billing.BillingAccountID {
		t.Fatalf("filtered billing accounts: %+v", filtered)
	}

	patch := func(state string, effectiveTo any, want int) billingAccountJSON {
		t.Helper()
		body := map[string]any{}
		if state != "" {
			body["state"] = state
		}
		if effectiveTo != nil {
			body["effective_to"] = effectiveTo
		}
		rec := call(t, h, "PATCH", "/billing-accounts/"+billing.BillingAccountID, resellerTok, body)
		if rec.Code != want {
			t.Fatalf("patch %q %d, want %d: %s", state, rec.Code, want, rec.Body)
		}
		if want != http.StatusOK {
			return billingAccountJSON{}
		}
		var updated billingAccountJSON
		decode(t, rec, &updated)
		return updated
	}
	if got := patch("suspended", nil, http.StatusOK); got.State != "suspended" {
		t.Fatalf("suspend: %+v", got)
	}
	patch("", from, http.StatusBadRequest) // effective_to precedes effective_from
	if got := patch("active", nil, http.StatusOK); got.State != "active" {
		t.Fatalf("resume: %+v", got)
	}
	if got := patch("closed", nil, http.StatusOK); got.State != "closed" {
		t.Fatalf("close: %+v", got)
	}
	patch("active", nil, http.StatusConflict)
	patch("", to, http.StatusConflict) // closed is terminal for every patch
	patch("deleted", nil, http.StatusBadRequest)
}

// TestAccountBillingLinkAndAccess proves legacy accounts remain nullable,
// billing links cannot cross tenants, and plain users see only explicit grants.
func TestAccountBillingLinkAndAccess(t *testing.T) {
	h, _ := newServer(t)
	adminTok, resellerTok, tenantA := bootstrapPair(t, h, "ta")
	tenantB := createSIDTenant(t, h, adminTok, "tb")
	userA, userATok := createSIDUser(t, h, adminTok, tenantA, "plain@ta.example", "user")
	userB, _ := createSIDUser(t, h, adminTok, tenantB, "plain@tb.example", "user")
	partyA := createSIDParty(t, h, adminTok, tenantA, "Customer A", nil)
	partyB := createSIDParty(t, h, adminTok, tenantB, "Customer B", nil)
	billingA := createSIDBillingAccount(t, h, adminTok, tenantA, partyA.PartyID, "Billing A")
	billingB := createSIDBillingAccount(t, h, adminTok, tenantB, partyB.PartyID, "Billing B")

	rec := call(t, h, "POST", "/accounts", resellerTok, map[string]any{
		"account_id": "acc-a", "tenant_id": tenantA, "billing_account_id": billingA.BillingAccountID})
	if rec.Code != http.StatusCreated {
		t.Fatalf("linked account %d: %s", rec.Code, rec.Body)
	}
	var account accountJSON
	decode(t, rec, &account)
	if account.BillingAccountID == nil || *account.BillingAccountID != billingA.BillingAccountID ||
		account.PartyID == nil || *account.PartyID != partyA.PartyID {
		t.Fatalf("linked account response: %+v", account)
	}
	rec = call(t, h, "POST", "/accounts", resellerTok, map[string]any{
		"account_id": "acc-legacy", "tenant_id": tenantA})
	if rec.Code != http.StatusCreated {
		t.Fatalf("legacy account %d: %s", rec.Code, rec.Body)
	}
	decode(t, rec, &account)
	if account.BillingAccountID != nil || account.PartyID != nil {
		t.Fatalf("legacy link should be null: %+v", account)
	}
	rec = call(t, h, "POST", "/accounts", adminTok, map[string]any{
		"account_id": "acc-b", "tenant_id": tenantB})
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant B account %d: %s", rec.Code, rec.Body)
	}

	// The composite foreign keys reject cross-tenant writes even when the HTTP
	// validation is bypassed.
	if _, err := pool.Exec(context.Background(),
		`UPDATE accounts SET billing_account_id = $2::uuid WHERE account_id = $1`,
		"acc-a", billingB.BillingAccountID); err == nil {
		t.Fatal("database accepted a billing-account link from another tenant")
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO account_access (account_id, user_id, tenant_id, access_role, granted_by)
		 VALUES ($1, $2::uuid, $3::uuid, 'viewer', $2::uuid)`,
		"acc-a", userB, tenantA); err == nil {
		t.Fatal("database accepted an access grant for a user from another tenant")
	}

	rec = call(t, h, "PATCH", "/accounts/acc-a", resellerTok, map[string]any{"billing_account_id": nil})
	if rec.Code != http.StatusOK {
		t.Fatalf("detach %d: %s", rec.Code, rec.Body)
	}
	decode(t, rec, &account)
	if account.BillingAccountID != nil || account.PartyID != nil {
		t.Fatalf("detach response: %+v", account)
	}
	rec = call(t, h, "PATCH", "/accounts/acc-a", resellerTok, map[string]any{
		"billing_account_id": billingB.BillingAccountID})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-tenant billing link %d, want 400", rec.Code)
	}
	rec = call(t, h, "PATCH", "/accounts/acc-a", resellerTok, map[string]any{
		"billing_account_id": billingA.BillingAccountID})
	if rec.Code != http.StatusOK {
		t.Fatalf("reattach %d: %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "PATCH", "/accounts/acc-a", resellerTok, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty account patch %d, want 400", rec.Code)
	}
	if rec := call(t, h, "PATCH", "/accounts/missing", adminTok, map[string]any{
		"billing_account_id": nil}); rec.Code != http.StatusNotFound {
		t.Fatalf("missing account patch %d, want 404", rec.Code)
	}
	if rec := call(t, h, "PATCH", "/accounts/acc-b", resellerTok, map[string]any{
		"billing_account_id": nil}); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller patch other tenant %d, want 403", rec.Code)
	}

	assertUserAccounts := func(want int) {
		t.Helper()
		for _, path := range []string{"/accounts?tenant_id=" + tenantA, "/me/accounts"} {
			rec := call(t, h, "GET", path, userATok, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("user accounts %s %d: %s", path, rec.Code, rec.Body)
			}
			var accounts []accountJSON
			decode(t, rec, &accounts)
			if len(accounts) != want || (want == 1 && accounts[0].AccountID != "acc-a") {
				t.Fatalf("user accounts %s: %+v, want %d acc-a", path, accounts, want)
			}
		}
	}
	assertUserAccounts(0)
	rec = call(t, h, "POST", "/accounts/acc-a/access", resellerTok, map[string]any{
		"user_id": userB, "access_role": "viewer"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-tenant grant %d, want 400", rec.Code)
	}
	if rec := call(t, h, "POST", "/accounts/acc-a/access", userATok, map[string]any{
		"user_id": userA, "access_role": "viewer"}); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user grant %d, want 403", rec.Code)
	}
	rec = call(t, h, "POST", "/accounts/acc-a/access", resellerTok, map[string]any{
		"user_id": userA, "access_role": "viewer"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("grant %d: %s", rec.Code, rec.Body)
	}
	assertUserAccounts(1)
	// Re-granting changes the role without creating a second grant row.
	rec = call(t, h, "POST", "/accounts/acc-a/access", resellerTok, map[string]any{
		"user_id": userA, "access_role": "owner"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("regrant %d: %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "GET", "/accounts/acc-a/access", resellerTok, nil)
	var grants []accountAccessJSON
	decode(t, rec, &grants)
	if len(grants) != 1 || grants[0].UserID != userA || grants[0].AccessRole != "owner" {
		t.Fatalf("grants: %+v", grants)
	}
	rec = call(t, h, "DELETE", "/accounts/acc-a/access/"+userA, resellerTok, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke %d: %s", rec.Code, rec.Body)
	}
	assertUserAccounts(0)
	if rec := call(t, h, "DELETE", "/accounts/acc-a/access/"+userA, resellerTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second revoke %d, want 404", rec.Code)
	}
}

// TestTenantHierarchyDepth pins root=0 and the inclusive default depth cap=3.
func TestTenantHierarchyDepth(t *testing.T) {
	h, _ := newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "root", "email": "root@example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		TenantID     string `json:"tenant_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)

	ids := []string{boot.TenantID}
	names := []string{"root", "child", "grandchild", "great-grandchild"}
	for depth := 1; depth <= 3; depth++ {
		rec := call(t, h, "POST", "/tenants", boot.SessionToken, map[string]any{
			"name": names[depth], "parent_tenant_id": ids[depth-1]})
		if rec.Code != http.StatusCreated {
			t.Fatalf("depth %d create %d: %s", depth, rec.Code, rec.Body)
		}
		var created struct {
			TenantID       string  `json:"tenant_id"`
			ParentTenantID *string `json:"parent_tenant_id"`
			Depth          int     `json:"depth"`
		}
		decode(t, rec, &created)
		if created.Depth != depth || created.ParentTenantID == nil || *created.ParentTenantID != ids[depth-1] {
			t.Fatalf("depth %d response: %+v", depth, created)
		}
		ids = append(ids, created.TenantID)
	}
	rec = call(t, h, "POST", "/tenants", boot.SessionToken, map[string]any{
		"name": "too-deep", "parent_tenant_id": ids[3]})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("depth 4 create %d, want 400: %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "POST", "/tenants", boot.SessionToken, map[string]any{
		"name": "missing-parent", "parent_tenant_id": "00000000-0000-4000-8000-000000000001"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing parent %d, want 400", rec.Code)
	}

	rec = call(t, h, "GET", "/tenants", boot.SessionToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list tenants %d: %s", rec.Code, rec.Body)
	}
	var tenants []tenantJSON
	decode(t, rec, &tenants)
	byName := map[string]tenantJSON{}
	for _, tenant := range tenants {
		byName[tenant.Name] = tenant
	}
	for depth, name := range names {
		tenant, ok := byName[name]
		if !ok || tenant.Depth != depth || tenant.TenantID != ids[depth] {
			t.Fatalf("tenant %s: %+v, want depth %d id %s", name, tenant, depth, ids[depth])
		}
		if depth == 0 && tenant.ParentTenantID != nil {
			t.Fatalf("root parent should be null: %+v", tenant)
		}
		if depth > 0 && (tenant.ParentTenantID == nil || *tenant.ParentTenantID != ids[depth-1]) {
			t.Fatalf("tenant %s parent: %+v", name, tenant)
		}
	}
}
