package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// MVNX onboarding: one atomic, idempotent flow creates the MVNO tenant, its
// first admin, an optional commission rule, an optional wholesale allocation
// and a notification sender profile. Catalogue's product catalog and rate card
// are global in this model, so there is no per-tenant catalog to clone. The
// sender profile is read by notifications through the token-guarded
// GET /internal/sender-profile route.

type mvnxOnboardRequest struct {
	TenantName            string `json:"tenant_name"`
	AdminEmail            string `json:"admin_email"`
	AdminPassword         string `json:"admin_password"`
	ParentTenantID        string `json:"parent_tenant_id"`
	FromAddress           string `json:"from_address"`
	ReplyTo               string `json:"reply_to"`
	CommissionRateBPS     int32  `json:"commission_rate_bps"`
	WholesaleCommitmentID string `json:"wholesale_commitment_id"`
	AllocatedMinor        int64  `json:"allocated_minor"`
	Tier                  string `json:"tier"`
	WholesaleRatePerUnit  string `json:"wholesale_rate_per_unit"`
}

type mvnxOnboardJSON struct {
	OnboardingID          string  `json:"onboarding_id"`
	TenantID              string  `json:"tenant_id"`
	ParentTenantID        *string `json:"parent_tenant_id"`
	AdminUserID           string  `json:"admin_user_id"`
	CommissionRuleID      *string `json:"commission_rule_id"`
	WholesaleAllocationID *string `json:"wholesale_allocation_id"`
	FromAddress           string  `json:"from_address"`
}

// onboardCanonical excludes the password: the replay fingerprint must never
// depend on (or retain) a credential.
type onboardCanonical struct {
	Operation            string `json:"operation"`
	TenantName           string `json:"tenant_name"`
	AdminEmail           string `json:"admin_email"`
	ParentTenantID       string `json:"parent_tenant_id"`
	FromAddress          string `json:"from_address"`
	CommissionRateBPS    int32  `json:"commission_rate_bps"`
	CommitmentID         string `json:"wholesale_commitment_id"`
	AllocatedMinor       int64  `json:"allocated_minor"`
	Tier                 string `json:"tier"`
	WholesaleRatePerUnit string `json:"wholesale_rate_per_unit"`
}

func onboardHash(c onboardCanonical) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func writeOnboarding(w http.ResponseWriter, r *http.Request, s *IdentityServer, id string, code int) {
	var out mvnxOnboardJSON
	err := s.pool.QueryRow(r.Context(),
		`SELECT onboarding_id::text, tenant_id::text, parent_tenant_id::text, admin_user_id::text,
		        commission_rule_id::text, wholesale_allocation_id::text, from_address
		 FROM mvnx_onboardings WHERE onboarding_id = $1::uuid`, id).Scan(
		&out.OnboardingID, &out.TenantID, &out.ParentTenantID, &out.AdminUserID,
		&out.CommissionRuleID, &out.WholesaleAllocationID, &out.FromAddress)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, code, out)
}

