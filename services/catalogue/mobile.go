package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"

	mnogatewaypb "omnifoni/mnogateway/gen/mnogatewaypb"
)

// mnoDispatcher is the narrow MNO gateway surface catalogue needs; the real
// client is mnogatewaypb.MNOGatewayClient.
type mnoDispatcher interface {
	SubmitOperation(ctx context.Context, in *mnogatewaypb.SubmitOperationRequest, opts ...grpc.CallOption) (*mnogatewaypb.SubmitOperationResponse, error)
	SubmitFNOOperation(ctx context.Context, in *mnogatewaypb.FNOOperationRequest, opts ...grpc.CallOption) (*mnogatewaypb.FNOOperationResponse, error)
}

// mobileActivation is one requested mobile resource that became active.
type mobileActivation struct {
	ResourceID string
	MNO        string
	MSISDN     string
	IMSI       string
	ICCID      string
}

func (m mobileActivation) subject() string {
	for _, v := range []string{m.MSISDN, m.ICCID, m.IMSI} {
		if v != "" {
			return v
		}
	}
	return m.ResourceID
}

// dispatchMobile asks the MNO gateway to run one carrier command. The
// idempotency key is stable for the same logical transition, so a retried
// order never duplicates the request at the carrier.
func dispatchMobile(ctx context.Context, d mnoDispatcher, operation, key string, act mobileActivation) error {
	if d == nil {
		return errors.New("mno_gateway_unavailable")
	}
	if act.MNO == "" {
		return nil
	}
	payload, _ := json.Marshal(map[string]string{
		"resource_id": act.ResourceID, "msisdn": act.MSISDN,
		"imsi": act.IMSI, "iccid": act.ICCID,
	})
	_, err := d.SubmitOperation(ctx, &mnogatewaypb.SubmitOperationRequest{
		MnoCode: act.MNO, Operation: operation, IdempotencyKey: key,
		SubjectId: act.subject(), PayloadJson: string(payload),
	})
	return err
}

// dispatchFNO asks the fixed-access gateway to run one FNO command. The key is
// stable for the same logical transition, so a retried order or lifecycle
// change never duplicates the request at the operator.
func dispatchFNO(ctx context.Context, d mnoDispatcher, operation, key, fnoCode, subject, payload string) error {
	if d == nil {
		return errors.New("fno_gateway_unavailable")
	}
	if fnoCode == "" {
		return nil
	}
	if payload == "" {
		payload = "{}"
	}
	_, err := d.SubmitFNOOperation(ctx, &mnogatewaypb.FNOOperationRequest{
		FnoCode: fnoCode, Operation: operation, IdempotencyKey: key,
		SubjectId: subject, PayloadJson: payload,
	})
	return err
}

// Mobile network inventory (SIM/eSIM/MSISDN) and the RICA activation gate.
// A mobile row shares its primary key with the SID resource row, so orders and
// service_resources keep referencing the generic resource id.

var mobileKinds = map[string]bool{"sim_card": true, "esim_profile": true, "msisdn": true}

var mobileLifecycleStates = map[string]bool{
	"available": true, "reserved": true, "rica_pending": true,
	"active": true, "suspended": true, "retired": true,
}

// mobileTransitions is forward-only; retired is terminal. Reaching active is
// what the RICA gate protects.
var mobileTransitions = map[string]map[string]bool{
	"available":    {"reserved": true, "retired": true},
	"reserved":     {"available": true, "rica_pending": true, "retired": true},
	"rica_pending": {"active": true, "reserved": true, "retired": true},
	"active":       {"suspended": true, "retired": true},
	"suspended":    {"active": true, "retired": true},
}

var portInStatuses = map[string]bool{"none": true, "requested": true, "in_progress": true, "ported": true, "rejected": true}

var portInTransitions = map[string]map[string]bool{
	"none":        {"requested": true},
	"requested":   {"in_progress": true, "rejected": true},
	"in_progress": {"ported": true, "rejected": true},
	"rejected":    {"requested": true},
}

// mobileResourceState is the SID summary kept on resources.state.
func mobileResourceState(lifecycle string) string {
	switch lifecycle {
	case "reserved", "rica_pending":
		return "reserved"
	case "active", "suspended":
		return "active"
	case "retired":
		return "retired"
	}
	return "available"
}

var digitsRE = regexp.MustCompile(`^[0-9]+$`)

func normalizeDigits(v string) string {
	v = strings.TrimSpace(v)
	return strings.NewReplacer(" ", "", "-", "").Replace(v)
}

