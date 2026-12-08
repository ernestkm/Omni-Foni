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
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	tmfProductSpecificationBase = "/tmf-api/productCatalogManagement/v4/productSpecification"
	tmfProductOfferingBase      = "/tmf-api/productCatalogManagement/v4/productOffering"

	tmfLifecycleDraft   = "In design"
	tmfLifecycleActive  = "Active"
	tmfLifecycleRetired = "Retired"
)

// TMF620 lifecycle values map onto the SID inventory state machine. States we
// do not model (In study, In test, Approved, Rejected, Obsolete) are rejected
// rather than silently guessed.
var tmfLifecycleToState = map[string]string{
	tmfLifecycleDraft:   "draft",
	tmfLifecycleActive:  "active",
	tmfLifecycleRetired: "retired",
}

func tmfLifecycle(state string) string {
	switch state {
	case "draft":
		return tmfLifecycleDraft
	case "active":
		return tmfLifecycleActive
	case "retired":
		return tmfLifecycleRetired
	}
	return state
}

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

// tmfAuthorize is the TMF-shaped counterpart of authorize; the identity check
// is shared so both surfaces enforce admin-only access identically.
func (a *httpAPI) tmfAuthorize(w http.ResponseWriter, r *http.Request) bool {
	if _, status, message := a.verifyAdmin(r); status != 0 {
		writeTMFError(w, status, message)
		return false
	}
	return true
}

// tmfCatalogueWindow normalises a request window to microseconds, the precision
// PostgreSQL timestamptz stores, so stored and echoed timestamps compare equal.
func tmfCatalogueWindow(period *tmfTimePeriod, fallback time.Time) (time.Time, *time.Time, error) {
	from := fallback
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

func tmfCataloguePeriod(from time.Time, to *time.Time) tmfTimePeriod {
	start := from
	return tmfTimePeriod{StartDateTime: &start, EndDateTime: to}
}

func tmfCataloguePagination(w http.ResponseWriter, r *http.Request) (int, int, bool) {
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

func tmfCatalogueIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		writeTMFError(w, http.StatusBadRequest, "Idempotency-Key is required")
		return "", false
	}
	if len(key) > 200 {
		writeTMFError(w, http.StatusBadRequest, "Idempotency-Key is too long")
		return "", false
	}
	return key, true
}

// tmfCatalogueCanonicalRequest is the idempotency fingerprint: the caller's
// payload semantics, not the resolved row, so an omitted description hashes the
// same as an explicit empty one.
type tmfCatalogueCanonicalRequest struct {
	Operation              string         `json:"operation"`
	Name                   string         `json:"name"`
	Description            string         `json:"description"`
	ValidFor               *tmfTimePeriod `json:"validFor,omitempty"`
	ProductSpecificationID string         `json:"productSpecificationId,omitempty"`
}

func tmfCatalogueRequestHash(c tmfCatalogueCanonicalRequest) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func isTMFUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

type tmfProductSpecificationCreate struct {
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	LifecycleStatus string         `json:"lifecycleStatus"`
	ValidFor        *tmfTimePeriod `json:"validFor"`
}

type tmfProductOfferingCreate struct {
	Name                 string              `json:"name"`
	Description          string              `json:"description"`
	LifecycleStatus      string              `json:"lifecycleStatus"`
	ValidFor             *tmfTimePeriod      `json:"validFor"`
	ProductSpecification *tmfReferenceCreate `json:"productSpecification"`
}

type tmfReferenceCreate struct {
	ID string `json:"id"`
}

type tmfCataloguePatch struct {
	Name            *string
	Description     *string
	LifecycleStatus *string
	ValidFor        *tmfTimePeriod
}

