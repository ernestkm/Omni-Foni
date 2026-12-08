package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type commissionRuleJSON struct {
	CommissionRuleID string     `json:"commission_rule_id"`
	TenantID         string     `json:"tenant_id"`
	RateBPS          int        `json:"rate_bps"`
	EffectiveFrom    time.Time  `json:"effective_from"`
	EffectiveTo      *time.Time `json:"effective_to"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
}

const commissionRuleColumns = `commission_rule_id::text, tenant_id::text, rate_bps,
	effective_from, effective_to, created_by::text, created_at`

func scanCommissionRule(row pgx.Row) (commissionRuleJSON, error) {
	var rule commissionRuleJSON
	err := row.Scan(&rule.CommissionRuleID, &rule.TenantID, &rule.RateBPS,
		&rule.EffectiveFrom, &rule.EffectiveTo, &rule.CreatedBy, &rule.CreatedAt)
	return rule, err
}

// CreateCommissionRule appends a versioned rule. Rates and effective-from are
// immutable afterwards; later versions supersede earlier overlapping versions.
func (s *IdentityServer) CreateCommissionRule(w http.ResponseWriter, r *http.Request) {
	createdBy, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		TenantID      string     `json:"tenant_id"`
		RateBPS       *int       `json:"rate_bps"`
		EffectiveFrom time.Time  `json:"effective_from"`
		EffectiveTo   *time.Time `json:"effective_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantID = managementTenant(role, ownTenant, req.TenantID)
	if !validUUID(req.TenantID) || req.RateBPS == nil || *req.RateBPS < 0 || *req.RateBPS > 10000 || req.EffectiveFrom.IsZero() {
		http.Error(w, "tenant_id, rate_bps(0..10000), effective_from required", http.StatusBadRequest)
		return
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(req.EffectiveFrom) {
		http.Error(w, "effective_to must be after effective_from", http.StatusBadRequest)
		return
	}
	var tenantExists bool
	if err := s.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM tenants WHERE tenant_id = $1::uuid)`, req.TenantID).Scan(&tenantExists); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !tenantExists {
		http.Error(w, "tenant not found", http.StatusBadRequest)
		return
	}
	rule, err := scanCommissionRule(s.pool.QueryRow(r.Context(),
		`INSERT INTO commission_rules (tenant_id, rate_bps, effective_from, effective_to, created_by)
		 VALUES ($1::uuid, $2, $3, $4, $5::uuid) RETURNING `+commissionRuleColumns,
		req.TenantID, *req.RateBPS, req.EffectiveFrom, req.EffectiveTo, createdBy))
	if isUniqueViolation(err) {
		http.Error(w, "conflict", http.StatusConflict)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (s *IdentityServer) ListCommissionRules(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	scope := managementTenant(role, ownTenant, r.URL.Query().Get("tenant_id"))
	query := `SELECT ` + commissionRuleColumns + ` FROM commission_rules`
	args := []any{}
	if scope != "" {
		if !validUUID(scope) {
			http.Error(w, "invalid tenant_id", http.StatusBadRequest)
			return
		}
		query += ` WHERE tenant_id = $1::uuid`
		args = append(args, scope)
	}
	query += ` ORDER BY effective_from DESC, commission_rule_id`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []commissionRuleJSON{}
	for rows.Next() {
		rule, err := scanCommissionRule(rows)
		if err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, rule)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PatchCommissionRule changes only effective_to. JSON null reopens the rule;
// the rate and effective-from remain immutable version identifiers.
func (s *IdentityServer) PatchCommissionRule(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("commission_rule_id")
	if !validUUID(id) {
		http.Error(w, "invalid commission_rule_id", http.StatusBadRequest)
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	raw, present := body["effective_to"]
	if !present || len(body) != 1 {
		http.Error(w, "only effective_to is mutable (timestamp or null)", http.StatusBadRequest)
		return
	}
	var effectiveTo *time.Time
	if string(raw) != "null" {
		var value time.Time
		if err := json.Unmarshal(raw, &value); err != nil {
			http.Error(w, "invalid effective_to", http.StatusBadRequest)
			return
		}
		effectiveTo = &value
	}
	rule, err := scanCommissionRule(s.pool.QueryRow(r.Context(),
		`SELECT `+commissionRuleColumns+` FROM commission_rules WHERE commission_rule_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if role != "admin" && rule.TenantID != ownTenant {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if effectiveTo != nil && !effectiveTo.After(rule.EffectiveFrom) {
		http.Error(w, "effective_to must be after effective_from", http.StatusBadRequest)
		return
	}
	rule, err = scanCommissionRule(s.pool.QueryRow(r.Context(),
		`UPDATE commission_rules SET effective_to = $2 WHERE commission_rule_id = $1::uuid
		 RETURNING `+commissionRuleColumns, id, effectiveTo))
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

// commissionRateAt selects the latest rule effective at the month's UTC start.
func (s *IdentityServer) commissionRateAt(ctx context.Context, tenantID string, at time.Time) (int, error) {
	var rate int
	err := s.pool.QueryRow(ctx,
		`SELECT rate_bps FROM commission_rules
		 WHERE tenant_id = $1::uuid AND effective_from <= $2
		   AND (effective_to IS NULL OR effective_to > $2)
		 ORDER BY effective_from DESC LIMIT 1`, tenantID, at).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return rate, err
}
