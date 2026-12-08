package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// This file exposes the SID party/customer anchors through a TMF-aligned
// resource model: TMF632 Individual/Organization over the parties table and
// TMF629 Customer over the customer party role. It is an alignment, not a
// conformance claim: href values are tenant-relative, tenant scoping is an
// Omni-Foni extension, and the error/response set is the slice the console
// needs rather than the complete TM Forum schema.

const (
	tmfIndividual   = "individual"
	tmfOrganization = "organisation"

	tmfCustomerBase = "/tmf-api/customer/v5/customer"
)

type tmfTimePeriod struct {
	StartDateTime *time.Time `json:"startDateTime,omitempty"`
	EndDateTime   *time.Time `json:"endDateTime,omitempty"`
}

type tmfError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Type    string `json:"@type"`
}

func writeTMFError(w http.ResponseWriter, status int, reason string) {
	writeJSON(w, status, tmfError{
		Code: strconv.Itoa(status), Message: http.StatusText(status), Reason: reason, Type: "Error"})
}

// tmfManager admits the tenant management roles and rejects plain users.
func (s *IdentityServer) tmfManager(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	_, role, tenantID, err := s.authenticateWithTenant(r)
	if err != nil {
		writeTMFError(w, http.StatusUnauthorized, "unauthorized")
		return "", "", false
	}
	if role == "user" {
		writeTMFError(w, http.StatusForbidden, "forbidden")
		return "", "", false
	}
	return role, tenantID, true
}

func tmfPartyResource(partyType string) (basePath, typeName string) {
	if partyType == tmfOrganization {
		return "/tmf-api/party/v5/organization", "Organization"
	}
	return "/tmf-api/party/v5/individual", "Individual"
}

func tmfStatus(from time.Time, to *time.Time, now time.Time) string {
	if now.Before(from) {
		return "initialized"
	}
	if to != nil && !now.Before(*to) {
		return "terminated"
	}
	return "active"
}

func tmfPeriod(from time.Time, to *time.Time) tmfTimePeriod {
	start := from
	return tmfTimePeriod{StartDateTime: &start, EndDateTime: to}
}

// tmfWindow normalises a request window to microseconds, the precision
// PostgreSQL timestamptz stores, so stored and echoed timestamps compare equal.
func tmfWindow(period *tmfTimePeriod, now time.Time) (time.Time, *time.Time, error) {
	from := now
	if period != nil && period.StartDateTime != nil {
		from = *period.StartDateTime
	}
	from = from.UTC().Truncate(time.Microsecond)
	var to *time.Time
	if period != nil && period.EndDateTime != nil {
		end := period.EndDateTime.UTC().Truncate(time.Microsecond)
		if !end.After(from) {
			return time.Time{}, nil, errors.New("validFor.endDateTime must be after startDateTime")
		}
		to = &end
	}
	return from, to, nil
}

type tmfPartyRecord struct {
	ID        string
	TenantID  string
	PartyType string
	Name      string
	From      time.Time
	To        *time.Time
}

func (s *IdentityServer) tmfPartyByID(ctx context.Context, id string) (tmfPartyRecord, error) {
	var p tmfPartyRecord
	err := s.pool.QueryRow(ctx,
		`SELECT party_id::text, tenant_id::text, party_type, display_name,
		        effective_from, effective_to
		 FROM parties WHERE party_id = $1::uuid`, id).
		Scan(&p.ID, &p.TenantID, &p.PartyType, &p.Name, &p.From, &p.To)
	return p, err
}

func (p tmfPartyRecord) response(now time.Time) tmfParty {
	base, typeName := tmfPartyResource(p.PartyType)
	return tmfParty{
		ID: p.ID, Href: base + "/" + p.ID, Name: p.Name,
		Status: tmfStatus(p.From, p.To, now), ValidFor: tmfPeriod(p.From, p.To), Type: typeName,
	}
}

type tmfParty struct {
	ID       string        `json:"id"`
	Href     string        `json:"href"`
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	ValidFor tmfTimePeriod `json:"validFor"`
	Type     string        `json:"@type"`
}

type tmfPartyReference struct {
	ID   string `json:"id"`
	Href string `json:"href"`
	Name string `json:"name"`
	Type string `json:"@type"`
}

type tmfBillingAccount struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	ValidFor tmfTimePeriod `json:"validFor"`
	Type     string        `json:"@type"`
}

type tmfCustomer struct {
	ID           string              `json:"id"`
	Href         string              `json:"href"`
	Name         string              `json:"name"`
	Status       string              `json:"status"`
	EngagedParty tmfPartyReference   `json:"engagedParty"`
	ValidFor     tmfTimePeriod       `json:"validFor"`
	Accounts     []tmfBillingAccount `json:"accounts"`
	Type         string              `json:"@type"`
}