// OnboardMVNXTenant creates a complete MVNO tenant in one transaction. A
// replay with the same Idempotency-Key and payload returns the first result.
func (s *IdentityServer) OnboardMVNXTenant(w http.ResponseWriter, r *http.Request) {
	actorID, role, _, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req mvnxOnboardRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantName = strings.TrimSpace(req.TenantName)
	req.AdminEmail = strings.TrimSpace(req.AdminEmail)
	req.ParentTenantID = strings.TrimSpace(req.ParentTenantID)
	req.FromAddress = strings.TrimSpace(req.FromAddress)
	req.Tier = strings.TrimSpace(req.Tier)
	if req.TenantName == "" || req.AdminEmail == "" || len(req.AdminPassword) < 8 {
		http.Error(w, "tenant_name, admin_email and admin_password (8+ chars) required", http.StatusBadRequest)
		return
	}
	if _, err := mail.ParseAddress(req.AdminEmail); err != nil {
		http.Error(w, "invalid admin_email", http.StatusBadRequest)
		return
	}
	if req.FromAddress != "" {
		if _, err := mail.ParseAddress(req.FromAddress); err != nil {
			http.Error(w, "invalid from_address", http.StatusBadRequest)
			return
		}
	}
	if req.CommissionRateBPS < 0 || req.CommissionRateBPS > 10000 {
		http.Error(w, "commission_rate_bps must be 0..10000", http.StatusBadRequest)
		return
	}
	if req.ParentTenantID != "" && !validUUID(req.ParentTenantID) {
		http.Error(w, "invalid parent_tenant_id", http.StatusBadRequest)
		return
	}
	if req.WholesaleCommitmentID != "" {
		if !validUUID(req.WholesaleCommitmentID) || req.AllocatedMinor <= 0 || req.WholesaleRatePerUnit == "" {
			http.Error(w, "wholesale_commitment_id needs allocated_minor > 0 and wholesale_rate_per_unit", http.StatusBadRequest)
			return
		}
		if req.Tier == "" {
			req.Tier = "standard"
		}
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		http.Error(w, "Idempotency-Key is required (max 200 chars)", http.StatusBadRequest)
		return
	}
	hash := onboardHash(onboardCanonical{
		Operation: "onboard_mvnx", TenantName: req.TenantName, AdminEmail: req.AdminEmail,
		ParentTenantID: req.ParentTenantID, FromAddress: req.FromAddress,
		CommissionRateBPS: req.CommissionRateBPS, CommitmentID: req.WholesaleCommitmentID,
		AllocatedMinor: req.AllocatedMinor, Tier: req.Tier, WholesaleRatePerUnit: req.WholesaleRatePerUnit,
	})
	var existingID, existingHash string
	err := s.pool.QueryRow(r.Context(),
		`SELECT onboarding_id::text, request_hash FROM mvnx_onboardings WHERE idempotency_key = $1`,
		key).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != hash {
			http.Error(w, "idempotency key already used with a different payload", http.StatusConflict)
			return
		}
		writeOnboarding(w, r, s, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.err500(r.Context(), w, err)
		return
	}

	hashBytes, err := bcrypt.GenerateFromPassword([]byte(req.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var parent any
	if req.ParentTenantID != "" {
		parent = req.ParentTenantID
	}
	var tenantID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO tenants (name, parent_tenant_id, tenant_class) VALUES ($1, $2::uuid, 'mvno')
		 RETURNING tenant_id::text`, req.TenantName, parent).Scan(&tenantID); err != nil {
		if isUniqueViolation(err) {
			http.Error(w, "tenant name already exists", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	var adminID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO users (tenant_id, email, password_hash, role)
		 VALUES ($1::uuid, $2, $3, 'admin') RETURNING user_id::text`,
		tenantID, req.AdminEmail, string(hashBytes)).Scan(&adminID); err != nil {
		if isUniqueViolation(err) {
			http.Error(w, "admin_email already exists", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	var commissionID, allocationID any
	if req.CommissionRateBPS > 0 {
		var id string
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO commission_rules (tenant_id, rate_bps, effective_from, created_by)
			 VALUES ($1::uuid, $2, now(), $3::uuid) RETURNING commission_rule_id::text`,
			tenantID, req.CommissionRateBPS, actorID).Scan(&id); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		commissionID = id
	}
	if req.WholesaleCommitmentID != "" {
		var committed, allocated int64
		var poolTenant string
		if err := tx.QueryRow(r.Context(),
			`SELECT c.committed_minor,
			        (SELECT COALESCE(SUM(allocated_minor), 0) FROM wholesale_allocations WHERE commitment_id = c.commitment_id),
			        c.tenant_id::text
			 FROM wholesale_commitments c WHERE c.commitment_id = $1::uuid FOR UPDATE`,
			req.WholesaleCommitmentID).Scan(&committed, &allocated, &poolTenant); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "wholesale commitment not found", http.StatusBadRequest)
				return
			}
			s.err500(r.Context(), w, err)
			return
		}
		if req.ParentTenantID != "" && poolTenant != req.ParentTenantID {
			http.Error(w, "commitment belongs to another tenant", http.StatusBadRequest)
			return
		}
		if allocated+req.AllocatedMinor > committed {
			http.Error(w, "allocation exceeds the committed pool", http.StatusConflict)
			return
		}
		var id string
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO wholesale_allocations
			     (commitment_id, mvno_tenant_id, allocated_minor, tier, wholesale_rate_per_unit, idempotency_key, request_hash)
			 VALUES ($1::uuid, $2::uuid, $3, $4, $5::numeric, $6, $7) RETURNING allocation_id::text`,
			req.WholesaleCommitmentID, tenantID, req.AllocatedMinor, req.Tier,
			req.WholesaleRatePerUnit, key, hash).Scan(&id); err != nil {
			if isUniqueViolation(err) {
				http.Error(w, "wholesale allocation already exists", http.StatusConflict)
				return
			}
			s.err500(r.Context(), w, err)
			return
		}
		allocationID = id
	}
	if req.FromAddress != "" {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO notification_sender_profiles (tenant_id, from_address, reply_to)
			 VALUES ($1::uuid, $2, $3)`, tenantID, req.FromAddress, req.ReplyTo); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
	}
	var onboardingID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO mvnx_onboardings
		     (tenant_id, parent_tenant_id, admin_user_id, commission_rule_id,
		      wholesale_allocation_id, from_address, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7, $8)
		 RETURNING onboarding_id::text`,
		tenantID, parent, adminID, commissionID, allocationID, req.FromAddress, key, hash).Scan(&onboardingID); err != nil {
		if isUniqueViolation(err) {
			http.Error(w, "idempotency key already used", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeOnboarding(w, r, s, onboardingID, http.StatusCreated)
}