// validateMobileIdentifier enforces the per-kind length windows. Empty values
// are allowed for optional identifiers; the kind-specific NOT NULL checks are
// in the migration.
func validateMobileIdentifier(label, value string, minLen, maxLen int) (string, bool) {
	v := normalizeDigits(value)
	if v == "" {
		return "", true
	}
	if len(v) < minLen || len(v) > maxLen || !digitsRE.MatchString(v) {
		return "", false
	}
	return v, true
}

type mobileResourceJSON struct {
	ResourceID     string    `json:"resource_id"`
	ResourceKind   string    `json:"resource_kind"`
	ICCID          *string   `json:"iccid"`
	IMSI           *string   `json:"imsi"`
	MSISDN         *string   `json:"msisdn"`
	EID            *string   `json:"eid"`
	MNOCode        string    `json:"mno_code"`
	PortInStatus   string    `json:"port_in_status"`
	LifecycleState string    `json:"lifecycle_state"`
	TenantID       string    `json:"tenant_id"`
	AccountID      *string   `json:"account_id"`
	ServiceID      *string   `json:"service_id"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type mobileResourceEventJSON struct {
	EventID          int64     `json:"event_id"`
	ResourceID       string    `json:"resource_id"`
	FromState        *string   `json:"from_state"`
	ToState          string    `json:"to_state"`
	FromPortInStatus *string   `json:"from_port_in_status"`
	ToPortInStatus   *string   `json:"to_port_in_status"`
	Reason           string    `json:"reason"`
	Actor            string    `json:"actor"`
	CreatedAt        time.Time `json:"created_at"`
}

const mobileColumns = `resource_id::text, resource_kind, iccid, imsi, msisdn, eid, mno_code,
	port_in_status, lifecycle_state, tenant_id::text, account_id, service_id::text, created_at, updated_at`

func scanMobile(row pgx.Row) (mobileResourceJSON, error) {
	var v mobileResourceJSON
	err := row.Scan(&v.ResourceID, &v.ResourceKind, &v.ICCID, &v.IMSI, &v.MSISDN, &v.EID,
		&v.MNOCode, &v.PortInStatus, &v.LifecycleState, &v.TenantID, &v.AccountID, &v.ServiceID,
		&v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func (a *httpAPI) mobileByID(w http.ResponseWriter, r *http.Request, id string) (mobileResourceJSON, bool) {
	record, err := scanMobile(a.pool.QueryRow(r.Context(),
		`SELECT `+mobileColumns+` FROM mobile_resources WHERE resource_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "mobile resource not found")
		return mobileResourceJSON{}, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read mobile resource failed")
		return mobileResourceJSON{}, false
	}
	return record, true
}

type mobileCreateRequest struct {
	ResourceKind            string `json:"resource_kind"`
	ResourceSpecificationID string `json:"resource_specification_id"`
	ICCID                   string `json:"iccid"`
	IMSI                    string `json:"imsi"`
	MSISDN                  string `json:"msisdn"`
	EID                     string `json:"eid"`
	MNOCode                 string `json:"mno_code"`
	TenantID                string `json:"tenant_id"`
	AccountID               string `json:"account_id"`
}

