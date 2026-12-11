package main

import (
	"context"
	"net/http"
	"testing"
)

func TestMVNXTenantOnboarding(t *testing.T) {
	h, _ := newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "mvna-root", "email": "admin@mvnx.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		TenantID     string `json:"tenant_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	token := boot.SessionToken

	rec = call(t, h, "POST", "/tenants", token, map[string]any{"name": "mvna-pool", "tenant_class": "mvna"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant %d: %s", rec.Code, rec.Body)
	}
	var poolTenant struct {
		TenantID string `json:"tenant_id"`
	}
	decode(t, rec, &poolTenant)

	rec = callKey(t, h, "POST", "/wholesale-commitments", token, "commit-1", map[string]any{
		"tenant_id": poolTenant.TenantID, "mno_code": "mtn", "period": "2026-12", "committed_minor": 100000,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("commitment %d: %s", rec.Code, rec.Body)
	}
	var commitment wholesaleCommitmentJSON
	decode(t, rec, &commitment)

	body := map[string]any{
		"tenant_name": "acme-mobile", "admin_email": "ops@acme.example",
		"admin_password": "hunter2hunter2", "parent_tenant_id": poolTenant.TenantID,
		"from_address": "noreply@acme.example", "commission_rate_bps": 500,
		"wholesale_commitment_id": commitment.CommitmentID, "allocated_minor": 60000,
		"tier": "gold", "wholesale_rate_per_unit": "0.050000",
	}
	if rec := callKey(t, h, "POST", "/mvnx/tenants/onboard", token, "", body); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key %d, want 400", rec.Code)
	}
	rec = callKey(t, h, "POST", "/mvnx/tenants/onboard", token, "onboard-1", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("onboard %d: %s", rec.Code, rec.Body)
	}
	var out mvnxOnboardJSON
	decode(t, rec, &out)
	if out.TenantID == "" || out.AdminUserID == "" || out.CommissionRuleID == nil || out.WholesaleAllocationID == nil {
		t.Fatalf("onboarding: %+v", out)
	}
	// Replay is the same result, a changed payload conflicts.
	rec = callKey(t, h, "POST", "/mvnx/tenants/onboard", token, "onboard-1", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("replay %d, want 200", rec.Code)
	}
	var replay mvnxOnboardJSON
	decode(t, rec, &replay)
	if replay.OnboardingID != out.OnboardingID {
		t.Fatal("replay returned a different onboarding")
	}
	body["tenant_name"] = "acme-mobile-2"
	if rec := callKey(t, h, "POST", "/mvnx/tenants/onboard", token, "onboard-1", body); rec.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", rec.Code)
	}

	ctx := context.Background()
	var class, sender string
	if err := pool.QueryRow(ctx, `SELECT tenant_class FROM tenants WHERE tenant_id = $1::uuid`, out.TenantID).Scan(&class); err != nil {
		t.Fatal(err)
	}
	if class != "mvno" {
		t.Fatalf("tenant_class = %q, want mvno", class)
	}
	if err := pool.QueryRow(ctx, `SELECT from_address FROM notification_sender_profiles WHERE tenant_id = $1::uuid`, out.TenantID).Scan(&sender); err != nil {
		t.Fatal(err)
	}
	if sender != "noreply@acme.example" {
		t.Fatalf("sender = %q", sender)
	}
	// The allocation consumed the pool.
	rec = call(t, h, "GET", "/wholesale-commitments?tenant_id="+poolTenant.TenantID, token, nil)
	var commitments []wholesaleCommitmentJSON
	decode(t, rec, &commitments)
	if len(commitments) != 1 || commitments[0].AllocatedMinor != 60000 || commitments[0].RemainingMinor != 40000 {
		t.Fatalf("commitment after onboarding: %+v", commitments)
	}
	// Over-allocating the remaining pool fails and creates no tenant.
	over := map[string]any{
		"tenant_name": "acme-over", "admin_email": "over@acme.example", "admin_password": "hunter2hunter2",
		"parent_tenant_id": poolTenant.TenantID, "wholesale_commitment_id": commitment.CommitmentID,
		"allocated_minor": 50000, "wholesale_rate_per_unit": "0.050000",
	}
	if rec := callKey(t, h, "POST", "/mvnx/tenants/onboard", token, "onboard-over", over); rec.Code != http.StatusConflict {
		t.Fatalf("over-allocation %d, want 409", rec.Code)
	}
	var tenants int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tenants WHERE name = 'acme-over'`).Scan(&tenants); err != nil {
		t.Fatal(err)
	}
	if tenants != 0 {
		t.Fatal("failed onboarding left a tenant behind")
	}
}
