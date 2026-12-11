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

// RICA (Regulation of Interception of Communications and Provision of
// Communication-related Information Act) subscriber verification. The
// identity/passport number is never stored: the row keeps a masked display
// value and a peppered SHA-256 digest for matching.

var (
	ricaSAIDNumberRE = regexp.MustCompile(`^[0-9]{13}$`)
	ricaPassportRE   = regexp.MustCompile(`^[A-Z0-9]{5,20}$`)
)

var ricaStatuses = map[string]bool{"pending": true, "verified": true, "rejected": true, "expired": true}

var ricaProofStatuses = map[string]bool{"pending": true, "verified": true, "rejected": true}

// ricaTransitions is forward-only; rejected and expired are terminal.
var ricaTransitions = map[string]map[string]bool{
	"pending":  {"verified": true, "rejected": true, "expired": true},
	"verified": {"expired": true},
}

const ricaDefaultValidity = 365 * 24 * time.Hour

// normalizeRICADocument strips separators and validates the number against
// its document type. Only the normalized value is returned to the caller.
func normalizeRICADocument(documentType, number string) (string, bool) {
	n := strings.ToUpper(strings.TrimSpace(number))
	n = strings.NewReplacer(" ", "", "-", "").Replace(n)
	switch documentType {
	case "sa_id":
		return n, ricaSAIDNumberRE.MatchString(n)
	case "passport":
		return n, ricaPassportRE.MatchString(n)
	}
	return "", false
}

func maskRICADocument(normalized string) string {
	if len(normalized) <= 4 {
		return strings.Repeat("*", len(normalized))
	}
	return strings.Repeat("*", len(normalized)-4) + normalized[len(normalized)-4:]
}

func hashRICADocument(normalized string) string {
	sum := sha256.Sum256([]byte(env("IDENTITY_RICA_HASH_KEY", "dev-only") + ":" + normalized))
	return hex.EncodeToString(sum[:])
}

type ricaVerificationJSON struct {
	RICAVerificationID      string     `json:"rica_verification_id"`
	TenantID                string     `json:"tenant_id"`
	PartyID                 string     `json:"party_id"`
	Status                  string     `json:"status"`
	DocumentType            string     `json:"document_type"`
	DocumentReferenceMasked string     `json:"document_reference_masked"`
	ProofOfAddressStatus    string     `json:"proof_of_address_status"`
	VerifiedAt              *time.Time `json:"verified_at"`
	ExpiresAt               *time.Time `json:"expires_at"`
	VerifierActor           string     `json:"verifier_actor"`
	RetentionClass          string     `json:"retention_class"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

type ricaEventJSON struct {
	EventID            int64     `json:"event_id"`
	RICAVerificationID string    `json:"rica_verification_id"`
	FromStatus         *string   `json:"from_status"`
	ToStatus           string    `json:"to_status"`
	Reason             string    `json:"reason"`
	Actor              string    `json:"actor"`
	CreatedAt          time.Time `json:"created_at"`
}

const ricaColumns = `rica_verification_id::text, tenant_id::text, party_id::text, status,
	document_type, document_reference_masked, proof_of_address_status, verified_at,
	expires_at, verifier_actor, retention_class, created_at, updated_at`

func scanRICA(row pgx.Row) (ricaVerificationJSON, error) {
	var v ricaVerificationJSON
	err := row.Scan(&v.RICAVerificationID, &v.TenantID, &v.PartyID, &v.Status,
		&v.DocumentType, &v.DocumentReferenceMasked, &v.ProofOfAddressStatus, &v.VerifiedAt,
		&v.ExpiresAt, &v.VerifierActor, &v.RetentionClass, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

// ricaCanonicalRequest is the idempotency fingerprint: it uses the document
// digest, so the plaintext number never leaves the request.
type ricaCanonicalRequest struct {
	Operation    string `json:"operation"`
	PartyID      string `json:"party_id"`
	DocumentType string `json:"document_type"`
	DocumentHash string `json:"document_hash"`
}

func ricaRequestHash(c ricaCanonicalRequest) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (s *IdentityServer) ricaIdempotencyMatch(ctx context.Context, tenantID, key string) (string, string, bool, error) {
	var id, hash string
	err := s.pool.QueryRow(ctx,
		`SELECT rica_verification_id::text, request_hash FROM rica_verifications
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

func (s *IdentityServer) writeRICA(w http.ResponseWriter, r *http.Request, id string, status int) {
	record, err := scanRICA(s.pool.QueryRow(r.Context(),
		`SELECT `+ricaColumns+` FROM rica_verifications WHERE rica_verification_id = $1::uuid`, id))
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, status, record)
}