// tmfCustomerRecord joins the customer role (public identity and validity) to
// its engaged party (name and organization/individual kind).
type tmfCustomerRecord struct {
	RoleID    string
	PartyID   string
	TenantID  string
	Name      string
	PartyType string
	From      time.Time
	To        *time.Time
}

const tmfCustomerColumns = `
	pr.party_role_id::text, pr.party_id::text, pr.tenant_id::text,
	p.display_name, p.party_type, pr.effective_from, pr.effective_to`

const tmfCustomerFrom = `
	FROM party_roles pr
	JOIN parties p ON p.party_id = pr.party_id AND p.tenant_id = pr.tenant_id
	WHERE pr.role_type = 'customer'`

func scanTMFCustomerRecord(row pgx.Row, extra ...any) (tmfCustomerRecord, error) {
	var c tmfCustomerRecord
	targets := []any{&c.RoleID, &c.PartyID, &c.TenantID, &c.Name, &c.PartyType, &c.From, &c.To}
	err := row.Scan(append(targets, extra...)...)
	return c, err
}

func (s *IdentityServer) tmfCustomerRecordByID(ctx context.Context, id string) (tmfCustomerRecord, error) {
	return scanTMFCustomerRecord(s.pool.QueryRow(ctx,
		`SELECT `+tmfCustomerColumns+tmfCustomerFrom+` AND pr.party_role_id = $1::uuid`, id))
}

func (s *IdentityServer) tmfCustomerResponse(ctx context.Context, c tmfCustomerRecord) (tmfCustomer, error) {
	base, typeName := tmfPartyResource(c.PartyType)
	customer := tmfCustomer{
		ID: c.RoleID, Href: tmfCustomerBase + "/" + c.RoleID, Name: c.Name,
		Status: tmfStatus(c.From, c.To, time.Now()), ValidFor: tmfPeriod(c.From, c.To),
		EngagedParty: tmfPartyReference{ID: c.PartyID, Href: base + "/" + c.PartyID, Name: c.Name, Type: typeName},
		Accounts:     []tmfBillingAccount{}, Type: "Customer",
	}
	rows, err := s.pool.Query(ctx,
		`SELECT billing_account_id::text, name, state, effective_from, effective_to
		 FROM billing_accounts
		 WHERE party_id = $1::uuid AND tenant_id = $2::uuid
		 ORDER BY created_at, billing_account_id`, c.PartyID, c.TenantID)
	if err != nil {
		return customer, err
	}
	defer rows.Close()
	for rows.Next() {
		var account tmfBillingAccount
		var state string
		var from time.Time
		var to *time.Time
		if err := rows.Scan(&account.ID, &account.Name, &state, &from, &to); err != nil {
			return customer, err
		}
		account.Status = state
		account.ValidFor = tmfPeriod(from, to)
		account.Type = "BillingAccount"
		customer.Accounts = append(customer.Accounts, account)
	}
	return customer, rows.Err()
}

func (s *IdentityServer) writeTMFCustomer(w http.ResponseWriter, r *http.Request, roleID string, status int) {
	record, err := s.tmfCustomerRecordByID(r.Context(), roleID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "customer not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read customer failed")
		return
	}
	customer, err := s.tmfCustomerResponse(r.Context(), record)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read customer accounts failed")
		return
	}
	writeJSON(w, status, customer)
}

func (s *IdentityServer) writeTMFParty(w http.ResponseWriter, r *http.Request, partyID, partyType string, status int) {
	party, err := s.tmfPartyByID(r.Context(), partyID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read party failed")
		return
	}
	if party.PartyType != partyType {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	writeJSON(w, status, party.response(time.Now()))
}

// writeTMFResult renders the created resource for both a fresh 201 and an
// idempotent 200 replay.
func (s *IdentityServer) writeTMFResult(w http.ResponseWriter, r *http.Request, partyID, partyType string, customer bool, status int) {
	if customer {
		var roleID string
		if err := s.pool.QueryRow(r.Context(),
			`SELECT party_role_id::text FROM party_roles
			 WHERE party_id = $1::uuid AND role_type = 'customer'`, partyID).Scan(&roleID); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read customer role failed")
			return
		}
		s.writeTMFCustomer(w, r, roleID, status)
		return
	}
	s.writeTMFParty(w, r, partyID, partyType, status)
}

type tmfCreateRequest struct {
	Name     string         `json:"name"`
	ValidFor *tmfTimePeriod `json:"validFor"`
}

