package main

import (
	"database/sql"
	"net/http"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	billingpb "omnifoni/billing/gen/billingpb"
)

// newPayoutMux wires the commission routes and seeds one tenant with a rated
// account, a commission rule and one billing invoice line, so the accrued
// commission is exactly 100 minor units for 2026-11 (1000 billed at 1000 bps).
func newPayoutMux(t *testing.T) (http.Handler, string, string, string) {
	t.Helper()
	h, _ := newServer(t)
	adminTok, resTok, tenantA := bootstrapPair(t, h, "pay")
	if rec := call(t, h, "POST", "/accounts", adminTok, map[string]any{
		"account_id": "acc-pay-1", "tenant_id": tenantA}); rec.Code != http.StatusCreated {
		t.Fatalf("account %d: %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "POST", "/commission/rules", adminTok, map[string]any{
		"tenant_id": tenantA, "rate_bps": 1000, "effective_from": "2026-01-01T00:00:00Z"}); rec.Code != http.StatusCreated {
		t.Fatalf("rule %d: %s", rec.Code, rec.Body)
	}

	bdb, err := sql.Open("pgx", commissionDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bdb.Close() })
	if _, err := bdb.Exec(`DELETE FROM invoice_lines WHERE account_id = 'acc-pay-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := bdb.Exec(`INSERT INTO invoice_lines (call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
		VALUES ('c-pay-1', 'acc-pay-1', '2026-11', 60, 1000, 0.333333)`); err != nil {
		t.Fatal(err)
	}

	bcc, err := grpc.NewClient(billingAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bcc.Close() })
	commission := NewCommissionServer(NewIdentityServer(pool), billingpb.NewBillingClient(bcc))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /commission/payouts", commission.CreateCommissionPayout)
	mux.HandleFunc("GET /commission/payouts", commission.ListCommissionPayouts)
	mux.HandleFunc("PATCH /commission/payouts/{payout_id}", commission.PatchCommissionPayout)
	return mux, adminTok, resTok, tenantA
}

// TestCommissionPayoutAccruesSettlesAndReplays: the payout freezes the
// commission, a replay returns it, the reseller reads it, and paid is terminal.
func TestCommissionPayoutAccruesSettlesAndReplays(t *testing.T) {
	mux, adminTok, resTok, tenantA := newPayoutMux(t)

	rec := call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-11"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", rec.Code, rec.Body)
	}
	var payout payoutJSON
	decode(t, rec, &payout)
	if payout.AmountMinor != 100 || payout.State != "accrued" || payout.TenantID != tenantA {
		t.Fatalf("payout = %+v, want 100 accrued for tenant A", payout)
	}

	rec = call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-11"})
	if rec.Code != http.StatusOK {
		t.Fatalf("replay %d: %s", rec.Code, rec.Body)
	}
	var replayed payoutJSON
	decode(t, rec, &replayed)
	if replayed.PayoutID != payout.PayoutID {
		t.Fatalf("replay id = %s, want %s", replayed.PayoutID, payout.PayoutID)
	}

	rec = call(t, mux, "GET", "/commission/payouts?tenant_id="+tenantA, resTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reseller list %d: %s", rec.Code, rec.Body)
	}
	var listed []payoutJSON
	decode(t, rec, &listed)
	if len(listed) != 1 || listed[0].PayoutID != payout.PayoutID {
		t.Fatalf("listed = %+v", listed)
	}

	rec = call(t, mux, "PATCH", "/commission/payouts/"+payout.PayoutID, adminTok, map[string]any{
		"state": "paid", "reference": "EFT-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("settle %d: %s", rec.Code, rec.Body)
	}
	var settled payoutJSON
	decode(t, rec, &settled)
	if settled.State != "paid" || settled.Reference != "EFT-1" || settled.PaidAt == nil {
		t.Fatalf("settled = %+v", settled)
	}
	if rec := call(t, mux, "PATCH", "/commission/payouts/"+payout.PayoutID, adminTok, map[string]any{
		"state": "void"}); rec.Code != http.StatusConflict {
		t.Fatalf("re-settle = %d, want 409", rec.Code)
	}
}

// TestCommissionPayoutVoidAllowsRecreate: a voided payout no longer blocks the
// period, so the next accrual is a new record.
func TestCommissionPayoutVoidAllowsRecreate(t *testing.T) {
	mux, adminTok, _, tenantA := newPayoutMux(t)
	rec := call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-11"})
	var first payoutJSON
	decode(t, rec, &first)
	if rec := call(t, mux, "PATCH", "/commission/payouts/"+first.PayoutID, adminTok, map[string]any{
		"state": "void"}); rec.Code != http.StatusOK {
		t.Fatalf("void %d: %s", rec.Code, rec.Body)
	}
	rec = call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-11"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("recreate %d: %s", rec.Code, rec.Body)
	}
	var second payoutJSON
	decode(t, rec, &second)
	if second.PayoutID == first.PayoutID {
		t.Fatal("recreate returned the voided payout")
	}
}

// TestCommissionPayoutScopingAndValidation: payouts are admin-written,
// reseller-read, and bad input is rejected.
func TestCommissionPayoutScopingAndValidation(t *testing.T) {
	mux, adminTok, resTok, tenantA := newPayoutMux(t)
	if rec := call(t, mux, "POST", "/commission/payouts", resTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-11"}); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller create = %d, want 403", rec.Code)
	}
	if rec := call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": tenantA, "period": "2026-13"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad period = %d, want 400", rec.Code)
	}
	if rec := call(t, mux, "POST", "/commission/payouts", adminTok, map[string]any{
		"tenant_id": "not-a-uuid", "period": "2026-11"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tenant = %d, want 400", rec.Code)
	}
	if rec := call(t, mux, "PATCH", "/commission/payouts/11111111-1111-4111-8111-111111111111", adminTok,
		map[string]any{"state": "paid"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown payout = %d, want 404", rec.Code)
	}
	if rec := call(t, mux, "GET", "/commission/payouts?tenant_id="+tenantA, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", rec.Code)
	}
}
