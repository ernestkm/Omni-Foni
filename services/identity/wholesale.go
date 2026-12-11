package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MVNA wholesale pools. A commitment is the pooled MNO capacity bought for a
// period; allocations split it across MVNO tenants with their tier and rate.

var tenantClasses = map[string]bool{"mvna": true, "mvne": true, "mvno": true}

var (
	mnoCodeRE         = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)
	wholesalePeriodRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
)

type wholesaleCommitmentJSON struct {
	CommitmentID   string    `json:"commitment_id"`
	TenantID       string    `json:"tenant_id"`
	MNOCode        string    `json:"mno_code"`
	Period         string    `json:"period"`
	CommittedMinor int64     `json:"committed_minor"`
	AllocatedMinor int64     `json:"allocated_minor"`
	RemainingMinor int64     `json:"remaining_minor"`
	Currency       string    `json:"currency"`
	CreatedAt      time.Time `json:"created_at"`
}

type wholesaleAllocationJSON struct {
	AllocationID         string    `json:"allocation_id"`
	CommitmentID         string    `json:"commitment_id"`
	MVNOTenantID         string    `json:"mvno_tenant_id"`
	AllocatedMinor       int64     `json:"allocated_minor"`
	Tier                 string    `json:"tier"`
	WholesaleRatePerUnit string    `json:"wholesale_rate_per_unit"`
	CreatedAt            time.Time `json:"created_at"`
}