type tmfPartyTypeReference struct {
	Type string `json:"@type"`
}

type tmfCreateCustomerRequest struct {
	Name         string                 `json:"name"`
	EngagedParty *tmfPartyTypeReference `json:"engagedParty"`
	ValidFor     *tmfTimePeriod         `json:"validFor"`
}

type tmfPatchRequest struct {
	Name     *string        `json:"name"`
	ValidFor *tmfTimePeriod `json:"validFor"`
}

// tmfCanonicalRequest is the idempotency fingerprint. It hashes the caller's
// payload semantics (operation, name, party kind, requested window) rather than
// the resolved database row, so a replay that omits validFor stays identical.
type tmfCanonicalRequest struct {
	Operation string         `json:"operation"`
	Name      string         `json:"name"`
	PartyType string         `json:"partyType"`
	ValidFor  *tmfTimePeriod `json:"validFor"`
}

func tmfRequestHash(c tmfCanonicalRequest) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (s *IdentityServer) tmfIdempotentParty(ctx context.Context, tenantID, key string) (string, string, bool, error) {
	var id, hash string
	err := s.pool.QueryRow(ctx,
		`SELECT party_id::text, request_hash FROM parties
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

// createTMFParty creates a TMF Individual/Organization or, with customer=true,
// a party plus its customer role in one transaction.
func (s *IdentityServer) createTMFParty(w http.ResponseWriter, r *http.Request, partyType string, customer bool) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	tenantID := managementTenant(role, ownTenant, strings.TrimSpace(r.URL.Query().Get("tenant_id")))
	if !validUUID(tenantID) {
		writeTMFError(w, http.StatusBadRequest, "valid tenant_id is required")
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTMFError(w, http.StatusBadRequest, "Idempotency-Key is required")
		return
	}
	if len(idempotencyKey) > 200 {
		writeTMFError(w, http.StatusBadRequest, "Idempotency-Key is too long")
		return
	}

	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var name string
	var validFor *tmfTimePeriod
	if customer {
		var req tmfCreateCustomerRequest
		if err := decoder.Decode(&req); err != nil {
			writeTMFError(w, http.StatusBadRequest, "invalid json")
			return
		}
		name, validFor = strings.TrimSpace(req.Name), req.ValidFor
		if req.EngagedParty != nil && req.EngagedParty.Type != "" {
			switch req.EngagedParty.Type {
			case "Individual":
				partyType = tmfIndividual
			case "Organization", "Organisation":
				partyType = tmfOrganization
			default:
				writeTMFError(w, http.StatusBadRequest, "engagedParty.@type must be Individual or Organization")
				return
			}
		}
	} else {
		var req tmfCreateRequest
		if err := decoder.Decode(&req); err != nil {
			writeTMFError(w, http.StatusBadRequest, "invalid json")
			return
		}
		name, validFor = strings.TrimSpace(req.Name), req.ValidFor
	}
	if name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	from, to, err := tmfWindow(validFor, time.Now())
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}

	operation := partyType
	if customer {
		operation = "customer"
	}
	requestHash := tmfRequestHash(tmfCanonicalRequest{
		Operation: operation, Name: name, PartyType: partyType, ValidFor: validFor})

	existingID, existingHash, found, err := s.tmfIdempotentParty(r.Context(), tenantID, idempotencyKey)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		s.writeTMFResult(w, r, existingID, partyType, customer, http.StatusOK)
		return
	}

	var tenantExists bool
	if err := s.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM tenants WHERE tenant_id = $1::uuid)`, tenantID).Scan(&tenantExists); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "validate tenant failed")
		return
	}
	if !tenantExists {
		writeTMFError(w, http.StatusBadRequest, "tenant not found")
		return
	}

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create party failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var partyID string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO parties (tenant_id, party_type, display_name,
		                     idempotency_key, request_hash, effective_from, effective_to)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7)
		 RETURNING party_id::text`,
		tenantID, partyType, name, idempotencyKey, requestHash, from, to).Scan(&partyID)
	if isUniqueViolation(err) {
		// A concurrent identical request won the race: roll back and answer as
		// an idempotent replay (200) or a payload conflict (409).
		_ = tx.Rollback(r.Context())
		existingID, existingHash, found, readErr := s.tmfIdempotentParty(r.Context(), tenantID, idempotencyKey)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		s.writeTMFResult(w, r, existingID, partyType, customer, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create party failed")
		return
	}
	if customer {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO party_roles (party_id, tenant_id, role_type, effective_from, effective_to)
			 VALUES ($1::uuid, $2::uuid, 'customer', $3, $4)`,
			partyID, tenantID, from, to); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "create customer role failed")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create party failed")
		return
	}
	s.writeTMFResult(w, r, partyID, partyType, customer, http.StatusCreated)
}

