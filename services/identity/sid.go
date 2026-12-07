package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-5][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func validUUID(v string) bool { return uuidRE.MatchString(v) }

// authenticateManager permits the tenant administration roles and rejects
// plain users. It writes the HTTP error when the caller is not admitted.
func (s *IdentityServer) authenticateManager(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
	userID, role, tenantID, err := s.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return "", "", "", false
	}
	if role == "user" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return "", "", "", false
	}
	return userID, role, tenantID, true
}

func managementTenant(role, ownTenant, requested string) string {
	if role != "admin" {
		return ownTenant
	}
	return requested
}

// tenantDepth returns zero for a root tenant and one more than its parent's
// depth otherwise. parent_tenant_id is immutable, so the hierarchy is acyclic.
func (s *IdentityServer) tenantDepth(ctx context.Context, tenantID string) (int, bool, error) {
	var depth int
	err := s.pool.QueryRow(ctx,
		`WITH RECURSIVE ancestry(tenant_id, parent_tenant_id, depth) AS (
		     SELECT tenant_id, parent_tenant_id, 0 FROM tenants WHERE tenant_id = $1::uuid
		     UNION ALL
		     SELECT a.tenant_id, t.parent_tenant_id, a.depth + 1
		     FROM ancestry a JOIN tenants t ON t.tenant_id = a.parent_tenant_id
		 )
		 SELECT depth FROM ancestry ORDER BY depth DESC LIMIT 1`, tenantID).Scan(&depth)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return depth, err == nil, err
}

type partyJSON struct {
	PartyID     string    `json:"party_id"`
	TenantID    string    `json:"tenant_id"`
	PartyType   string    `json:"party_type"`
	DisplayName string    `json:"display_name"`
	Roles       []string  `json:"roles"`
	CreatedAt   time.Time `json:"created_at"`
}

func validPartyType(v string) bool { return v == "individual" || v == "organisation" }
func validPartyRole(v string) bool { return v == "customer" || v == "reseller" || v == "supplier" }