func (a *httpAPI) createMobileResource(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var req mobileCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.ResourceKind = strings.TrimSpace(req.ResourceKind)
	req.MNOCode = strings.ToLower(strings.TrimSpace(req.MNOCode))
	req.AccountID = strings.TrimSpace(req.AccountID)
	if !mobileKinds[req.ResourceKind] || !validInventoryUUID(req.ResourceSpecificationID) || !validInventoryUUID(req.TenantID) {
		writeErr(w, http.StatusBadRequest, "resource_kind(sim_card|esim_profile|msisdn), resource_specification_id and tenant_id required")
		return
	}
	if req.MNOCode != "" && (len(req.MNOCode) > 16 || !regexp.MustCompile(`^[a-z0-9_]+$`).MatchString(req.MNOCode)) {
		writeErr(w, http.StatusBadRequest, "mno_code must be a short lowercase token")
		return
	}
	iccid, ok1 := validateMobileIdentifier("iccid", req.ICCID, 18, 22)
	imsi, ok2 := validateMobileIdentifier("imsi", req.IMSI, 14, 16)
	msisdn, ok3 := validateMobileIdentifier("msisdn", req.MSISDN, 5, 15)
	eid, ok4 := validateMobileIdentifier("eid", req.EID, 32, 32)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		writeErr(w, http.StatusBadRequest, "invalid mobile identifier")
		return
	}
	switch req.ResourceKind {
	case "sim_card":
		if iccid == "" || imsi == "" {
			writeErr(w, http.StatusBadRequest, "sim_card requires iccid and imsi")
			return
		}
	case "esim_profile":
		if eid == "" {
			writeErr(w, http.StatusBadRequest, "esim_profile requires eid")
			return
		}
	case "msisdn":
		if msisdn == "" {
			writeErr(w, http.StatusBadRequest, "msisdn resource requires msisdn")
			return
		}
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" || len(idempotencyKey) > 200 {
		writeErr(w, http.StatusBadRequest, "Idempotency-Key is required (max 200 chars)")
		return
	}
	canonical, _ := json.Marshal(req)
	sum := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(sum[:])
	var existingID, existingHash string
	err := a.pool.QueryRow(r.Context(),
		`SELECT resource_id::text, request_hash FROM mobile_resources
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, req.TenantID, idempotencyKey).
		Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		record, found := a.mobileByID(w, r, existingID)
		if found {
			writeJSON(w, http.StatusOK, record)
		}
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read mobile replay failed")
		return
	}
	if !a.requireReference(w, r, resourceSpecKind, req.ResourceSpecificationID, true, "resource specification") {
		return
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create mobile resource failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	name := req.ResourceKind
	for _, v := range []string{msisdn, iccid, eid} {
		if v != "" {
			name += " " + v
			break
		}
	}
	var resourceID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO resources (resource_specification_id, name, state)
		 VALUES ($1::uuid, $2, 'available') RETURNING resource_id::text`,
		req.ResourceSpecificationID, name).Scan(&resourceID); err != nil {
		writeErr(w, http.StatusInternalServerError, "create mobile resource failed")
		return
	}
	var accountID any
	if req.AccountID != "" {
		accountID = req.AccountID
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO mobile_resources
		     (resource_id, resource_kind, iccid, imsi, msisdn, eid, mno_code, tenant_id,
		      account_id, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''),
		         $7, $8::uuid, $9, $10, $11)`,
		resourceID, req.ResourceKind, iccid, imsi, msisdn, eid, req.MNOCode,
		req.TenantID, accountID, idempotencyKey, requestHash); err != nil {
		if isOrderUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "mobile identifier already allocated or concurrent request")
			return
		}
		writeErr(w, http.StatusInternalServerError, "create mobile resource failed")
		return
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO mobile_resource_events (resource_id, from_state, to_state, actor)
		 VALUES ($1::uuid, NULL, 'available', $2)`, resourceID, me.Email); err != nil {
		writeErr(w, http.StatusInternalServerError, "record mobile event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create mobile resource failed")
		return
	}
	record, found := a.mobileByID(w, r, resourceID)
	if found {
		writeJSON(w, http.StatusCreated, record)
	}
}