func tmfPagination(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	offset, limit := 0, 100
	var err error
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 {
			writeTMFError(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return 0, 0, false
		}
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit <= 0 || limit > 1000 {
			writeTMFError(w, http.StatusBadRequest, "limit must be between 1 and 1000")
			return 0, 0, false
		}
	}
	return offset, limit, true
}

func (s *IdentityServer) listTMFParties(w http.ResponseWriter, r *http.Request, partyType string) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	offset, limit, ok := tmfPagination(w, r)
	if !ok {
		return
	}
	clauses := []string{"party_type = $1"}
	args := []any{partyType}
	if scope := managementTenant(role, ownTenant, strings.TrimSpace(r.URL.Query().Get("tenant_id"))); scope != "" {
		if !validUUID(scope) {
			writeTMFError(w, http.StatusBadRequest, "invalid tenant_id")
			return
		}
		args = append(args, scope)
		clauses = append(clauses, "tenant_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "display_name = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT party_id::text, tenant_id::text, party_type, display_name,
	                 effective_from, effective_to, count(*) OVER()
	          FROM parties WHERE ` + strings.Join(clauses, " AND ") +
		` ORDER BY created_at, party_id OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list parties failed")
		return
	}
	defer rows.Close()
	now := time.Now()
	out := []tmfParty{}
	total := 0
	for rows.Next() {
		var record tmfPartyRecord
		if err := rows.Scan(&record.ID, &record.TenantID, &record.PartyType, &record.Name,
			&record.From, &record.To, &total); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list parties failed")
			return
		}
		out = append(out, record.response(now))
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list parties failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (s *IdentityServer) listTMFCustomers(w http.ResponseWriter, r *http.Request) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	offset, limit, ok := tmfPagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if scope := managementTenant(role, ownTenant, strings.TrimSpace(r.URL.Query().Get("tenant_id"))); scope != "" {
		if !validUUID(scope) {
			writeTMFError(w, http.StatusBadRequest, "invalid tenant_id")
			return
		}
		args = append(args, scope)
		clauses = append(clauses, "pr.tenant_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "p.display_name = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT ` + tmfCustomerColumns + `, count(*) OVER() AS total` + tmfCustomerFrom
	if len(clauses) > 0 {
		query += ` AND ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY pr.created_at, pr.party_role_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list customers failed")
		return
	}
	records := []tmfCustomerRecord{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFCustomerRecord(rows, &totalValue)
		if err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list customers failed")
			return
		}
		total = totalValue
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list customers failed")
		return
	}
	rows.Close()
	out := []tmfCustomer{}
	for _, record := range records {
		customer, err := s.tmfCustomerResponse(r.Context(), record)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read customer accounts failed")
			return
		}
		out = append(out, customer)
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (s *IdentityServer) getTMFParty(w http.ResponseWriter, r *http.Request, partyType string) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	party, err := s.tmfPartyByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read party failed")
		return
	}
	if party.PartyType != partyType || (role != "admin" && party.TenantID != ownTenant) {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	writeJSON(w, http.StatusOK, party.response(time.Now()))
}

func (s *IdentityServer) getTMFCustomer(w http.ResponseWriter, r *http.Request) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	record, err := s.tmfCustomerRecordByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "customer not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read customer failed")
		return
	}
	if role != "admin" && record.TenantID != ownTenant {
		writeTMFError(w, http.StatusNotFound, "customer not found")
		return
	}
	customer, err := s.tmfCustomerResponse(r.Context(), record)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read customer accounts failed")
		return
	}
	writeJSON(w, http.StatusOK, customer)
}

func decodeTMFPatch(w http.ResponseWriter, r *http.Request) (tmfPatchRequest, bool) {
	var req tmfPatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return req, false
	}
	if req.Name == nil && req.ValidFor == nil {
		writeTMFError(w, http.StatusBadRequest, "name or validFor required")
		return req, false
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		writeTMFError(w, http.StatusBadRequest, "name must not be empty")
		return req, false
	}
	return req, true
}

