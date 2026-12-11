package main

import (
	"net/http"
	"testing"
)

func TestWholesalePoolsAndTenantClass(t *testing.T) {
	h, _ := newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "root", "email": "admin@wholesale.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	token := boot.SessionToken

	newTenant := func(name, class string) string {
		t.Helper()
		rec := call(t, h, "POST", "/tenants", token, map[string]any{"name": name, "tenant_class": class})
		if rec.Code != http.StatusCreated {
			t.Fatalf("tenant %s %d: %s", name, rec.Code, rec.Body)
		}
		var out struct {
			TenantID    string `json:"tenant_id"`
			TenantClass string `json:"tenant_class"`
		}
		decode(t, rec, &out)
		if out.TenantClass != class {
			t.Fatalf("tenant class = %q, want %q", out.TenantClass, class)
		}
		return out.TenantID
	}
	mvna := newTenant("wholesale-mvna", "mvna")
	mvno := newTenant("wholesale-mvno", "mvno")

	if rec := call(t, h, "PATCH", "/tenants/"+mvno, token, map[string]any{"tenant_class": "mvne"}); rec.Code != http.StatusOK {
		t.Fatalf("patch tenant %d: %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "PATCH", "/tenants/"+mvno, token, map[string]any{"tenant_class": "bogus"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad class %d, want 400", rec.Code)
	}

	commitmentBody := map[string]any{
		"tenant_id": mvna, "mno_code": "mtn", "period": "2026-12", "committed_minor": 100000,
	}
	rec = callKey(t, h, "POST", "/wholesale-commitments", token, "wc-1", commitmentBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("commitment %d: %s", rec.Code, rec.Body)
	}
	var commitment wholesaleCommitmentJSON
	decode(t, rec, &commitment)
	if commitment.RemainingMinor != 100000 {
		t.Fatalf("commitment: %+v", commitment)
	}
	rec = callKey(t, h, "POST", "/wholesale-commitments", token, "wc-1", commitmentBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("commitment replay %d, want 200", rec.Code)
	}
	changed := map[string]any{"tenant_id": mvna, "mno_code": "mtn", "period": "2026-12", "committed_minor": 200000}
	if rec := callKey(t, h, "POST", "/wholesale-commitments", token, "wc-1", changed); rec.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", rec.Code)
	}

	allocBody := map[string]any{
		"commitment_id": commitment.CommitmentID, "mvno_tenant_id": mvno,
		"allocated_minor": 60000, "tier": "gold", "wholesale_rate_per_unit": "0.050000",
	}
	if rec := callKey(t, h, "POST", "/wholesale-allocations", token, "wa-1", allocBody); rec.Code != http.StatusCreated {
		t.Fatalf("allocation %d: %s", rec.Code, rec.Body)
	}
	over := map[string]any{
		"commitment_id": commitment.CommitmentID, "mvno_tenant_id": mvna,
		"allocated_minor": 50000, "wholesale_rate_per_unit": "0.050000",
	}
	if rec := callKey(t, h, "POST", "/wholesale-allocations", token, "wa-2", over); rec.Code != http.StatusConflict {
		t.Fatalf("over-allocation %d, want 409", rec.Code)
	}

	rec = call(t, h, "GET", "/wholesale-commitments?tenant_id="+mvna+"&period=2026-12", token, nil)
	var list []wholesaleCommitmentJSON
	decode(t, rec, &list)
	if len(list) != 1 || list[0].AllocatedMinor != 60000 || list[0].RemainingMinor != 40000 {
		t.Fatalf("commitments: %+v", list)
	}
	rec = call(t, h, "GET", "/wholesale-allocations?commitment_id="+commitment.CommitmentID, token, nil)
	var allocations []wholesaleAllocationJSON
	decode(t, rec, &allocations)
	if len(allocations) != 1 || allocations[0].Tier != "gold" {
		t.Fatalf("allocations: %+v", allocations)
	}
}