// CreateRICAVerification records a pending RICA check for a party. The caller
// proves nothing yet; verification happens through PatchRICAVerification.
func (s *IdentityServer) CreateRICAVerification(w http.ResponseWriter, r *http.Request) {
	userID, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	var req struct {
		TenantID             string `json:"tenant_id"`
		PartyID              string `json:"party_id"`
		DocumentType         string `json:"document_type"`
		DocumentNumber       string `json:"document_number"`
		ProofOfAddressStatus string `json:"proof_of_address_status"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.TenantID = managementTenant(role, ownTenant, strings.TrimSpace(req.TenantID))
	req.PartyID = strings.TrimSpace(req.PartyID)
	if !validUUID(req.TenantID) || !validUUID(req.PartyID) {
		http.Error(w, "tenant_id and party_id must be UUIDs", http.StatusBadRequest)
		return
	}
	normalized, ok := normalizeRICADocument(req.DocumentType, req.DocumentNumber)
	if !ok {
		http.Error(w, "document_type(sa_id|passport) and a valid document_number required", http.StatusBadRequest)
		return
	}
	proof := req.ProofOfAddressStatus
	if proof == "" {
		proof = "pending"
	}
	if !ricaProofStatuses[proof] {
		http.Error(w, "proof_of_address_status must be pending|verified|rejected", http.StatusBadRequest)
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" || len(idempotencyKey) > 200 {
		http.Error(w, "Idempotency-Key is required (max 200 chars)", http.StatusBadRequest)
		return
	}
	requestHash := ricaRequestHash(ricaCanonicalRequest{
		Operation: "create_rica", PartyID: req.PartyID, DocumentType: req.DocumentType,
		DocumentHash: hashRICADocument(normalized)})
	existingID, existingHash, found, err := s.ricaIdempotencyMatch(r.Context(), req.TenantID, idempotencyKey)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if found {
		if existingHash != requestHash {
			http.Error(w, "idempotency key already used with a different payload", http.StatusConflict)
			return
		}
		s.writeRICA(w, r, existingID, http.StatusOK)
		return
	}
	var partyExists bool
	if err := s.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM parties WHERE party_id = $1::uuid AND tenant_id = $2::uuid)`,
		req.PartyID, req.TenantID).Scan(&partyExists); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !partyExists {
		http.Error(w, "party not found", http.StatusBadRequest)
		return
	}

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO rica_verifications
		     (tenant_id, party_id, document_type, document_reference_masked,
		      document_reference_hash, proof_of_address_status, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)
		 RETURNING rica_verification_id::text`,
		req.TenantID, req.PartyID, req.DocumentType, maskRICADocument(normalized),
		hashRICADocument(normalized), proof, idempotencyKey, requestHash).Scan(&id)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO rica_verification_events (rica_verification_id, from_status, to_status, actor)
		 VALUES ($1::uuid, NULL, 'pending', $2)`, id, userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	s.writeRICA(w, r, id, http.StatusCreated)
}

