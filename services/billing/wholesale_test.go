package main

import (
	"context"
	"testing"

	pb "omnifoni/billing/gen/billingpb"
)

const (
	testMVNA = "00000000-0000-4000-8000-0000000000a1"
	testMVNO = "00000000-0000-4000-8000-0000000000a2"
)

func TestWholesaleSettlementGeneration(t *testing.T) {
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`TRUNCATE invoice_lines, wholesale_settlement_lines, wholesale_settlements, mno_wholesale_invoices`); err != nil {
		t.Fatal(err)
	}
	for i, line := range []struct {
		account string
		seconds int64
	}{
		{"acc-a", 100}, {"acc-a", 50}, {"acc-b", 30}, {"acc-other", 999},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO invoice_lines (call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
			 VALUES ($1, $2, '2026-12', $3, 1, 1)`, "wholesale-call-"+string(rune('a'+i)), line.account, line.seconds); err != nil {
			t.Fatal(err)
		}
	}
	s := &billingServer{pool: pool}
	req := &pb.GenerateWholesaleSettlementRequest{
		MvnaTenantId: testMVNA, MvnoTenantId: testMVNO, MnoCode: "mtn", Period: "2026-12",
		AccountIds: []string{"acc-a", "acc-b"}, WholesaleRate: "0.200000",
	}
	resp, err := s.GenerateWholesaleSettlement(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// 180 units at 0.2 = 36 minor; acc-other is not in scope.
	if resp.GetSettlement().GetTotalUnits() != 180 || resp.GetSettlement().GetAmountMinor() != 36 ||
		resp.GetSettlement().GetLineCount() != 3 {
		t.Fatalf("settlement: %+v", resp.GetSettlement())
	}
	// Regeneration replaces the lines instead of doubling them.
	again, err := s.GenerateWholesaleSettlement(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if again.GetSettlement().GetAmountMinor() != 36 || again.GetSettlement().GetLineCount() != 3 {
		t.Fatalf("regenerated: %+v", again.GetSettlement())
	}
	detail, err := s.GetWholesaleSettlement(ctx, &pb.GetWholesaleSettlementRequest{
		SettlementId: resp.GetSettlement().GetSettlementId()})
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.GetLines()) != 3 {
		t.Fatalf("lines = %d, want 3", len(detail.GetLines()))
	}

	totals, err := s.ListWholesaleTotals(ctx, &pb.ListWholesaleTotalsRequest{Period: "2026-12"})
	if err != nil || len(totals.GetTotals()) != 1 || totals.GetTotals()[0].GetAmountMinor() != 36 {
		t.Fatalf("totals = %+v, %v", totals, err)
	}
	if _, err := s.PutMNOWholesaleInvoice(ctx, &pb.PutMNOWholesaleInvoiceRequest{
		MnoCode: "mtn", Period: "2026-12", AmountMinor: 40}); err != nil {
		t.Fatal(err)
	}
	invoices, err := s.ListMNOWholesaleInvoices(ctx, &pb.ListMNOWholesaleInvoicesRequest{Period: "2026-12"})
	if err != nil || len(invoices.GetInvoices()) != 1 || invoices.GetInvoices()[0].GetAmountMinor() != 40 {
		t.Fatalf("invoices = %+v, %v", invoices, err)
	}
}