// patchTMFParty replaces the supplied fields only. A validFor object replaces
// the whole window: an omitted endDateTime clears effective_to.
func (s *IdentityServer) patchTMFParty(w http.ResponseWriter, r *http.Request, partyType string) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	req, ok := decodeTMFPatch(w, r)
	if !ok {
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update party failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var record tmfPartyRecord
	err = tx.QueryRow(r.Context(),
		`SELECT party_id::text, tenant_id::text, party_type, display_name, effective_from, effective_to
		 FROM parties WHERE party_id = $1::uuid FOR UPDATE`, id).
		Scan(&record.ID, &record.TenantID, &record.PartyType, &record.Name, &record.From, &record.To)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update party failed")
		return
	}
	if record.PartyType != partyType || (role != "admin" && record.TenantID != ownTenant) {
		writeTMFError(w, http.StatusNotFound, "party not found")
		return
	}
	if req.Name != nil {
		record.Name = strings.TrimSpace(*req.Name)
	}
	if req.ValidFor != nil {
		from, to, err := tmfWindow(req.ValidFor, record.From)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, err.Error())
			return
		}
		record.From, record.To = from, to
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE parties SET display_name = $2, effective_from = $3, effective_to = $4
		 WHERE party_id = $1::uuid`, id, record.Name, record.From, record.To); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update party failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update party failed")
		return
	}
	writeJSON(w, http.StatusOK, record.response(time.Now()))
}

// patchTMFCustomer renames the engaged party and/or replaces the customer
// role's validity window; the party's own window is left untouched.
func (s *IdentityServer) patchTMFCustomer(w http.ResponseWriter, r *http.Request) {
	role, ownTenant, ok := s.tmfManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	req, ok := decodeTMFPatch(w, r)
	if !ok {
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update customer failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	record, err := scanTMFCustomerRecord(tx.QueryRow(r.Context(),
		`SELECT `+tmfCustomerColumns+tmfCustomerFrom+` AND pr.party_role_id = $1::uuid FOR UPDATE OF pr`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "customer not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update customer failed")
		return
	}
	if role != "admin" && record.TenantID != ownTenant {
		writeTMFError(w, http.StatusNotFound, "customer not found")
		return
	}
	if req.Name != nil {
		record.Name = strings.TrimSpace(*req.Name)
	}
	if req.ValidFor != nil {
		from, to, err := tmfWindow(req.ValidFor, record.From)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, err.Error())
			return
		}
		record.From, record.To = from, to
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE parties SET display_name = $2 WHERE party_id = $1::uuid`,
		record.PartyID, record.Name); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update customer party failed")
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE party_roles SET effective_from = $2, effective_to = $3 WHERE party_role_id = $1::uuid`,
		id, record.From, record.To); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update customer role failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update customer failed")
		return
	}
	s.writeTMFCustomer(w, r, id, http.StatusOK)
}

// Route wrappers keep the resource and party-kind distinction explicit in the
// mux registration, which the contract checker compares literally.
func (s *IdentityServer) CreateTMFIndividual(w http.ResponseWriter, r *http.Request) {
	s.createTMFParty(w, r, tmfIndividual, false)
}

func (s *IdentityServer) ListTMFIndividuals(w http.ResponseWriter, r *http.Request) {
	s.listTMFParties(w, r, tmfIndividual)
}

func (s *IdentityServer) GetTMFIndividual(w http.ResponseWriter, r *http.Request) {
	s.getTMFParty(w, r, tmfIndividual)
}

func (s *IdentityServer) PatchTMFIndividual(w http.ResponseWriter, r *http.Request) {
	s.patchTMFParty(w, r, tmfIndividual)
}

func (s *IdentityServer) CreateTMFOrganization(w http.ResponseWriter, r *http.Request) {
	s.createTMFParty(w, r, tmfOrganization, false)
}

func (s *IdentityServer) ListTMFOrganizations(w http.ResponseWriter, r *http.Request) {
	s.listTMFParties(w, r, tmfOrganization)
}

func (s *IdentityServer) GetTMFOrganization(w http.ResponseWriter, r *http.Request) {
	s.getTMFParty(w, r, tmfOrganization)
}

func (s *IdentityServer) PatchTMFOrganization(w http.ResponseWriter, r *http.Request) {
	s.patchTMFParty(w, r, tmfOrganization)
}

func (s *IdentityServer) CreateTMFCustomer(w http.ResponseWriter, r *http.Request) {
	s.createTMFParty(w, r, tmfIndividual, true)
}

func (s *IdentityServer) ListTMFCustomers(w http.ResponseWriter, r *http.Request) {
	s.listTMFCustomers(w, r)
}

func (s *IdentityServer) GetTMFCustomer(w http.ResponseWriter, r *http.Request) {
	s.getTMFCustomer(w, r)
}

func (s *IdentityServer) PatchTMFCustomer(w http.ResponseWriter, r *http.Request) {
	s.patchTMFCustomer(w, r)
}