// CreateParty creates a SID party and its initial party roles atomically.
func (s *IdentityServer) CreateParty(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		TenantID      string     `json:"tenant_id"`
		PartyType     string     `json:"party_type"`
		DisplayName   string     `json:"display_name"`
		Roles         []string   `json:"roles"`
		EffectiveFrom *time.Time `json:"effective_from"`
		EffectiveTo   *time.Time `json:"effective_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantID = managementTenant(role, ownTenant, req.TenantID)
	if !validUUID(req.TenantID) || !validPartyType(req.PartyType) || strings.TrimSpace(req.DisplayName) == "" {
		http.Error(w, "tenant_id, party_type(individual|organisation), display_name required", http.StatusBadRequest)
		return
	}
	if len(req.Roles) == 0 {
		req.Roles = []string{"customer"}
	}
	seen := map[string]bool{}
	for _, partyRole := range req.Roles {
		if !validPartyRole(partyRole) || seen[partyRole] {
			http.Error(w, "roles must be unique customer|reseller|supplier values", http.StatusBadRequest)
			return
		}
		seen[partyRole] = true
	}
	from := time.Now()
	if req.EffectiveFrom != nil {
		from = *req.EffectiveFrom
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(from) {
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

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	p := partyJSON{TenantID: req.TenantID, PartyType: req.PartyType,
		DisplayName: strings.TrimSpace(req.DisplayName), Roles: req.Roles}
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO parties (tenant_id, party_type, display_name)
		 VALUES ($1::uuid, $2, $3) RETURNING party_id::text, created_at`,
		p.TenantID, p.PartyType, p.DisplayName).Scan(&p.PartyID, &p.CreatedAt); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	for _, partyRole := range p.Roles {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO party_roles (party_id, tenant_id, role_type, effective_from, effective_to)
			 VALUES ($1::uuid, $2::uuid, $3, $4, $5)`,
			p.PartyID, p.TenantID, partyRole, from, req.EffectiveTo); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *IdentityServer) ListParties(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	scope := managementTenant(role, ownTenant, r.URL.Query().Get("tenant_id"))
	query := `SELECT p.party_id::text, p.tenant_id::text, p.party_type, p.display_name,
	                 COALESCE(array_agg(pr.role_type ORDER BY pr.role_type)
	                   FILTER (WHERE pr.role_type IS NOT NULL), '{}'), p.created_at
	          FROM parties p LEFT JOIN party_roles pr
	            ON pr.party_id = p.party_id AND pr.tenant_id = p.tenant_id`
	args := []any{}
	if scope != "" {
		if !validUUID(scope) {
			http.Error(w, "invalid tenant_id", http.StatusBadRequest)
			return
		}
		query += ` WHERE p.tenant_id = $1::uuid`
		args = append(args, scope)
	}
	query += ` GROUP BY p.party_id, p.tenant_id, p.party_type, p.display_name, p.created_at
	           ORDER BY p.display_name, p.party_id`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []partyJSON{}
	for rows.Next() {
		var p partyJSON
		if err := rows.Scan(&p.PartyID, &p.TenantID, &p.PartyType, &p.DisplayName, &p.Roles, &p.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type billingAccountJSON struct {
	BillingAccountID string     `json:"billing_account_id"`
	TenantID         string     `json:"tenant_id"`
	PartyID          string     `json:"party_id"`
	Name             string     `json:"name"`
	State            string     `json:"state"`
	EffectiveFrom    time.Time  `json:"effective_from"`
	EffectiveTo      *time.Time `json:"effective_to"`
	CreatedAt        time.Time  `json:"created_at"`
}

func (s *IdentityServer) CreateBillingAccount(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		TenantID      string     `json:"tenant_id"`
		PartyID       string     `json:"party_id"`
		Name          string     `json:"name"`
		EffectiveFrom *time.Time `json:"effective_from"`
		EffectiveTo   *time.Time `json:"effective_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantID = managementTenant(role, ownTenant, req.TenantID)
	if !validUUID(req.TenantID) || !validUUID(req.PartyID) || strings.TrimSpace(req.Name) == "" {
		http.Error(w, "tenant_id, party_id, name required", http.StatusBadRequest)
		return
	}
	from := time.Now()
	if req.EffectiveFrom != nil {
		from = *req.EffectiveFrom
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(from) {
		http.Error(w, "effective_to must be after effective_from", http.StatusBadRequest)
		return
	}
	var customer bool
	if err := s.pool.QueryRow(r.Context(),
		`SELECT EXISTS(
		     SELECT 1 FROM party_roles
		     WHERE party_id = $1::uuid AND tenant_id = $2::uuid AND role_type = 'customer')`,
		req.PartyID, req.TenantID).Scan(&customer); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !customer {
		http.Error(w, "party with customer role in tenant required", http.StatusBadRequest)
		return
	}
	b := billingAccountJSON{TenantID: req.TenantID, PartyID: req.PartyID,
		Name: strings.TrimSpace(req.Name), State: "active", EffectiveFrom: from, EffectiveTo: req.EffectiveTo}
	if err := s.pool.QueryRow(r.Context(),
		`INSERT INTO billing_accounts (tenant_id, party_id, name, effective_from, effective_to)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		 RETURNING billing_account_id::text, created_at`,
		b.TenantID, b.PartyID, b.Name, b.EffectiveFrom, b.EffectiveTo).
		Scan(&b.BillingAccountID, &b.CreatedAt); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *IdentityServer) ListBillingAccounts(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	scope := managementTenant(role, ownTenant, r.URL.Query().Get("tenant_id"))
	partyID := r.URL.Query().Get("party_id")
	query := `SELECT billing_account_id::text, tenant_id::text, party_id::text,
	                 name, state, effective_from, effective_to, created_at FROM billing_accounts`
	clauses := []string{}
	args := []any{}
	if scope != "" {
		if !validUUID(scope) {
			http.Error(w, "invalid tenant_id", http.StatusBadRequest)
			return
		}
		args = append(args, scope)
		clauses = append(clauses, `tenant_id = $1::uuid`)
	}
	if partyID != "" {
		if !validUUID(partyID) {
			http.Error(w, "invalid party_id", http.StatusBadRequest)
			return
		}
		args = append(args, partyID)
		clauses = append(clauses, `party_id = $`+strconv.Itoa(len(args))+`::uuid`)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY created_at, billing_account_id`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []billingAccountJSON{}
	for rows.Next() {
		var b billingAccountJSON
		if err := rows.Scan(&b.BillingAccountID, &b.TenantID, &b.PartyID, &b.Name,
			&b.State, &b.EffectiveFrom, &b.EffectiveTo, &b.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PatchBillingAccount implements the active <-> suspended lifecycle and the
// terminal closed state, plus effective-window updates.
func (s *IdentityServer) PatchBillingAccount(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("billing_account_id")
	if !validUUID(id) {
		http.Error(w, "invalid billing_account_id", http.StatusBadRequest)
		return
	}
	var req struct {
		State       string          `json:"state"`
		EffectiveTo json.RawMessage `json:"effective_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.State == "" && len(req.EffectiveTo) == 0 {
		http.Error(w, "state or effective_to required", http.StatusBadRequest)
		return
	}
	if req.State != "" && req.State != "active" && req.State != "suspended" && req.State != "closed" {
		http.Error(w, "invalid state", http.StatusBadRequest)
		return
	}
	var suppliedEffectiveTo *time.Time
	if len(req.EffectiveTo) > 0 && string(req.EffectiveTo) != "null" {
		var value time.Time
		if err := json.Unmarshal(req.EffectiveTo, &value); err != nil {
			http.Error(w, "invalid effective_to", http.StatusBadRequest)
			return
		}
		suppliedEffectiveTo = &value
	}

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var b billingAccountJSON
	if err := tx.QueryRow(r.Context(),
		`SELECT billing_account_id::text, tenant_id::text, party_id::text, name, state,
		        effective_from, effective_to, created_at
		 FROM billing_accounts WHERE billing_account_id = $1::uuid FOR UPDATE`, id).
		Scan(&b.BillingAccountID, &b.TenantID, &b.PartyID, &b.Name, &b.State,
			&b.EffectiveFrom, &b.EffectiveTo, &b.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
		} else {
			s.err500(r.Context(), w, err)
		}
		return
	}
	if role != "admin" && b.TenantID != ownTenant {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if b.State == "closed" {
		http.Error(w, "closed billing account is terminal", http.StatusConflict)
		return
	}
	if len(req.EffectiveTo) > 0 {
		b.EffectiveTo = suppliedEffectiveTo
		if b.EffectiveTo != nil && !b.EffectiveTo.After(b.EffectiveFrom) {
			http.Error(w, "effective_to must be after effective_from", http.StatusBadRequest)
			return
		}
	}
	if req.State != "" {
		b.State = req.State
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE billing_accounts SET state = $2, effective_to = $3 WHERE billing_account_id = $1::uuid`,
		id, b.State, b.EffectiveTo); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *IdentityServer) billingAccountInTenant(ctx context.Context, billingAccountID, tenantID string) (bool, error) {
	if !validUUID(billingAccountID) || !validUUID(tenantID) {
		return false, nil
	}
	var exists bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM billing_accounts
		 WHERE billing_account_id = $1::uuid AND tenant_id = $2::uuid)`,
		billingAccountID, tenantID).Scan(&exists)
	return exists, err
}

const accountColumns = `a.account_id, a.tenant_id::text, a.billing_account_id::text, b.party_id::text`

func scanAccount(row pgx.Row) (accountJSON, error) {
	var a accountJSON
	err := row.Scan(&a.AccountID, &a.TenantID, &a.BillingAccountID, &a.PartyID)
	return a, err
}

func (s *IdentityServer) accountByID(ctx context.Context, accountID string) (accountJSON, error) {
	return scanAccount(s.pool.QueryRow(ctx,
		`SELECT `+accountColumns+` FROM accounts a
		 LEFT JOIN billing_accounts b
		   ON b.billing_account_id = a.billing_account_id AND b.tenant_id = a.tenant_id
		 WHERE a.account_id = $1`, accountID))
}

func (s *IdentityServer) listAccounts(ctx context.Context, tenantID, grantedUser string) ([]accountJSON, error) {
	query := `SELECT ` + accountColumns + ` FROM accounts a`
	args := []any{tenantID}
	if grantedUser != "" {
		query += ` JOIN account_access aa
		   ON aa.account_id = a.account_id AND aa.tenant_id = a.tenant_id AND aa.user_id = $2::uuid`
		args = append(args, grantedUser)
	}
	query += ` LEFT JOIN billing_accounts b
		   ON b.billing_account_id = a.billing_account_id AND b.tenant_id = a.tenant_id
		 WHERE a.tenant_id = $1::uuid ORDER BY a.account_id`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []accountJSON{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PatchAccount attaches or detaches the optional SID billing account. A JSON
// null detaches; omitting billing_account_id is rejected as an empty patch.
func (s *IdentityServer) PatchAccount(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	raw, present := body["billing_account_id"]
	if !present {
		http.Error(w, "billing_account_id required (string or null)", http.StatusBadRequest)
		return
	}
	var billingAccountID *string
	if string(raw) != "null" {
		var id string
		if err := json.Unmarshal(raw, &id); err != nil || !validUUID(id) {
			http.Error(w, "invalid billing_account_id", http.StatusBadRequest)
			return
		}
		billingAccountID = &id
	}
	a, err := s.accountByID(r.Context(), r.PathValue("account_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if role != "admin" && a.TenantID != ownTenant {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if billingAccountID != nil {
		ok, err := s.billingAccountInTenant(r.Context(), *billingAccountID, a.TenantID)
		if err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		if !ok {
			http.Error(w, "billing account not found in tenant", http.StatusBadRequest)
			return
		}
	}
	var value any
	if billingAccountID != nil {
		value = *billingAccountID
	}
	if _, err := s.pool.Exec(r.Context(),
		`UPDATE accounts SET billing_account_id = $2::uuid WHERE account_id = $1`,
		a.AccountID, value); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	a, err = s.accountByID(r.Context(), a.AccountID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

type accountAccessJSON struct {
	AccountID  string    `json:"account_id"`
	UserID     string    `json:"user_id"`
	TenantID   string    `json:"tenant_id"`
	AccessRole string    `json:"access_role"`
	GrantedBy  string    `json:"granted_by"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *IdentityServer) managedAccount(w http.ResponseWriter, r *http.Request, role, ownTenant string) (accountJSON, bool) {
	a, err := s.accountByID(r.Context(), r.PathValue("account_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return accountJSON{}, false
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return accountJSON{}, false
	}
	if role != "admin" && a.TenantID != ownTenant {
		http.Error(w, "forbidden", http.StatusForbidden)
		return accountJSON{}, false
	}
	return a, true
}

func (s *IdentityServer) GrantAccountAccess(w http.ResponseWriter, r *http.Request) {
	grantedBy, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	a, ok := s.managedAccount(w, r, role, ownTenant)
	if !ok {
		return
	}
	var req struct {
		UserID     string `json:"user_id"`
		AccessRole string `json:"access_role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !validUUID(req.UserID) ||
		(req.AccessRole != "owner" && req.AccessRole != "viewer") {
		http.Error(w, "user_id and access_role(owner|viewer) required", http.StatusBadRequest)
		return
	}
	var sameTenant bool
	if err := s.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM users WHERE user_id = $1::uuid AND tenant_id = $2::uuid)`,
		req.UserID, a.TenantID).Scan(&sameTenant); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !sameTenant {
		http.Error(w, "target user must belong to the account tenant", http.StatusBadRequest)
		return
	}
	var grant accountAccessJSON
	if err := s.pool.QueryRow(r.Context(),
		`INSERT INTO account_access (account_id, user_id, tenant_id, access_role, granted_by)
		 VALUES ($1, $2::uuid, $3::uuid, $4, $5::uuid)
		 ON CONFLICT (account_id, user_id) DO UPDATE
		   SET access_role = EXCLUDED.access_role, granted_by = EXCLUDED.granted_by
		 RETURNING account_id, user_id::text, tenant_id::text, access_role, granted_by::text, created_at`,
		a.AccountID, req.UserID, a.TenantID, req.AccessRole, grantedBy).
		Scan(&grant.AccountID, &grant.UserID, &grant.TenantID, &grant.AccessRole, &grant.GrantedBy, &grant.CreatedAt); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, grant)
}

func (s *IdentityServer) ListAccountAccess(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	a, ok := s.managedAccount(w, r, role, ownTenant)
	if !ok {
		return
	}
	rows, err := s.pool.Query(r.Context(),
		`SELECT account_id, user_id::text, tenant_id::text, access_role, granted_by::text, created_at
		 FROM account_access WHERE account_id = $1 ORDER BY user_id`, a.AccountID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []accountAccessJSON{}
	for rows.Next() {
		var grant accountAccessJSON
		if err := rows.Scan(&grant.AccountID, &grant.UserID, &grant.TenantID,
			&grant.AccessRole, &grant.GrantedBy, &grant.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, grant)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *IdentityServer) RevokeAccountAccess(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	a, ok := s.managedAccount(w, r, role, ownTenant)
	if !ok {
		return
	}
	userID := r.PathValue("user_id")
	if !validUUID(userID) {
		http.Error(w, "invalid user_id", http.StatusBadRequest)
		return
	}
	tag, err := s.pool.Exec(r.Context(),
		`DELETE FROM account_access WHERE account_id = $1 AND user_id = $2::uuid`, a.AccountID, userID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// MyAccounts lists only the caller's explicit grants, regardless of role.
func (s *IdentityServer) MyAccounts(w http.ResponseWriter, r *http.Request) {
	userID, _, tenantID, err := s.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	accounts, err := s.listAccounts(r.Context(), tenantID, userID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, accounts)
}
