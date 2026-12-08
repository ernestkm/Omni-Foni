package main

import (
	"database/sql"
	"math"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	billingpb "omnifoni/billing/gen/billingpb"
)

func createCommissionRule(t *testing.T, h http.Handler, token, tenantID string, rate int, from string) commissionRuleJSON {
	t.Helper()
	rec := call(t, h, "POST", "/commission/rules", token, map[string]any{
		"tenant_id": tenantID, "rate_bps": rate, "effective_from": from})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create commission rule %d: %s", rec.Code, rec.Body)
	}
	var rule commissionRuleJSON
	decode(t, rec, &rule)
	return rule
}

func TestCommissionRuleLifecycleAndScoping(t *testing.T) {
	h, _ := newServer(t)
	adminTok, resellerTok, tenantA := bootstrapPair(t, h, "ta")
	tenantB := createSIDTenant(t, h, adminTok, "tb")
	_, userTok := createSIDUser(t, h, adminTok, tenantA, "plain@ta.example", "user")

	first := createCommissionRule(t, h, resellerTok, tenantB, 1250, "2026-01-01T00:00:00Z")
	if first.TenantID != tenantA || first.RateBPS != 1250 {
		t.Fatalf("reseller rule scope: %+v", first)
	}
	rec := call(t, h, "POST", "/commission/rules", adminTok, map[string]any{
		"tenant_id": tenantA, "rate_bps": 1250, "effective_from": "2026-01-01T00:00:00Z"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate version %d, want 409", rec.Code)
	}
	for _, body := range []map[string]any{
		{"tenant_id": tenantA, "rate_bps": -1, "effective_from": "2026-01-01T00:00:00Z"},
		{"tenant_id": tenantA, "rate_bps": 10001, "effective_from": "2026-01-01T00:00:00Z"},
		{"tenant_id": tenantA, "rate_bps": 1000},
		{"tenant_id": tenantA, "effective_from": "2026-01-01T00:00:00Z"},
		{"tenant_id": tenantA, "rate_bps": 1000, "effective_from": "2026-02-01T00:00:00Z", "effective_to": "2026-01-01T00:00:00Z"},
	} {
		if rec := call(t, h, "POST", "/commission/rules", adminTok, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid rule %v: %d, want 400", body, rec.Code)
		}
	}
	if rec := call(t, h, "POST", "/commission/rules", userTok, map[string]any{
		"tenant_id": tenantA, "rate_bps": 1000, "effective_from": "2026-01-01T00:00:00Z"}); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user create rule %d, want 403", rec.Code)
	}

	second := createCommissionRule(t, h, resellerTok, tenantA, 1500, "2026-06-01T00:00:00Z")
	other := createCommissionRule(t, h, adminTok, tenantB, 2000, "2026-01-01T00:00:00Z")
	rec = call(t, h, "GET", "/commission/rules?tenant_id="+tenantB, resellerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules %d: %s", rec.Code, rec.Body)
	}
	var rules []commissionRuleJSON
	decode(t, rec, &rules)
	if len(rules) != 2 || rules[0].CommissionRuleID != second.CommissionRuleID || rules[1].CommissionRuleID != first.CommissionRuleID {
		t.Fatalf("reseller rules newest first: %+v", rules)
	}

	closeAt := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	rec = call(t, h, "PATCH", "/commission/rules/"+second.CommissionRuleID, resellerTok, map[string]any{
		"effective_to": closeAt})
	if rec.Code != http.StatusOK {
		t.Fatalf("close rule %d: %s", rec.Code, rec.Body)
	}
	var patched commissionRuleJSON
	decode(t, rec, &patched)
	if patched.RateBPS != second.RateBPS || !patched.EffectiveFrom.Equal(second.EffectiveFrom) ||
		patched.EffectiveTo == nil || !patched.EffectiveTo.Equal(closeAt) {
		t.Fatalf("closed rule: %+v", patched)
	}
	rec = call(t, h, "PATCH", "/commission/rules/"+second.CommissionRuleID, resellerTok, map[string]any{
		"effective_to": "2026-01-01T00:00:00Z"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid close %d, want 400", rec.Code)
	}
	rec = call(t, h, "PATCH", "/commission/rules/"+second.CommissionRuleID, resellerTok, map[string]any{
		"effective_to": nil})
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen rule %d: %s", rec.Code, rec.Body)
	}
	decode(t, rec, &patched)
	if patched.EffectiveTo != nil {
		t.Fatalf("reopened rule: %+v", patched)
	}
	if rec := call(t, h, "PATCH", "/commission/rules/"+second.CommissionRuleID, resellerTok, map[string]any{
		"effective_to": nil, "rate_bps": 9000}); rec.Code != http.StatusBadRequest {
		t.Fatalf("rate mutation %d, want 400", rec.Code)
	}
	if rec := call(t, h, "PATCH", "/commission/rules/"+other.CommissionRuleID, resellerTok, map[string]any{
		"effective_to": nil}); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller patch other tenant rule %d, want 403", rec.Code)
	}
	if rec := call(t, h, "PATCH", "/commission/rules/00000000-0000-4000-8000-000000000001", adminTok, map[string]any{
		"effective_to": nil}); rec.Code != http.StatusNotFound {
		t.Fatalf("missing rule patch %d, want 404", rec.Code)
	}
}

func TestRoundedCommissionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		total int64
		rate  int
		want  int64
	}{
		{"down", 42, 1250, 5},
		{"positive half away", 100, 1250, 13},
		{"negative half away", -100, 1250, -13},
		{"negative down", -42, 1250, -5},
		{"small positive half", 1, 5000, 1},
		{"small negative half", -1, 5000, -1},
		{"zero rate", 999, 0, 0},
		{"max int64 intermediate", math.MaxInt64, 10000, math.MaxInt64},
		{"min int64 intermediate", math.MinInt64, 10000, math.MinInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := roundedCommission(tc.total, tc.rate)
			if err != nil || got != tc.want {
				t.Fatalf("roundedCommission(%d, %d) = %d, %v; want %d", tc.total, tc.rate, got, err, tc.want)
			}
		})
	}
}

func newCommissionTestHandler(t *testing.T) http.Handler {
	t.Helper()
	bcc, err := grpc.NewClient(billingAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bcc.Close() })
	return NewCommissionServer(NewIdentityServer(pool), billingpb.NewBillingClient(bcc))
}

func createChildTenant(t *testing.T, h http.Handler, adminTok, name, parentID string) string {
	t.Helper()
	rec := call(t, h, "POST", "/tenants", adminTok, map[string]any{
		"name": name, "parent_tenant_id": parentID})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create child tenant %d: %s", rec.Code, rec.Body)
	}
	var tenant tenantJSON
	decode(t, rec, &tenant)
	return tenant.TenantID
}

func assertCommissionReconciles(t *testing.T, got commissionJSON) {
	t.Helper()
	type totals struct {
		billed, commission, lines int64
	}
	byTenant := map[string]totals{}
	var billed, commission, lines int64
	for _, account := range got.Accounts {
		billed += account.TotalMinor
		commission += account.CommissionMinor
		lines += account.LineCount
		tenant := byTenant[account.TenantID]
		tenant.billed += account.TotalMinor
		tenant.commission += account.CommissionMinor
		tenant.lines += account.LineCount
		byTenant[account.TenantID] = tenant
	}
	if billed != got.TotalMinor || commission != got.CommissionMinor {
		t.Fatalf("account totals (%d,%d) != report (%d,%d): %+v",
			billed, commission, got.TotalMinor, got.CommissionMinor, got)
	}
	if len(got.Tenants) != len(byTenant) {
		t.Fatalf("tenant subtotal count %d != account tenant count %d: %+v", len(got.Tenants), len(byTenant), got)
	}
	var tenantBilled, tenantCommission, tenantLines int64
	for _, tenant := range got.Tenants {
		tenantBilled += tenant.TotalMinor
		tenantCommission += tenant.CommissionMinor
		tenantLines += tenant.LineCount
		want := byTenant[tenant.TenantID]
		if tenant.TotalMinor != want.billed || tenant.CommissionMinor != want.commission || tenant.LineCount != want.lines {
			t.Fatalf("tenant %s subtotal %+v != account subset %+v", tenant.TenantID, tenant, want)
		}
	}
	if tenantBilled != got.TotalMinor || tenantCommission != got.CommissionMinor || tenantLines != lines {
		t.Fatalf("tenant totals do not reconcile: %+v", got)
	}
}