func decodeTMFCataloguePatch(w http.ResponseWriter, r *http.Request) (tmfCataloguePatch, bool) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return tmfCataloguePatch{}, false
	}
	var patch tmfCataloguePatch
	for key, raw := range body {
		switch key {
		case "name":
			if err := json.Unmarshal(raw, &patch.Name); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid name")
				return tmfCataloguePatch{}, false
			}
		case "description":
			if err := json.Unmarshal(raw, &patch.Description); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid description")
				return tmfCataloguePatch{}, false
			}
		case "lifecycleStatus":
			if err := json.Unmarshal(raw, &patch.LifecycleStatus); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid lifecycleStatus")
				return tmfCataloguePatch{}, false
			}
		case "validFor":
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &patch.ValidFor); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid validFor")
					return tmfCataloguePatch{}, false
				}
			}
		default:
			writeTMFError(w, http.StatusBadRequest,
				"only name, description, lifecycleStatus and validFor are mutable")
			return tmfCataloguePatch{}, false
		}
	}
	if patch.Name == nil && patch.Description == nil && patch.LifecycleStatus == nil && patch.ValidFor == nil {
		writeTMFError(w, http.StatusBadRequest,
			"at least one of name, description, lifecycleStatus, validFor is required")
		return tmfCataloguePatch{}, false
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) == "" {
		writeTMFError(w, http.StatusBadRequest, "name must not be empty")
		return tmfCataloguePatch{}, false
	}
	if patch.LifecycleStatus != nil {
		if _, ok := tmfLifecycleToState[*patch.LifecycleStatus]; !ok {
			writeTMFError(w, http.StatusBadRequest,
				"lifecycleStatus must be In design, Active or Retired")
			return tmfCataloguePatch{}, false
		}
	}
	return patch, true
}

type tmfSpecificationRecord struct {
	ID          string
	Name        string
	Description string
	State       string
	From        time.Time
	To          *time.Time
}

const tmfSpecificationColumns = `product_specification_id::text, name, description, state, effective_from, effective_to`

