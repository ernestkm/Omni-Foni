package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/billing/gen/billingpb"
)

// Wholesale settlements: the MVNA's statement to each MVNO is the MVNO's retail
// usage re-priced at the wholesale unit rate. The host MNO's own invoice
// summary is stored alongside so reconciliation can compare them.

func validMNO(code string) bool {
	if code == "" || len(code) > 16 {
		return false
	}
	for _, c := range code {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func validUUIDText(v string) bool {
	if len(v) != 36 {
		return false
	}
	for i, c := range v {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

func settlementByID(ctx context.Context, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) (*pb.WholesaleSettlement, error) {
	var s pb.WholesaleSettlement
	err := pool.QueryRow(ctx,
		`SELECT settlement_id::text, mvna_tenant_id::text, mvno_tenant_id::text, mno_code, period,
		        total_units, wholesale_rate::text, amount_minor, state,
		        (SELECT count(*) FROM wholesale_settlement_lines WHERE settlement_id = s.settlement_id)
		 FROM wholesale_settlements s WHERE settlement_id = $1::uuid`, id).
		Scan(&s.SettlementId, &s.MvnaTenantId, &s.MvnoTenantId, &s.MnoCode, &s.Period,
			&s.TotalUnits, &s.WholesaleRate, &s.AmountMinor, &s.State, &s.LineCount)
	return &s, err
}

func (s *billingServer) GenerateWholesaleSettlement(ctx context.Context, req *pb.GenerateWholesaleSettlementRequest) (*pb.GenerateWholesaleSettlementResponse, error) {
	if !validUUIDText(req.GetMvnaTenantId()) || !validUUIDText(req.GetMvnoTenantId()) ||
		!validMNO(req.GetMnoCode()) || req.GetWholesaleRate() == "" || len(req.GetAccountIds()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "mvna_tenant_id, mvno_tenant_id, mno_code, wholesale_rate and account_ids required")
	}
	if err := validPeriod(req.GetPeriod()); err != nil {
		return nil, err
	}
	var rateOK bool
	if err := s.pool.QueryRow(ctx, `SELECT $1::numeric >= 0`, req.GetWholesaleRate()).Scan(&rateOK); err != nil || !rateOK {
		return nil, status.Error(codes.InvalidArgument, "wholesale_rate must be a non-negative decimal")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var settlementID, state string
	err = tx.QueryRow(ctx,
		`INSERT INTO wholesale_settlements
		     (mvna_tenant_id, mvno_tenant_id, mno_code, period, wholesale_rate)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $5::numeric)
		 ON CONFLICT (mvna_tenant_id, mvno_tenant_id, mno_code, period)
		 DO UPDATE SET wholesale_rate = EXCLUDED.wholesale_rate, updated_at = now()
		 RETURNING settlement_id::text, state`,
		req.GetMvnaTenantId(), req.GetMvnoTenantId(), req.GetMnoCode(), req.GetPeriod(), req.GetWholesaleRate()).
		Scan(&settlementID, &state)
	if err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	if state == "finalized" {
		return nil, status.Error(codes.FailedPrecondition, "settlement is finalized")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wholesale_settlement_lines WHERE settlement_id = $1::uuid`, settlementID); err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO wholesale_settlement_lines (settlement_id, call_id, account_id, units, amount_minor)
		 SELECT $1::uuid, l.call_id, l.account_id, l.charged_seconds,
		        ROUND(l.charged_seconds * $4::numeric)::bigint
		 FROM invoice_lines l
		 WHERE l.account_id = ANY($2) AND l.period = $3
		 ON CONFLICT (settlement_id, call_id) DO NOTHING`,
		settlementID, req.GetAccountIds(), req.GetPeriod(), req.GetWholesaleRate()); err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	if _, err := tx.Exec(ctx,
		`UPDATE wholesale_settlements s
		 SET total_units = (SELECT COALESCE(SUM(units), 0) FROM wholesale_settlement_lines WHERE settlement_id = $1::uuid),
		     amount_minor = (SELECT COALESCE(SUM(amount_minor), 0) FROM wholesale_settlement_lines WHERE settlement_id = $1::uuid),
		     updated_at = now()
		 WHERE settlement_id = $1::uuid`, settlementID); err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, status.Error(codes.Internal, "generate settlement failed")
	}
	settlement, err := settlementByID(ctx, s.pool, settlementID)
	if err != nil {
		return nil, status.Error(codes.Internal, "read settlement failed")
	}
	return &pb.GenerateWholesaleSettlementResponse{Settlement: settlement}, nil
}

func (s *billingServer) GetWholesaleSettlement(ctx context.Context, req *pb.GetWholesaleSettlementRequest) (*pb.GetWholesaleSettlementResponse, error) {
	if !validUUIDText(req.GetSettlementId()) {
		return nil, status.Error(codes.InvalidArgument, "invalid settlement_id")
	}
	settlement, err := settlementByID(ctx, s.pool, req.GetSettlementId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, status.Error(codes.NotFound, "settlement not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "read settlement failed")
	}
	rows, err := s.pool.Query(ctx,
		`SELECT call_id, account_id, units, amount_minor FROM wholesale_settlement_lines
		 WHERE settlement_id = $1::uuid ORDER BY line_id`, req.GetSettlementId())
	if err != nil {
		return nil, status.Error(codes.Internal, "read settlement failed")
	}
	defer rows.Close()
	resp := &pb.GetWholesaleSettlementResponse{Settlement: settlement}
	for rows.Next() {
		var l pb.WholesaleSettlementLine
		if err := rows.Scan(&l.CallId, &l.AccountId, &l.Units, &l.AmountMinor); err != nil {
			return nil, status.Error(codes.Internal, "read settlement failed")
		}
		resp.Lines = append(resp.Lines, &l)
	}
	return resp, rows.Err()
}

func (s *billingServer) ListWholesaleTotals(ctx context.Context, req *pb.ListWholesaleTotalsRequest) (*pb.ListWholesaleTotalsResponse, error) {
	if err := validPeriod(req.GetPeriod()); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT mno_code, SUM(amount_minor)::bigint, COUNT(*)
		 FROM wholesale_settlements WHERE period = $1 GROUP BY mno_code ORDER BY mno_code`, req.GetPeriod())
	if err != nil {
		return nil, status.Error(codes.Internal, "list wholesale totals failed")
	}
	defer rows.Close()
	resp := &pb.ListWholesaleTotalsResponse{}
	for rows.Next() {
		var total pb.WholesaleTotal
		if err := rows.Scan(&total.MnoCode, &total.AmountMinor, &total.SettlementCount); err != nil {
			return nil, status.Error(codes.Internal, "list wholesale totals failed")
		}
		resp.Totals = append(resp.Totals, &total)
	}
	return resp, rows.Err()
}

func (s *billingServer) PutMNOWholesaleInvoice(ctx context.Context, req *pb.PutMNOWholesaleInvoiceRequest) (*pb.PutMNOWholesaleInvoiceResponse, error) {
	if !validMNO(req.GetMnoCode()) || req.GetAmountMinor() < 0 {
		return nil, status.Error(codes.InvalidArgument, "mno_code and amount_minor >= 0 required")
	}
	if err := validPeriod(req.GetPeriod()); err != nil {
		return nil, err
	}
	source := req.GetSource()
	if source == "" {
		source = "manual"
	}
	var inv pb.MNOWholesaleInvoice
	err := s.pool.QueryRow(ctx,
		`INSERT INTO mno_wholesale_invoices (mno_code, period, amount_minor, source)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (mno_code, period) DO UPDATE
		 SET amount_minor = EXCLUDED.amount_minor, source = EXCLUDED.source, updated_at = now()
		 RETURNING invoice_id::text, mno_code, period, amount_minor, source`,
		req.GetMnoCode(), req.GetPeriod(), req.GetAmountMinor(), source).
		Scan(&inv.InvoiceId, &inv.MnoCode, &inv.Period, &inv.AmountMinor, &inv.Source)
	if err != nil {
		return nil, status.Error(codes.Internal, "record mno invoice failed")
	}
	return &pb.PutMNOWholesaleInvoiceResponse{Invoice: &inv}, nil
}

func (s *billingServer) ListMNOWholesaleInvoices(ctx context.Context, req *pb.ListMNOWholesaleInvoicesRequest) (*pb.ListMNOWholesaleInvoicesResponse, error) {
	if err := validPeriod(req.GetPeriod()); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT invoice_id::text, mno_code, period, amount_minor, source
		 FROM mno_wholesale_invoices WHERE period = $1 ORDER BY mno_code`, req.GetPeriod())
	if err != nil {
		return nil, status.Error(codes.Internal, "list mno invoices failed")
	}
	defer rows.Close()
	resp := &pb.ListMNOWholesaleInvoicesResponse{}
	for rows.Next() {
		var inv pb.MNOWholesaleInvoice
		if err := rows.Scan(&inv.InvoiceId, &inv.MnoCode, &inv.Period, &inv.AmountMinor, &inv.Source); err != nil {
			return nil, status.Error(codes.Internal, "list mno invoices failed")
		}
		resp.Invoices = append(resp.Invoices, &inv)
	}
	return resp, rows.Err()
}
