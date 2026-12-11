package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// payoutJSON is one commission payout. Amounts are frozen at accrual time in
// integer minor units.
type payoutJSON struct {
	PayoutID    string     `json:"payout_id"`
	TenantID    string     `json:"tenant_id"`
	Period      string     `json:"period"`
	AmountMinor int64      `json:"amount_minor"`
	State       string     `json:"state"`
	Reference   string     `json:"reference"`
	CreatedBy   string     `json:"created_by"`
	PaidBy      string     `json:"paid_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	PaidAt      *time.Time `json:"paid_at"`
}

const payoutColumns = `payout_id::text, tenant_id::text, period, amount_minor, state,
	reference, created_by, paid_by, created_at, updated_at, paid_at`

func scanPayout(row pgx.Row) (payoutJSON, error) {
	var payout payoutJSON
	err := row.Scan(&payout.PayoutID, &payout.TenantID, &payout.Period, &payout.AmountMinor,
		&payout.State, &payout.Reference, &payout.CreatedBy, &payout.PaidBy,
		&payout.CreatedAt, &payout.UpdatedAt, &payout.PaidAt)
	return payout, err
}

// payoutByID reads one payout, optionally locking it.
func (s *CommissionServer) payoutByID(ctx context.Context, id string, forUpdate bool) (payoutJSON, error) {
	query := `SELECT ` + payoutColumns + ` FROM commission_payouts WHERE payout_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	return scanPayout(s.id.pool.QueryRow(ctx, query, id))
}

// activePayout reads the non-void payout for a tenant and period.
func (s *CommissionServer) activePayout(ctx context.Context, tenantID, period string) (payoutJSON, error) {
	return scanPayout(s.id.pool.QueryRow(ctx,
		`SELECT `+payoutColumns+` FROM commission_payouts
		 WHERE tenant_id = $1::uuid AND period = $2 AND state <> 'void'`, tenantID, period))
}

// CreateCommissionPayout is POST /commission/payouts: it freezes the current
// commission into an accrued payout. Admin only; the active payout per tenant
// and period is unique, so a replay returns the existing one.
func (s *CommissionServer) CreateCommissionPayout(w http.ResponseWriter, r *http.Request) {
	userID, role, _, err := s.id.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		TenantID string `json:"tenant_id"`
		Period   string `json:"period"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !validUUID(req.TenantID) {
		http.Error(w, "invalid tenant_id", http.StatusBadRequest)
		return
	}
	if !periodRE.MatchString(req.Period) {
		http.Error(w, "period must be YYYY-MM", http.StatusBadRequest)
		return
	}

	existing, err := s.activePayout(r.Context(), req.TenantID, req.Period)
	if err == nil {
		writeJSON(w, http.StatusOK, existing)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.id.err500(r.Context(), w, err)
		return
	}
	report, err := s.report(r.Context(), req.TenantID, req.Period)
	if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	payout, err := scanPayout(s.id.pool.QueryRow(r.Context(),
		`INSERT INTO commission_payouts (tenant_id, period, amount_minor, created_by)
		 VALUES ($1::uuid, $2, $3, $4)
		 RETURNING `+payoutColumns,
		req.TenantID, req.Period, report.CommissionMinor, userID))
	if err != nil {
		// A concurrent create won the unique index: return that payout.
		if existing, readErr := s.activePayout(r.Context(), req.TenantID, req.Period); readErr == nil {
			writeJSON(w, http.StatusOK, existing)
			return
		}
		s.id.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, payout)
}

// ListCommissionPayouts is GET /commission/payouts?tenant_id=&period=. Admins
// scope freely, resellers are pinned to their tenant, plain users are 403.
func (s *CommissionServer) ListCommissionPayouts(w http.ResponseWriter, r *http.Request) {
	_, role, tenantID, err := s.id.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role == "user" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	scope := r.URL.Query().Get("tenant_id")
	if role != "admin" {
		scope = tenantID
	}
	if scope == "" {
		http.Error(w, "tenant_id required", http.StatusBadRequest)
		return
	}
	if !validUUID(scope) {
		http.Error(w, "invalid tenant_id", http.StatusBadRequest)
		return
	}
	period := r.URL.Query().Get("period")
	if period != "" && !periodRE.MatchString(period) {
		http.Error(w, "period must be YYYY-MM", http.StatusBadRequest)
		return
	}
	rows, err := s.id.pool.Query(r.Context(),
		`SELECT `+payoutColumns+` FROM commission_payouts
		 WHERE tenant_id = $1::uuid AND ($2 = '' OR period = $2)
		 ORDER BY period DESC, created_at DESC`, scope, period)
	if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []payoutJSON{}
	for rows.Next() {
		payout, err := scanPayout(rows)
		if err != nil {
			s.id.err500(r.Context(), w, err)
			return
		}
		out = append(out, payout)
	}
	if err := rows.Err(); err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PatchCommissionPayout is PATCH /commission/payouts/{payout_id}: an admin
// settles (paid) or voids an accrued payout. Paid and void are terminal.
func (s *CommissionServer) PatchCommissionPayout(w http.ResponseWriter, r *http.Request) {
	userID, role, _, err := s.id.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	payoutID := r.PathValue("payout_id")
	if !validUUID(payoutID) {
		http.Error(w, "invalid payout_id", http.StatusBadRequest)
		return
	}
	var req struct {
		State     string `json:"state"`
		Reference string `json:"reference"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.State != "paid" && req.State != "void") {
		http.Error(w, "state must be paid or void", http.StatusBadRequest)
		return
	}

	tx, err := s.id.pool.Begin(r.Context())
	if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var current string
	if err := tx.QueryRow(r.Context(),
		`SELECT state FROM commission_payouts WHERE payout_id = $1::uuid FOR UPDATE`, payoutID).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	if current != "accrued" {
		http.Error(w, "payout is "+current, http.StatusConflict)
		return
	}
	var paidAt *time.Time
	paidBy := ""
	if req.State == "paid" {
		now := time.Now().UTC()
		paidAt = &now
		paidBy = userID
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE commission_payouts
		 SET state = $2, reference = $3, paid_by = $4, paid_at = $5, updated_at = now()
		 WHERE payout_id = $1::uuid`, payoutID, req.State, req.Reference, paidBy, paidAt); err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	payout, err := s.payoutByID(r.Context(), payoutID, false)
	if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, payout)
}