// TestCommissionHierarchyRollup proves self+descendant scoping, independent
// earning-tenant rates, month-start version selection, and exact reconciliation.
func TestCommissionHierarchyRollup(t *testing.T) {
	h, _ := newServer(t)
	adminTok, resellerATok, tenantA := bootstrapPair(t, h, "ta")
	tenantB := createChildTenant(t, h, adminTok, "tb", tenantA)
	tenantC := createChildTenant(t, h, adminTok, "tc", tenantB)
	tenantX := createSIDTenant(t, h, adminTok, "tx")
	for _, account := range []struct{ id, tenant string }{
		{"acc-a", tenantA}, {"acc-b", tenantB}, {"acc-c", tenantC}, {"acc-x", tenantX},
	} {
		rec := call(t, h, "POST", "/accounts", adminTok, map[string]any{
			"account_id": account.id, "tenant_id": account.tenant})
		if rec.Code != http.StatusCreated {
			t.Fatalf("seed account %s: %d %s", account.id, rec.Code, rec.Body)
		}
	}

	// A has overlapping versions; the mid-November version cannot govern Nov 1,
	// and the later December version supersedes it for December.
	createCommissionRule(t, h, adminTok, tenantA, 1000, "2026-01-01T00:00:00Z")
	createCommissionRule(t, h, adminTok, tenantA, 2000, "2026-11-15T00:00:00Z")
	createCommissionRule(t, h, adminTok, tenantA, 1250, "2026-12-01T00:00:00Z")
	createCommissionRule(t, h, adminTok, tenantB, 2000, "2026-01-01T00:00:00Z")

	bdb, err := sql.Open("pgx", commissionDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	if _, err := bdb.Exec(`DELETE FROM invoice_lines WHERE account_id IN ('acc-a','acc-b','acc-c','acc-x')`); err != nil {
		t.Fatal(err)
	}
	for _, period := range []string{"2026-11", "2026-12"} {
		for _, line := range []struct {
			account string
			amount  int64
		}{{"acc-a", 42}, {"acc-b", 100}, {"acc-c", 999}, {"acc-x", 5000}} {
			if _, err := bdb.Exec(`INSERT INTO invoice_lines
				(call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
				VALUES ($1, $2, $3, 60, $4, 0.333333)`,
				"h-"+line.account+"-"+period, line.account, period, line.amount); err != nil {
				t.Fatal(err)
			}
		}
	}
	commission := newCommissionTestHandler(t)

	get := func(token, requestedTenant, period string) commissionJSON {
		t.Helper()
		rec := call(t, commission, "GET", "/commission?period="+period+"&tenant_id="+requestedTenant, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("commission %s %s: %d %s", requestedTenant, period, rec.Code, rec.Body)
		}
		var got commissionJSON
		decode(t, rec, &got)
		assertCommissionReconciles(t, got)
		return got
	}

	// The reseller's explicit outside-tenant request is ignored. November uses
	// A's 10% rule: 4 + 10 + 100 = 114, with X excluded.
	november := get(resellerATok, tenantX, "2026-11")
	if november.TenantID != tenantA || november.RateBPS != 1000 || november.TotalMinor != 1141 || november.CommissionMinor != 114 {
		t.Fatalf("November A report: %+v", november)
	}
	if len(november.Accounts) != 3 || len(november.Tenants) != 3 {
		t.Fatalf("November A scope: %+v", november)
	}
	for _, account := range november.Accounts {
		if account.AccountID == "acc-x" || account.TenantID == tenantX {
			t.Fatalf("outside tenant leaked: %+v", november)
		}
	}

	// December uses A's 12.5% version: 5 + 13 + 125 = 143.
	december := get(adminTok, tenantA, "2026-12")
	if december.RateBPS != 1250 || december.TotalMinor != 1141 || december.CommissionMinor != 143 {
		t.Fatalf("December A report: %+v", december)
	}

	// B's report uses B's 20% rule and only B+C, never A or X.
	fromB := get(adminTok, tenantB, "2026-11")
	if fromB.RateBPS != 2000 || fromB.TotalMinor != 1099 || fromB.CommissionMinor != 220 ||
		len(fromB.Accounts) != 2 || len(fromB.Tenants) != 2 {
		t.Fatalf("B report: %+v", fromB)
	}
	for _, account := range fromB.Accounts {
		if account.TenantID != tenantB && account.TenantID != tenantC {
			t.Fatalf("B report escaped subtree: %+v", fromB)
		}
	}

	// X has no rule: billed totals remain available with zero commission.
	outside := get(adminTok, tenantX, "2026-11")
	if outside.RateBPS != 0 || outside.TotalMinor != 5000 || outside.CommissionMinor != 0 || len(outside.Accounts) != 1 {
		t.Fatalf("outside no-rule report: %+v", outside)
	}
}
