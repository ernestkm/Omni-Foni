package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/billing/gen/billingpb"
)

// FNO wholesale invoice summaries and their comparison with the settlement
// totals for the same FNO code and period.

type fnoInvoiceJSON struct {
	InvoiceID   string    `json:"invoice_id"`
	FNOCode     string    `json:"fno_code"`
	Period      string    `json:"period"`
	AmountMinor int64     `json:"amount_minor"`
	Source      string    `json:"source"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type fnoReconciliationJSON struct {
	FNOCode       string `json:"fno_code"`
	SettledMinor  int64  `json:"settled_minor"`
	InvoicedMinor int64  `json:"invoiced_minor"`
	DeltaMinor    int64  `json:"delta_minor"`
	Drift         bool   `json:"drift"`
}

var fnoCodeRE = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)

func (a *httpAPI) putFNOInvoice(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		FNOCode     string `json:"fno_code"`
		Period      string `json:"period"`
		AmountMinor int64  `json:"amount_minor"`
		Source      string `json:"source"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.FNOCode = strings.ToLower(strings.TrimSpace(req.FNOCode))
	if !fnoCodeRE.MatchString(req.FNOCode) {
		http.Error(w, "fno_code must be a short lowercase token", http.StatusBadRequest)
		return
	}
	if err := validPeriod(req.Period); err != nil {
		writeGRPCErr(w, err)
		return
	}
	if req.AmountMinor < 0 {
		http.Error(w, "amount_minor must be non-negative", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Source) == "" {
		req.Source = "manual"
	}
	var inv fnoInvoiceJSON
	err := a.server.pool.QueryRow(r.Context(),
		`INSERT INTO fno_wholesale_invoices (fno_code, period, amount_minor, source)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (fno_code, period) DO UPDATE
		 SET amount_minor = EXCLUDED.amount_minor, source = EXCLUDED.source, updated_at = now()
		 RETURNING invoice_id::text, fno_code, period, amount_minor, source, created_at, updated_at`,
		req.FNOCode, req.Period, req.AmountMinor, req.Source).
		Scan(&inv.InvoiceID, &inv.FNOCode, &inv.Period, &inv.AmountMinor, &inv.Source, &inv.CreatedAt, &inv.UpdatedAt)
	if err != nil {
		http.Error(w, "record fno invoice failed", http.StatusInternalServerError)
		return
	}
	writeJSONPB(w, http.StatusOK, map[string]any{"invoice": inv})
}

func (a *httpAPI) listFNOInvoices(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	period := r.URL.Query().Get("period")
	if err := validPeriod(period); err != nil {
		writeGRPCErr(w, err)
		return
	}
	rows, err := a.server.pool.Query(r.Context(),
		`SELECT invoice_id::text, fno_code, period, amount_minor, source, created_at, updated_at
		 FROM fno_wholesale_invoices WHERE period = $1 ORDER BY fno_code`, period)
	if err != nil {
		http.Error(w, "list fno invoices failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []fnoInvoiceJSON{}
	for rows.Next() {
		var inv fnoInvoiceJSON
		if err := rows.Scan(&inv.InvoiceID, &inv.FNOCode, &inv.Period, &inv.AmountMinor,
			&inv.Source, &inv.CreatedAt, &inv.UpdatedAt); err != nil {
			http.Error(w, "list fno invoices failed", http.StatusInternalServerError)
			return
		}
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "list fno invoices failed", http.StatusInternalServerError)
		return
	}
	writeJSONPB(w, http.StatusOK, map[string]any{"invoices": out})
}

// fnoReconciliation compares what the MVNA settled per FNO code with the
// invoice the FNO actually issued. Drift is reported, not published: the
// reconciliation service owns the DriftEvent stream.
func (a *httpAPI) fnoReconciliation(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	period := r.URL.Query().Get("period")
	if err := validPeriod(period); err != nil {
		writeGRPCErr(w, err)
		return
	}
	rows, err := a.server.pool.Query(r.Context(), `
		SELECT COALESCE(s.mno_code, i.fno_code) AS code,
		       COALESCE(s.settled_minor, 0), COALESCE(i.invoiced_minor, 0)
		FROM (
		    SELECT mno_code, SUM(amount_minor)::bigint AS settled_minor
		    FROM wholesale_settlements WHERE period = $1 GROUP BY mno_code
		) s
		FULL OUTER JOIN (
		    SELECT fno_code, amount_minor AS invoiced_minor
		    FROM fno_wholesale_invoices WHERE period = $1
		) i ON i.fno_code = s.mno_code
		ORDER BY code`, period)
	if err != nil {
		http.Error(w, "fno reconciliation failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []fnoReconciliationJSON{}
	for rows.Next() {
		var row fnoReconciliationJSON
		if err := rows.Scan(&row.FNOCode, &row.SettledMinor, &row.InvoicedMinor); err != nil {
			http.Error(w, "fno reconciliation failed", http.StatusInternalServerError)
			return
		}
		row.DeltaMinor = row.SettledMinor - row.InvoicedMinor
		row.Drift = row.DeltaMinor != 0
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "fno reconciliation failed", http.StatusInternalServerError)
		return
	}
	writeJSONPB(w, http.StatusOK, map[string]any{"period": period, "comparison": out})
}

// ListFNOWholesaleInvoices is the gRPC mirror of the facade list, used by
// reconciliation to compare FNO settlement totals with the operator invoices.
func (s *billingServer) ListFNOWholesaleInvoices(ctx context.Context, req *pb.ListFNOWholesaleInvoicesRequest) (*pb.ListFNOWholesaleInvoicesResponse, error) {
	if err := validPeriod(req.GetPeriod()); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT invoice_id::text, fno_code, period, amount_minor, source
		 FROM fno_wholesale_invoices WHERE period = $1 ORDER BY fno_code`, req.GetPeriod())
	if err != nil {
		return nil, status.Error(codes.Internal, "list fno invoices failed")
	}
	defer rows.Close()
	resp := &pb.ListFNOWholesaleInvoicesResponse{}
	for rows.Next() {
		var inv pb.FNOWholesaleInvoice
		if err := rows.Scan(&inv.InvoiceId, &inv.FnoCode, &inv.Period, &inv.AmountMinor, &inv.Source); err != nil {
			return nil, status.Error(codes.Internal, "list fno invoices failed")
		}
		resp.Invoices = append(resp.Invoices, &inv)
	}
	return resp, rows.Err()
}