func scanTMFSpecification(row pgx.Row, extra ...any) (tmfSpecificationRecord, error) {
	var record tmfSpecificationRecord
	dest := []any{&record.ID, &record.Name, &record.Description, &record.State, &record.From, &record.To}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

func (record tmfSpecificationRecord) response() tmfProductSpecification {
	return tmfProductSpecification{
		ID: record.ID, Href: tmfProductSpecificationBase + "/" + record.ID,
		Name: record.Name, Description: record.Description,
		LifecycleStatus: tmfLifecycle(record.State),
		ValidFor:        tmfCataloguePeriod(record.From, record.To),
		Type:            "ProductSpecification",
	}
}

type tmfProductSpecification struct {
	ID              string        `json:"id"`
	Href            string        `json:"href"`
	Name            string        `json:"name"`
	Description     string        `json:"description"`
	LifecycleStatus string        `json:"lifecycleStatus"`
	ValidFor        tmfTimePeriod `json:"validFor"`
	Type            string        `json:"@type"`
}

type tmfSpecificationReference struct {
	ID   string `json:"id"`
	Href string `json:"href"`
	Name string `json:"name"`
	Type string `json:"@type"`
}

type tmfProductOffering struct {
	ID                   string                    `json:"id"`
	Href                 string                    `json:"href"`
	Name                 string                    `json:"name"`
	Description          string                    `json:"description"`
	LifecycleStatus      string                    `json:"lifecycleStatus"`
	IsSellable           bool                      `json:"isSellable"`
	ValidFor             tmfTimePeriod             `json:"validFor"`
	ProductSpecification tmfSpecificationReference `json:"productSpecification"`
	Type                 string                    `json:"@type"`
}

type tmfOfferingRecord struct {
	ID                string
	Name              string
	Description       string
	State             string
	From              time.Time
	To                *time.Time
	SpecificationID   string
	SpecificationName string
}

const tmfOfferingColumns = `o.product_offering_id::text, o.name, o.description, o.state,
	o.effective_from, o.effective_to, o.product_specification_id::text, s.name`

const tmfOfferingFrom = ` FROM product_offerings o
	JOIN product_specifications s ON s.product_specification_id = o.product_specification_id`

func scanTMFOffering(row pgx.Row, extra ...any) (tmfOfferingRecord, error) {
	var record tmfOfferingRecord
	dest := []any{&record.ID, &record.Name, &record.Description, &record.State,
		&record.From, &record.To, &record.SpecificationID, &record.SpecificationName}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

func (record tmfOfferingRecord) response() tmfProductOffering {
	return tmfProductOffering{
		ID: record.ID, Href: tmfProductOfferingBase + "/" + record.ID,
		Name: record.Name, Description: record.Description,
		LifecycleStatus: tmfLifecycle(record.State),
		IsSellable:      record.State == "active",
		ValidFor:        tmfCataloguePeriod(record.From, record.To),
		ProductSpecification: tmfSpecificationReference{
			ID:   record.SpecificationID,
			Href: tmfProductSpecificationBase + "/" + record.SpecificationID,
			Name: record.SpecificationName, Type: "ProductSpecificationRef",
		},
		Type: "ProductOffering",
	}
}

func (a *httpAPI) fetchTMFSpecification(r *http.Request, id string, forUpdate bool) (tmfSpecificationRecord, error) {
	query := `SELECT ` + tmfSpecificationColumns + ` FROM product_specifications
		WHERE product_specification_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	return scanTMFSpecification(a.pool.QueryRow(r.Context(), query, id))
}

func (a *httpAPI) fetchTMFOffering(r *http.Request, id string, forUpdate bool) (tmfOfferingRecord, error) {
	query := `SELECT ` + tmfOfferingColumns + tmfOfferingFrom + `
		WHERE o.product_offering_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE OF o`
	}
	return scanTMFOffering(a.pool.QueryRow(r.Context(), query, id))
}

func (a *httpAPI) writeTMFSpecification(w http.ResponseWriter, r *http.Request, id string, status int) {
	record, err := a.fetchTMFSpecification(r, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product specification not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read product specification failed")
		return
	}
	writeJSON(w, status, record.response())
}

func (a *httpAPI) writeTMFOffering(w http.ResponseWriter, r *http.Request, id string, status int) {
	record, err := a.fetchTMFOffering(r, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product offering not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read product offering failed")
		return
	}
	writeJSON(w, status, record.response())
}

func (a *httpAPI) tmfSpecificationByKey(ctx context.Context, key string) (string, string, bool, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT product_specification_id::text, request_hash FROM product_specifications
		 WHERE idempotency_key = $1`, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

func (a *httpAPI) tmfOfferingByKey(ctx context.Context, key string) (string, string, bool, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT product_offering_id::text, request_hash FROM product_offerings
		 WHERE idempotency_key = $1`, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

func (a *httpAPI) CreateTMFProductSpecification(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfProductSpecificationCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.LifecycleStatus != "" && req.LifecycleStatus != tmfLifecycleDraft {
		writeTMFError(w, http.StatusBadRequest, "lifecycleStatus must be In design on create")
		return
	}
	from, to, err := tmfCatalogueWindow(req.ValidFor, time.Now())
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := tmfCatalogueRequestHash(tmfCatalogueCanonicalRequest{
		Operation: "productSpecification", Name: req.Name, Description: req.Description, ValidFor: req.ValidFor})

	existingID, existingHash, found, err := a.tmfSpecificationByKey(r.Context(), key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFSpecification(w, r, existingID, http.StatusOK)
		return
	}

	var id string
	err = a.pool.QueryRow(r.Context(),
		`INSERT INTO product_specifications
		     (name, description, state, effective_from, effective_to, idempotency_key, request_hash)
		 VALUES ($1, $2, 'draft', $3, $4, $5, $6)
		 RETURNING product_specification_id::text`,
		req.Name, req.Description, from, to, key, requestHash).Scan(&id)
	if isTMFUniqueViolation(err) {
		// A concurrent identical request won the race: answer as an idempotent
		// replay (200) or a payload conflict (409).
		existingID, existingHash, found, readErr := a.tmfSpecificationByKey(r.Context(), key)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFSpecification(w, r, existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product specification failed")
		return
	}
	a.writeTMFSpecification(w, r, id, http.StatusCreated)
}

func (a *httpAPI) CreateTMFProductOffering(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfProductOfferingCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.LifecycleStatus != "" && req.LifecycleStatus != tmfLifecycleDraft {
		writeTMFError(w, http.StatusBadRequest, "lifecycleStatus must be In design on create")
		return
	}
	specificationID := ""
	if req.ProductSpecification != nil {
		specificationID = strings.TrimSpace(req.ProductSpecification.ID)
	}
	if !validInventoryUUID(specificationID) {
		writeTMFError(w, http.StatusBadRequest, "productSpecification.id must be a UUID")
		return
	}
	from, to, err := tmfCatalogueWindow(req.ValidFor, time.Now())
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := tmfCatalogueRequestHash(tmfCatalogueCanonicalRequest{
		Operation: "productOffering", Name: req.Name, Description: req.Description,
		ValidFor: req.ValidFor, ProductSpecificationID: specificationID})

	existingID, existingHash, found, err := a.tmfOfferingByKey(r.Context(), key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFOffering(w, r, existingID, http.StatusOK)
		return
	}

	var specState string
	err = a.pool.QueryRow(r.Context(),
		`SELECT state FROM product_specifications WHERE product_specification_id = $1::uuid`,
		specificationID).Scan(&specState)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusBadRequest, "productSpecification not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read product specification failed")
		return
	}
	if specState == "retired" {
		writeTMFError(w, http.StatusConflict, "product specification is retired")
		return
	}

	var id string
	err = a.pool.QueryRow(r.Context(),
		`INSERT INTO product_offerings
		     (product_specification_id, name, description, state, effective_from, effective_to,
		      idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, 'draft', $4, $5, $6, $7)
		 RETURNING product_offering_id::text`,
		specificationID, req.Name, req.Description, from, to, key, requestHash).Scan(&id)
	if isTMFUniqueViolation(err) {
		existingID, existingHash, found, readErr := a.tmfOfferingByKey(r.Context(), key)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFOffering(w, r, existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product offering failed")
		return
	}
	a.writeTMFOffering(w, r, id, http.StatusCreated)
}

func (a *httpAPI) ListTMFProductSpecifications(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if lifecycle := r.URL.Query().Get("lifecycleStatus"); lifecycle != "" {
		state, ok := tmfLifecycleToState[lifecycle]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid lifecycleStatus")
			return
		}
		args = append(args, state)
		clauses = append(clauses, "state = $"+strconv.Itoa(len(args)))
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "name = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT ` + tmfSpecificationColumns + `, count(*) OVER() FROM product_specifications`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, product_specification_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list product specifications failed")
		return
	}
	defer rows.Close()
	out := []tmfProductSpecification{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFSpecification(rows, &totalValue)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list product specifications failed")
			return
		}
		total = totalValue
		out = append(out, record.response())
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list product specifications failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) ListTMFProductOfferings(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if lifecycle := r.URL.Query().Get("lifecycleStatus"); lifecycle != "" {
		state, ok := tmfLifecycleToState[lifecycle]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid lifecycleStatus")
			return
		}
		args = append(args, state)
		clauses = append(clauses, "o.state = $"+strconv.Itoa(len(args)))
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "o.name = $"+strconv.Itoa(len(args)))
	}
	if specificationID := strings.TrimSpace(r.URL.Query().Get("productSpecificationId")); specificationID != "" {
		if !validInventoryUUID(specificationID) {
			writeTMFError(w, http.StatusBadRequest, "productSpecificationId must be a UUID")
			return
		}
		args = append(args, specificationID)
		clauses = append(clauses, "o.product_specification_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT ` + tmfOfferingColumns + `, count(*) OVER()` + tmfOfferingFrom
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY o.created_at, o.product_offering_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list product offerings failed")
		return
	}
	defer rows.Close()
	out := []tmfProductOffering{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFOffering(rows, &totalValue)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list product offerings failed")
			return
		}
		total = totalValue
		out = append(out, record.response())
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list product offerings failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) GetTMFProductSpecification(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFSpecification(w, r, id, http.StatusOK)
}

func (a *httpAPI) GetTMFProductOffering(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFOffering(w, r, id, http.StatusOK)
}

// patchTMFSpecification replaces the supplied fields only. A validFor object
// replaces the whole window: an omitted start keeps the stored start, an omitted
// end clears effective_to.
func (a *httpAPI) PatchTMFProductSpecification(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, ok := decodeTMFCataloguePatch(w, r)
	if !ok {
		return
	}
	record, err := a.fetchTMFSpecification(r, id, true)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product specification not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update product specification failed")
		return
	}
	if record.State == "retired" {
		writeTMFError(w, http.StatusConflict, "retired product specification is immutable")
		return
	}
	targetState := record.State
	if patch.LifecycleStatus != nil {
		targetState = tmfLifecycleToState[*patch.LifecycleStatus]
		if targetState != record.State &&
			!inventoryConfigs[productSpecKind].transitions[record.State][targetState] {
			writeTMFError(w, http.StatusConflict, "invalid lifecycle transition")
			return
		}
	}
	name, description := record.Name, record.Description
	if patch.Name != nil {
		name = strings.TrimSpace(*patch.Name)
	}
	if patch.Description != nil {
		description = *patch.Description
	}
	from, to := record.From, record.To
	if patch.ValidFor != nil {
		from, to, err = tmfCatalogueWindow(patch.ValidFor, record.From)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if targetState == "retired" && to == nil {
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.After(from) {
			now = from.Add(time.Microsecond) // timestamptz has microsecond precision
		}
		to = &now
	}
	if _, err := a.pool.Exec(r.Context(),
		`UPDATE product_specifications
		 SET name = $2, description = $3, state = $4, effective_from = $5, effective_to = $6
		 WHERE product_specification_id = $1::uuid`,
		id, name, description, targetState, from, to); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update product specification failed")
		return
	}
	a.writeTMFSpecification(w, r, id, http.StatusOK)
}

