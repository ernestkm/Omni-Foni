package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ricaSetup bootstraps an admin and a party to attach verifications to.
func ricaSetup(t *testing.T) (h http.Handler, token, tenantID, partyID string) {
	t.Helper()
	h, _ = newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "rica", "email": "admin@rica.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		TenantID     string `json:"tenant_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	rec = call(t, h, "POST", "/parties", boot.SessionToken, map[string]any{
		"tenant_id": boot.TenantID, "party_type": "individual", "display_name": "Subscriber"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("party %d: %s", rec.Code, rec.Body)
	}
	var party partyJSON
	decode(t, rec, &party)
	return h, boot.SessionToken, boot.TenantID, party.PartyID
}

// callKey is call with an extra Idempotency-Key header.
func callKey(t *testing.T, h http.Handler, method, path, token, key string, body any) *httptest.ResponseRecorder {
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
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRICAVerificationLifecycle(t *testing.T) {
	h, token, tenantID, partyID := ricaSetup(t)
	number := "8001015009087" // 13-digit SA ID, never stored in plaintext
	create := map[string]any{
		"tenant_id": tenantID, "party_id": partyID,
		"document_type": "sa_id", "document_number": number,
	}

	if rec := callKey(t, h, "POST", "/rica-verifications", token, "", create); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key %d, want 400", rec.Code)
	}
	rec := callKey(t, h, "POST", "/rica-verifications", token, "rica-1", create)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), number) {
		t.Fatal("response leaks the document number")
	}
	var created ricaVerificationJSON
	decode(t, rec, &created)
	if created.Status != "pending" || !strings.HasSuffix(created.DocumentReferenceMasked, "9087") {
		t.Fatalf("created: %+v", created)
	}

	// Identical replay returns the same record, a changed payload conflicts.
	rec = callKey(t, h, "POST", "/rica-verifications", token, "rica-1", create)
	if rec.Code != http.StatusOK {
		t.Fatalf("replay %d, want 200", rec.Code)
	}
	var replayed ricaVerificationJSON
	decode(t, rec, &replayed)
	if replayed.RICAVerificationID != created.RICAVerificationID {
		t.Fatal("replay returned a different record")
	}
	changed := map[string]any{
		"tenant_id": tenantID, "party_id": partyID,
		"document_type": "sa_id", "document_number": "8001015009088",
	}
	if rec := callKey(t, h, "POST", "/rica-verifications", token, "rica-1", changed); rec.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", rec.Code)
	}

	// verified needs a verified proof of address.
	if rec := call(t, h, "PATCH", "/rica-verifications/"+created.RICAVerificationID, token,
		map[string]any{"status": "verified"}); rec.Code != http.StatusConflict {
		t.Fatalf("verify without proof %d, want 409", rec.Code)
	}
	rec = call(t, h, "PATCH", "/rica-verifications/"+created.RICAVerificationID, token,
		map[string]any{"status": "verified", "proof_of_address_status": "verified"})
	if rec.Code != http.StatusOK {
		t.Fatalf("verify %d: %s", rec.Code, rec.Body)
	}
	var verified ricaVerificationJSON
	decode(t, rec, &verified)
	if verified.Status != "verified" || verified.VerifiedAt == nil || verified.ExpiresAt == nil {
		t.Fatalf("verified: %+v", verified)
	}

	rec = call(t, h, "GET", "/rica-verifications?tenant_id="+tenantID+"&status=verified", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	var list []ricaVerificationJSON
	decode(t, rec, &list)
	if len(list) != 1 || list[0].RICAVerificationID != created.RICAVerificationID {
		t.Fatalf("list: %+v", list)
	}
	if rec := call(t, h, "GET", "/rica-verifications/"+created.RICAVerificationID, token, nil); rec.Code != http.StatusOK {
		t.Fatalf("get %d: %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "GET", "/rica-verifications/"+created.RICAVerificationID+"/events", token, nil)
	var events []ricaEventJSON
	decode(t, rec, &events)
	if len(events) != 2 || events[0].ToStatus != "pending" || events[1].ToStatus != "verified" {
		t.Fatalf("events: %+v", events)
	}

	if rec := call(t, h, "PATCH", "/rica-verifications/"+created.RICAVerificationID, token,
		map[string]any{"status": "pending"}); rec.Code != http.StatusConflict {
		t.Fatalf("backwards transition %d, want 409", rec.Code)
	}
	if rec := call(t, h, "PATCH", "/rica-verifications/"+created.RICAVerificationID, token,
		map[string]any{"status": "expired"}); rec.Code != http.StatusOK {
		t.Fatalf("expire %d: %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "PATCH", "/rica-verifications/"+created.RICAVerificationID, token,
		map[string]any{"status": "verified", "proof_of_address_status": "verified"}); rec.Code != http.StatusConflict {
		t.Fatalf("revive expired %d, want 409", rec.Code)
	}

	if rec := call(t, h, "GET", "/rica-verifications", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated %d, want 401", rec.Code)
	}
}

func TestRICATenantScope(t *testing.T) {
	h, adminToken, tenantA, partyID := ricaSetup(t)
	rec := call(t, h, "POST", "/tenants", adminToken, map[string]any{"name": "other"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant %d: %s", rec.Code, rec.Body)
	}
	var tenant struct {
		TenantID string `json:"tenant_id"`
	}
	decode(t, rec, &tenant)
	if rec := call(t, h, "POST", "/users", adminToken, map[string]any{
		"tenant_id": tenant.TenantID, "email": "reseller@other.example",
		"password": "hunter2hunter2", "role": "reseller"}); rec.Code != http.StatusCreated {
		t.Fatalf("user %d: %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "POST", "/sessions", "", map[string]any{
		"email": "reseller@other.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login %d: %s", rec.Code, rec.Body)
	}
	var login struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &login)

	rec = callKey(t, h, "POST", "/rica-verifications", adminToken, "scope-1", map[string]any{
		"tenant_id": tenantA, "party_id": partyID, "document_type": "passport", "document_number": "A1234567"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", rec.Code, rec.Body)
	}
	var created ricaVerificationJSON
	decode(t, rec, &created)

	if rec := call(t, h, "GET", "/rica-verifications/"+created.RICAVerificationID, login.SessionToken, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant get %d, want 404", rec.Code)
	}
	// A reseller asking for tenant A is pinned to its own tenant.
	rec = call(t, h, "GET", "/rica-verifications?tenant_id="+tenantA, login.SessionToken, nil)
	var list []ricaVerificationJSON
	decode(t, rec, &list)
	if rec.Code != http.StatusOK || len(list) != 0 {
		t.Fatalf("cross-tenant list %d: %+v", rec.Code, list)
	}
}