// ListRICAVerifications returns records visible to the caller: admins any
// tenant (or all when tenant_id is omitted), resellers their own tenant.
func (s *IdentityServer) ListRICAVerifications(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	scope := managementTenant(role, ownTenant, r.URL.Query().Get("tenant_id"))
	query := `SELECT ` + ricaColumns + ` FROM rica_verifications`
	clauses := []string{}
	args := []any{}
	addUUID := func(column, value string) {
		args = append(args, value)
		clauses = append(clauses, column+" = $"+strconv.Itoa(len(args))+"::uuid")
	}
	addText := func(column, value string) {
		args = append(args, value)
		clauses = append(clauses, column+" = $"+strconv.Itoa(len(args)))
	}
	if scope != "" {
		if !validUUID(scope) {
			http.Error(w, "invalid tenant_id", http.StatusBadRequest)
			return
		}
		addUUID("tenant_id", scope)
	}
	if partyID := r.URL.Query().Get("party_id"); partyID != "" {
		if !validUUID(partyID) {
			http.Error(w, "invalid party_id", http.StatusBadRequest)
			return
		}
		addUUID("party_id", partyID)
	}
	if status := r.URL.Query().Get("status"); status != "" {
		if !ricaStatuses[status] {
			http.Error(w, "invalid status", http.StatusBadRequest)
			return
		}
		addText("status", status)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, rica_verification_id`
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []ricaVerificationJSON{}
	for rows.Next() {
		v, err := scanRICA(rows)
		if err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *IdentityServer) GetRICAVerification(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	query := `SELECT ` + ricaColumns + ` FROM rica_verifications WHERE rica_verification_id = $1::uuid`
	args := []any{id}
	if role != "admin" {
		query += ` AND tenant_id = $2::uuid`
		args = append(args, ownTenant)
	}
	v, err := scanRICA(s.pool.QueryRow(r.Context(), query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "RICA verification not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *IdentityServer) ListRICAVerificationEvents(w http.ResponseWriter, r *http.Request) {
	_, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	query := `SELECT 1 FROM rica_verifications WHERE rica_verification_id = $1::uuid`
	args := []any{id}
	if role != "admin" {
		query += ` AND tenant_id = $2::uuid`
		args = append(args, ownTenant)
	}
	var exists int
	if err := s.pool.QueryRow(r.Context(), query, args...).Scan(&exists); errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "RICA verification not found", http.StatusNotFound)
		return
	} else if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	rows, err := s.pool.Query(r.Context(),
		`SELECT event_id, rica_verification_id::text, from_status, to_status, reason, actor, created_at
		 FROM rica_verification_events WHERE rica_verification_id = $1::uuid ORDER BY event_id`, id)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []ricaEventJSON{}
	for rows.Next() {
		var e ricaEventJSON
		if err := rows.Scan(&e.EventID, &e.RICAVerificationID, &e.FromStatus, &e.ToStatus,
			&e.Reason, &e.Actor, &e.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PatchRICAVerification advances the verification state. verified requires a
// verified proof of address and stamps verified_at plus an expiry.
func (s *IdentityServer) PatchRICAVerification(w http.ResponseWriter, r *http.Request) {
	userID, role, ownTenant, ok := s.authenticateManager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validUUID(id) {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	var req struct {
		Status               string     `json:"status"`
		ProofOfAddressStatus string     `json:"proof_of_address_status"`
		VerifierActor        string     `json:"verifier_actor"`
		ExpiresAt            *time.Time `json:"expires_at"`
		Reason               string     `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Status == "" && req.ProofOfAddressStatus == "" && req.ExpiresAt == nil {
		http.Error(w, "status, proof_of_address_status or expires_at required", http.StatusBadRequest)
		return
	}
	if req.Status != "" && !ricaStatuses[req.Status] {
		http.Error(w, "invalid status", http.StatusBadRequest)
		return
	}
	if req.ProofOfAddressStatus != "" && !ricaProofStatuses[req.ProofOfAddressStatus] {
		http.Error(w, "invalid proof_of_address_status", http.StatusBadRequest)
		return
	}

	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	query := `SELECT ` + ricaColumns + ` FROM rica_verifications WHERE rica_verification_id = $1::uuid`
	args := []any{id}
	if role != "admin" {
		query += ` AND tenant_id = $2::uuid`
		args = append(args, ownTenant)
	}
	query += ` FOR UPDATE`
	current, err := scanRICA(tx.QueryRow(r.Context(), query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "RICA verification not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	status := current.Status
	if req.Status != "" && req.Status != current.Status {
		if !ricaTransitions[current.Status][req.Status] {
			http.Error(w, "invalid status transition", http.StatusConflict)
			return
		}
		status = req.Status
	}
	proof := current.ProofOfAddressStatus
	if req.ProofOfAddressStatus != "" {
		proof = req.ProofOfAddressStatus
	}
	verifiedAt := current.VerifiedAt
	expiresAt := current.ExpiresAt
	if status == "verified" && current.Status != "verified" {
		if proof != "verified" {
			http.Error(w, "verified RICA requires verified proof of address", http.StatusConflict)
			return
		}
		now := time.Now()
		verifiedAt = &now
		if req.ExpiresAt != nil {
			expiresAt = req.ExpiresAt
		} else {
			exp := now.Add(ricaDefaultValidity)
			expiresAt = &exp
		}
		if expiresAt != nil && !expiresAt.After(now) {
			http.Error(w, "expires_at must be in the future", http.StatusBadRequest)
			return
		}
	} else if req.ExpiresAt != nil {
		expiresAt = req.ExpiresAt
	}
	actor := strings.TrimSpace(req.VerifierActor)
	if actor == "" {
		actor = userID
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE rica_verifications SET status = $2, proof_of_address_status = $3,
		 verified_at = $4, expires_at = $5, verifier_actor = $6, updated_at = now()
		 WHERE rica_verification_id = $1::uuid`,
		id, status, proof, verifiedAt, expiresAt, actor); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if status != current.Status {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO rica_verification_events (rica_verification_id, from_status, to_status, reason, actor)
			 VALUES ($1::uuid, $2, $3, $4, $5)`,
			id, current.Status, status, strings.TrimSpace(req.Reason), actor); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	s.writeRICA(w, r, id, http.StatusOK)
}