func (a *httpAPI) PatchTMFProductOffering(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, ok := decodeTMFCataloguePatch(w, r)
	if !ok {
		return
	}
	record, err := a.fetchTMFOffering(r, id, true)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product offering not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update product offering failed")
		return
	}
	if record.State == "retired" {
		writeTMFError(w, http.StatusConflict, "retired product offering is immutable")
		return
	}
	targetState := record.State
	if patch.LifecycleStatus != nil {
		targetState = tmfLifecycleToState[*patch.LifecycleStatus]
		if targetState != record.State &&
			!inventoryConfigs[offeringKind].transitions[record.State][targetState] {
			writeTMFError(w, http.StatusConflict, "invalid lifecycle transition")
			return
		}
	}
	if targetState == "active" && record.State != "active" {
		var specificationState string
		err := a.pool.QueryRow(r.Context(),
			`SELECT state FROM product_specifications WHERE product_specification_id = $1::uuid`,
			record.SpecificationID).Scan(&specificationState)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read product specification failed")
			return
		}
		if specificationState != "active" {
			writeTMFError(w, http.StatusConflict, "product specification is not active")
			return
		}
	}
	name, description := record.Name, record.Description
	if patch.Name != nil {
		name = strings.TrimSpace(*patch.Name)
	}
	if patch.Description != nil {
		description = *patch.Description
	}
	from, to := record.From, record.To
	if patch.ValidFor != nil {
		from, to, err = tmfCatalogueWindow(patch.ValidFor, record.From)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if targetState == "retired" && to == nil {
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.After(from) {
			now = from.Add(time.Microsecond)
		}
		to = &now
	}
	if _, err := a.pool.Exec(r.Context(),
		`UPDATE product_offerings
		 SET name = $2, description = $3, state = $4, effective_from = $5, effective_to = $6
		 WHERE product_offering_id = $1::uuid`,
		id, name, description, targetState, from, to); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update product offering failed")
		return
	}
	a.writeTMFOffering(w, r, id, http.StatusOK)
}