func (a *httpAPI) listMobileResources(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	query := `SELECT ` + mobileColumns + ` FROM mobile_resources`
	clauses := []string{}
	args := []any{}
	add := func(column, value string, isUUID bool) {
		args = append(args, value)
		if isUUID {
			clauses = append(clauses, column+" = $"+strconv.Itoa(len(args))+"::uuid")
			return
		}
		clauses = append(clauses, column+" = $"+strconv.Itoa(len(args)))
	}
	q := r.URL.Query()
	if kind := q.Get("resource_kind"); kind != "" {
		if !mobileKinds[kind] {
			writeErr(w, http.StatusBadRequest, "invalid resource_kind")
			return
		}
		add("resource_kind", kind, false)
	}
	if state := q.Get("lifecycle_state"); state != "" {
		if !mobileLifecycleStates[state] {
			writeErr(w, http.StatusBadRequest, "invalid lifecycle_state")
			return
		}
		add("lifecycle_state", state, false)
	}
	for _, f := range []struct{ parameter, column string }{
		{"tenant_id", "tenant_id"}, {"service_id", "service_id"},
	} {
		if value := q.Get(f.parameter); value != "" {
			if !validInventoryUUID(value) {
				writeErr(w, http.StatusBadRequest, "invalid "+f.parameter)
				return
			}
			add(f.column, value, true)
		}
	}
	if msisdn := normalizeDigits(q.Get("msisdn")); msisdn != "" {
		add("msisdn", msisdn, false)
	}
	if account := strings.TrimSpace(q.Get("account_id")); account != "" {
		add("account_id", account, false)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, resource_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list mobile resources failed")
		return
	}
	defer rows.Close()
	out := []mobileResourceJSON{}
	for rows.Next() {
		record, err := scanMobile(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list mobile resources failed")
			return
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list mobile resources failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getMobileResource(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	if record, found := a.mobileByID(w, r, id); found {
		writeJSON(w, http.StatusOK, record)
	}
}

func (a *httpAPI) patchMobileResource(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		LifecycleState string `json:"lifecycle_state"`
		PortInStatus   string `json:"port_in_status"`
		Reason         string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.LifecycleState == "" && req.PortInStatus == "" {
		writeErr(w, http.StatusBadRequest, "lifecycle_state or port_in_status required")
		return
	}
	if req.LifecycleState != "" && !mobileLifecycleStates[req.LifecycleState] {
		writeErr(w, http.StatusBadRequest, "invalid lifecycle_state")
		return
	}
	if req.PortInStatus != "" && !portInStatuses[req.PortInStatus] {
		writeErr(w, http.StatusBadRequest, "invalid port_in_status")
		return
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update mobile resource failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	current, err := scanMobile(tx.QueryRow(r.Context(),
		`SELECT `+mobileColumns+` FROM mobile_resources WHERE resource_id = $1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "mobile resource not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update mobile resource failed")
		return
	}
	if current.LifecycleState == "retired" {
		writeErr(w, http.StatusConflict, "retired mobile resource is immutable")
		return
	}
	targetLifecycle := current.LifecycleState
	if req.LifecycleState != "" && req.LifecycleState != current.LifecycleState {
		if !mobileTransitions[current.LifecycleState][req.LifecycleState] {
			writeErr(w, http.StatusConflict, "invalid lifecycle transition")
			return
		}
		targetLifecycle = req.LifecycleState
	}
	targetPortIn := current.PortInStatus
	if req.PortInStatus != "" && req.PortInStatus != current.PortInStatus {
		if !portInTransitions[current.PortInStatus][req.PortInStatus] {
			writeErr(w, http.StatusConflict, "invalid port-in transition")
			return
		}
		targetPortIn = req.PortInStatus
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE mobile_resources SET lifecycle_state = $2, port_in_status = $3, updated_at = now()
		 WHERE resource_id = $1::uuid`, id, targetLifecycle, targetPortIn); err != nil {
		writeErr(w, http.StatusInternalServerError, "update mobile resource failed")
		return
	}
	// Keep the SID summary in step; retirement also closes the resource window.
	if _, err := tx.Exec(r.Context(),
		`UPDATE resources SET state = $2,
		     effective_to = CASE WHEN $2 = 'retired' THEN COALESCE(effective_to, now()) ELSE effective_to END
		 WHERE resource_id = $1::uuid`, id, mobileResourceState(targetLifecycle)); err != nil {
		writeErr(w, http.StatusInternalServerError, "update mobile resource failed")
		return
	}
	var eventID int64
	if targetLifecycle != current.LifecycleState || targetPortIn != current.PortInStatus {
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO mobile_resource_events
			     (resource_id, from_state, to_state, from_port_in_status, to_port_in_status, reason, actor)
			 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7) RETURNING event_id`,
			id, current.LifecycleState, targetLifecycle, current.PortInStatus, targetPortIn,
			strings.TrimSpace(req.Reason), me.Email).Scan(&eventID); err != nil {
			writeErr(w, http.StatusInternalServerError, "record mobile event failed")
			return
		}
	}
	// Carrier suspension/resume is dispatched inside the transaction: a
	// gateway failure rolls the lifecycle change back instead of leaving the
	// inventory and the host MNO out of step. The event id keeps the key
	// unique per transition while stable across retries of the same one.
	if a.mno != nil && current.MNOCode != "" && targetLifecycle != current.LifecycleState {
		operation, prefix := "", ""
		switch targetLifecycle {
		case "suspended":
			operation, prefix = "suspend_subscriber", "suspend"
		case "active":
			if current.LifecycleState == "suspended" {
				operation, prefix = "activate_subscriber", "resume"
			}
		}
		if operation != "" {
			act := mobileActivation{ResourceID: id, MNO: current.MNOCode}
			if current.MSISDN != nil {
				act.MSISDN = *current.MSISDN
			}
			if current.IMSI != nil {
				act.IMSI = *current.IMSI
			}
			if current.ICCID != nil {
				act.ICCID = *current.ICCID
			}
			if err := dispatchMobile(r.Context(), a.mno, operation, fmt.Sprintf("%s:%s:%d", prefix, id, eventID), act); err != nil {
				writeErr(w, http.StatusBadGateway, "mno gateway unavailable")
				return
			}
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "update mobile resource failed")
		return
	}
	if record, found := a.mobileByID(w, r, id); found {
		writeJSON(w, http.StatusOK, record)
	}
}

func (a *httpAPI) listMobileResourceEvents(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	if _, found := a.mobileByID(w, r, id); !found {
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT event_id, resource_id::text, from_state, to_state, from_port_in_status,
		        to_port_in_status, reason, actor, created_at
		 FROM mobile_resource_events WHERE resource_id = $1::uuid ORDER BY event_id`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list mobile events failed")
		return
	}
	defer rows.Close()
	out := []mobileResourceEventJSON{}
	for rows.Next() {
		var e mobileResourceEventJSON
		if err := rows.Scan(&e.EventID, &e.ResourceID, &e.FromState, &e.ToState,
			&e.FromPortInStatus, &e.ToPortInStatus, &e.Reason, &e.Actor, &e.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list mobile events failed")
			return
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list mobile events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// verifiedRICA asks identity for an unexpired verified RICA record of the
// order's customer party. It fails closed: an unavailable identity is a 502,
// and no valid record is a 403 rica_unverified.
func (a *httpAPI) verifiedRICA(w http.ResponseWriter, r *http.Request, tenantID, partyID string) (string, time.Time, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.identityBase+"/rica-verifications?tenant_id="+tenantID+"&party_id="+partyID+"&status=verified", nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return "", time.Time{}, false
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, err := a.client.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return "", time.Time{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return "", time.Time{}, false
	}
	var records []struct {
		ID        string     `json:"rica_verification_id"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&records); err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return "", time.Time{}, false
	}
	now := time.Now()
	bestID, bestExpiry := "", time.Time{}
	for _, record := range records {
		if record.ExpiresAt == nil || !record.ExpiresAt.After(now) {
			continue
		}
		if bestID == "" || record.ExpiresAt.After(bestExpiry) {
			bestID, bestExpiry = record.ID, *record.ExpiresAt
		}
	}
	if bestID == "" {
		writeErr(w, http.StatusForbidden, "rica_unverified")
		return "", time.Time{}, false
	}
	return bestID, bestExpiry, true
}

// requestedMobile reports whether any requested resource is a mobile one.
func (a *httpAPI) requestedMobile(ctx context.Context, resourceIDs []string) (bool, error) {
	if len(resourceIDs) == 0 {
		return false, nil
	}
	var exists bool
	err := a.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM mobile_resources WHERE resource_id = ANY($1::uuid[]))`,
		resourceIDs).Scan(&exists)
	return exists, err
}

// activateMobileResources marks the service's requested mobile resources
// active and logs the transition. It is idempotent: a retried provisioning
// finds them already active.
func activateMobileResources(ctx context.Context, tx pgx.Tx, serviceOrderID, serviceID string) ([]mobileActivation, error) {
	rows, err := tx.Query(ctx,
		`SELECT mr.resource_id::text, mr.lifecycle_state, mr.mno_code,
		        COALESCE(mr.msisdn, ''), COALESCE(mr.imsi, ''), COALESCE(mr.iccid, '')
		 FROM service_order_resources sor
		 JOIN mobile_resources mr ON mr.resource_id = sor.resource_id
		 WHERE sor.service_order_id = $1::uuid ORDER BY mr.resource_id FOR UPDATE OF mr`, serviceOrderID)
	if err != nil {
		return nil, fmt.Errorf("read mobile resources: %w", err)
	}
	type ref struct {
		id, state string
		act       mobileActivation
	}
	var refs []ref
	for rows.Next() {
		var x ref
		if err := rows.Scan(&x.id, &x.state, &x.act.MNO, &x.act.MSISDN, &x.act.IMSI, &x.act.ICCID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read mobile resource: %w", err)
		}
		x.act.ResourceID = x.id
		refs = append(refs, x)
	}
	rows.Close()
	activations := []mobileActivation{}
	for _, x := range refs {
		if x.state == "retired" {
			return nil, fmt.Errorf("mobile resource %s is retired", x.id)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE mobile_resources SET lifecycle_state = 'active', service_id = $2::uuid, updated_at = now()
			 WHERE resource_id = $1::uuid`, x.id, serviceID); err != nil {
			return nil, fmt.Errorf("activate mobile resource: %w", err)
		}
		if x.state != "active" {
			if _, err := tx.Exec(ctx,
				`INSERT INTO mobile_resource_events (resource_id, from_state, to_state, reason, actor)
				 VALUES ($1::uuid, $2, 'active', 'provisioned', 'system')`, x.id, x.state); err != nil {
				return nil, fmt.Errorf("record mobile activation: %w", err)
			}
		}
		activations = append(activations, x.act)
	}
	return activations, nil
}