func requestHash(v any) string {
	encoded, _ := json.Marshal(v)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// PatchTenant changes a tenant's MVNA/MVNE/MVNO classification (admin only).
func (s *IdentityServer) PatchTenant(w http.ResponseWriter, r *http.Request) {
	if _, role, err := s.authenticate(r); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	} else if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	id := r.PathValue("tenant_id")
	if !validUUID(id) {
		http.Error(w, "invalid tenant_id", http.StatusBadRequest)
		return
	}
	var req struct {
		TenantClass string `json:"tenant_class"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || !tenantClasses[req.TenantClass] {
		http.Error(w, "tenant_class(mvna|mvne|mvno) required", http.StatusBadRequest)
		return
	}
	tag, err := s.pool.Exec(r.Context(),
		`UPDATE tenants SET tenant_class = $2 WHERE tenant_id = $1::uuid`, id, req.TenantClass)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "tenant not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"tenant_id": id, "tenant_class": req.TenantClass})
}

func (s *IdentityServer) writeCommitment(w http.ResponseWriter, r *http.Request, id string, code int) {
	var c wholesaleCommitmentJSON
	var remaining int64
	err := s.pool.QueryRow(r.Context(),
		`SELECT c.commitment_id::text, c.tenant_id::text, c.mno_code, c.period, c.committed_minor,
		        COALESCE(SUM(a.allocated_minor), 0)::bigint, c.committed_minor - COALESCE(SUM(a.allocated_minor), 0)::bigint,
		        c.currency, c.created_at
		 FROM wholesale_commitments c LEFT JOIN wholesale_allocations a ON a.commitment_id = c.commitment_id
		 WHERE c.commitment_id = $1::uuid
		 GROUP BY c.commitment_id`, id).Scan(&c.CommitmentID, &c.TenantID, &c.MNOCode, &c.Period,
		&c.CommittedMinor, &c.AllocatedMinor, &remaining, &c.Currency, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "commitment not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	c.RemainingMinor = remaining
	writeJSON(w, code, c)
}

// CreateWholesaleCommitment records an MNO capacity pool for a tenant/period.
func (s *IdentityServer) CreateWholesaleCommitment(w http.ResponseWriter, r *http.Request) {
	userID, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		TenantID       string `json:"tenant_id"`
		MNOCode        string `json:"mno_code"`
		Period         string `json:"period"`
		CommittedMinor int64  `json:"committed_minor"`
		Currency       string `json:"currency"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantID = managementTenant(role, ownTenant, strings.TrimSpace(req.TenantID))
	if !validUUID(req.TenantID) || !mnoCodeRE.MatchString(req.MNOCode) ||
		!wholesalePeriodRE.MatchString(req.Period) || req.CommittedMinor < 0 {
		http.Error(w, "tenant_id, mno_code, period(YYYY-MM) and committed_minor >= 0 required", http.StatusBadRequest)
		return
	}
	if req.Currency == "" {
		req.Currency = "ZAR"
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		http.Error(w, "Idempotency-Key is required (max 200 chars)", http.StatusBadRequest)
		return
	}
	hash := requestHash(req)
	var existingID, existingHash string
	err := s.pool.QueryRow(r.Context(),
		`SELECT commitment_id::text, request_hash FROM wholesale_commitments
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, req.TenantID, key).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != hash {
			http.Error(w, "idempotency key already used with a different payload", http.StatusConflict)
			return
		}
		s.writeCommitment(w, r, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.err500(r.Context(), w, err)
		return
	}
	var id string
	err = s.pool.QueryRow(r.Context(),
		`INSERT INTO wholesale_commitments (tenant_id, mno_code, period, committed_minor, currency, created_by, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8) RETURNING commitment_id::text`,
		req.TenantID, req.MNOCode, req.Period, req.CommittedMinor, req.Currency, userID, key, hash).Scan(&id)
	if isUniqueViolation(err) {
		http.Error(w, "a commitment for this tenant, MNO and period already exists", http.StatusConflict)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	s.writeCommitment(w, r, id, http.StatusCreated)
}

func (s *IdentityServer) ListWholesaleCommitments(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	scope := managementTenant(role, ownTenant, r.URL.Query().Get("tenant_id"))
	query := `SELECT c.commitment_id::text, c.tenant_id::text, c.mno_code, c.period, c.committed_minor,
	                 COALESCE(SUM(a.allocated_minor), 0)::bigint,
	                 c.committed_minor - COALESCE(SUM(a.allocated_minor), 0)::bigint,
	                 c.currency, c.created_at
	          FROM wholesale_commitments c LEFT JOIN wholesale_allocations a ON a.commitment_id = c.commitment_id`
	clauses := []string{}
	args := []any{}
	if scope != "" {
		if !validUUID(scope) {
			http.Error(w, "invalid tenant_id", http.StatusBadRequest)
			return
		}
		args = append(args, scope)
		clauses = append(clauses, "c.tenant_id = $1::uuid")
	}
	if period := r.URL.Query().Get("period"); period != "" {
		if !wholesalePeriodRE.MatchString(period) {
			http.Error(w, "invalid period", http.StatusBadRequest)
			return
		}
		args = append(args, period)
		clauses = append(clauses, "c.period = $"+strconv.Itoa(len(args)))
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` GROUP BY c.commitment_id ORDER BY c.period DESC, c.created_at`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []wholesaleCommitmentJSON{}
	for rows.Next() {
		var c wholesaleCommitmentJSON
		if err := rows.Scan(&c.CommitmentID, &c.TenantID, &c.MNOCode, &c.Period, &c.CommittedMinor,
			&c.AllocatedMinor, &c.RemainingMinor, &c.Currency, &c.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateWholesaleAllocation splits pool capacity to one MVNO tenant. The
// commitment row is locked so concurrent allocations cannot over-allocate.
func (s *IdentityServer) CreateWholesaleAllocation(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		CommitmentID         string `json:"commitment_id"`
		MVNOTenantID         string `json:"mvno_tenant_id"`
		AllocatedMinor       int64  `json:"allocated_minor"`
		Tier                 string `json:"tier"`
		WholesaleRatePerUnit string `json:"wholesale_rate_per_unit"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !validUUID(req.CommitmentID) || !validUUID(req.MVNOTenantID) || req.AllocatedMinor < 0 || req.WholesaleRatePerUnit == "" {
		http.Error(w, "commitment_id, mvno_tenant_id, allocated_minor >= 0 and wholesale_rate_per_unit required", http.StatusBadRequest)
		return
	}
	if req.Tier == "" {
		req.Tier = "standard"
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		http.Error(w, "Idempotency-Key is required (max 200 chars)", http.StatusBadRequest)
		return
	}
	hash := requestHash(req)

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var committed, allocated int64
	query := `SELECT committed_minor,
	                 (SELECT COALESCE(SUM(allocated_minor), 0) FROM wholesale_allocations WHERE commitment_id = c.commitment_id)
	          FROM wholesale_commitments c WHERE c.commitment_id = $1::uuid`
	args := []any{req.CommitmentID}
	if role != "admin" {
		query += ` AND c.tenant_id = $2::uuid`
		args = append(args, ownTenant)
	}
	query += ` FOR UPDATE`
	err = tx.QueryRow(r.Context(), query, args...).Scan(&committed, &allocated)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "commitment not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	var existingID, existingHash string
	err = tx.QueryRow(r.Context(),
		`SELECT allocation_id::text, request_hash FROM wholesale_allocations
		 WHERE commitment_id = $1::uuid AND idempotency_key = $2`, req.CommitmentID, key).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != hash {
			http.Error(w, "idempotency key already used with a different payload", http.StatusConflict)
			return
		}
		_ = tx.Rollback(context.Background())
		var a wholesaleAllocationJSON
		if err := s.pool.QueryRow(r.Context(),
			`SELECT allocation_id::text, commitment_id::text, mvno_tenant_id::text, allocated_minor, tier,
			        wholesale_rate_per_unit::text, created_at FROM wholesale_allocations WHERE allocation_id = $1::uuid`,
			existingID).Scan(&a.AllocationID, &a.CommitmentID, &a.MVNOTenantID, &a.AllocatedMinor, &a.Tier,
			&a.WholesaleRatePerUnit, &a.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.err500(r.Context(), w, err)
		return
	}
	var mvnoExists bool
	if err := tx.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM tenants WHERE tenant_id = $1::uuid)`, req.MVNOTenantID).Scan(&mvnoExists); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !mvnoExists {
		http.Error(w, "mvno_tenant_id not found", http.StatusBadRequest)
		return
	}
	if allocated+req.AllocatedMinor > committed {
		http.Error(w, "allocation exceeds the committed pool", http.StatusConflict)
		return
	}
	var a wholesaleAllocationJSON
	err = tx.QueryRow(r.Context(),
		`INSERT INTO wholesale_allocations
		     (commitment_id, mvno_tenant_id, allocated_minor, tier, wholesale_rate_per_unit, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $5::numeric, $6, $7)
		 RETURNING allocation_id::text, commitment_id::text, mvno_tenant_id::text, allocated_minor, tier,
		           wholesale_rate_per_unit::text, created_at`,
		req.CommitmentID, req.MVNOTenantID, req.AllocatedMinor, req.Tier, req.WholesaleRatePerUnit, key, hash).
		Scan(&a.AllocationID, &a.CommitmentID, &a.MVNOTenantID, &a.AllocatedMinor, &a.Tier,
			&a.WholesaleRatePerUnit, &a.CreatedAt)
	if isUniqueViolation(err) {
		http.Error(w, "this MVNO already has an allocation on the commitment", http.StatusConflict)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *IdentityServer) ListWholesaleAllocations(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	commitmentID := r.URL.Query().Get("commitment_id")
	if !validUUID(commitmentID) {
		http.Error(w, "commitment_id must be a UUID", http.StatusBadRequest)
		return
	}
	query := `SELECT a.allocation_id::text, a.commitment_id::text, a.mvno_tenant_id::text, a.allocated_minor,
	                 a.tier, a.wholesale_rate_per_unit::text, a.created_at
	          FROM wholesale_allocations a JOIN wholesale_commitments c ON c.commitment_id = a.commitment_id
	          WHERE a.commitment_id = $1::uuid`
	args := []any{commitmentID}
	if role != "admin" {
		args = append(args, ownTenant)
		query += ` AND c.tenant_id = $2::uuid`
	}
	query += ` ORDER BY a.created_at, a.allocation_id`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []wholesaleAllocationJSON{}
	for rows.Next() {
		var a wholesaleAllocationJSON
		if err := rows.Scan(&a.AllocationID, &a.CommitmentID, &a.MVNOTenantID, &a.AllocatedMinor,
			&a.Tier, &a.WholesaleRatePerUnit, &a.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
