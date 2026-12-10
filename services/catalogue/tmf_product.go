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

const tmfProductBase = "/tmf-api/productInventoryManagement/v4/product"

// TMF637 statuses map onto the product state machine. Statuses we do not model
// are rejected rather than guessed.
var tmfProductStatusToState = map[string]string{
	"created":    "created",
	"active":     "active",
	"suspended":  "suspended",
	"terminated": "terminated",
}

func tmfProductStatus(state string) string { return state }

// productTransitions is the lifecycle: a created product activates or
// terminates, an active one suspends or terminates, a suspended one resumes
// or terminates. Terminated is terminal.
var productTransitions = map[string]map[string]bool{
	"created":   {"active": true, "terminated": true},
	"active":    {"suspended": true, "terminated": true},
	"suspended": {"active": true, "terminated": true},
}

type tmfProductCanonicalRequest struct {
	Operation              string     `json:"operation"`
	Name                   string     `json:"name"`
	Description            string     `json:"description"`
	StartDate              *time.Time `json:"startDate,omitempty"`
	EndDate                *time.Time `json:"endDate,omitempty"`
	ProductSpecificationID string     `json:"productSpecificationId,omitempty"`
	ProductOfferingID      string     `json:"productOfferingId,omitempty"`
	ServiceID              string     `json:"serviceId,omitempty"`
	TenantID               string     `json:"tenantId,omitempty"`
	AccountID              string     `json:"accountId,omitempty"`
}

func tmfProductRequestHash(c tmfProductCanonicalRequest) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type tmfProductCreate struct {
	Name                 string                  `json:"name"`
	Description          string                  `json:"description"`
	Status               string                  `json:"status"`
	ProductSpecification *tmfReferenceCreate     `json:"productSpecification"`
	ProductOffering      *tmfReferenceCreate     `json:"productOffering"`
	RealizingService     []tmfReferenceCreate    `json:"realizingService"`
	RelatedParty         []tmfRelatedPartyCreate `json:"relatedParty"`
	StartDate            *time.Time              `json:"startDate"`
	EndDate              *time.Time              `json:"endDate"`
}

type tmfProductRecord struct {
	ID           string
	Name         string
	Description  string
	State        string
	From         time.Time
	To           *time.Time
	TenantID     string
	AccountID    *string
	SpecID       *string
	SpecName     *string
	OfferingID   *string
	OfferingName *string
	ServiceID    *string
}

const tmfProductColumns = `p.product_id::text, p.name, p.description, p.state,
	p.effective_from, p.effective_to, p.tenant_id::text, p.account_id,
	ps.product_specification_id::text, ps.name,
	po.product_offering_id::text, po.name, p.service_id::text`

const tmfProductFrom = ` FROM product_inventory p
	LEFT JOIN product_specifications ps ON ps.product_specification_id = p.product_specification_id
	LEFT JOIN product_offerings po ON po.product_offering_id = p.product_offering_id`

func scanTMFProduct(row pgx.Row, extra ...any) (tmfProductRecord, error) {
	var record tmfProductRecord
	dest := []any{&record.ID, &record.Name, &record.Description, &record.State,
		&record.From, &record.To, &record.TenantID, &record.AccountID,
		&record.SpecID, &record.SpecName, &record.OfferingID, &record.OfferingName,
		&record.ServiceID}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

type tmfProduct struct {
	ID                   string            `json:"id"`
	Href                 string            `json:"href"`
	Name                 string            `json:"name"`
	Description          string            `json:"description"`
	Status               string            `json:"status"`
	ProductSpecification *tmfInventoryRef  `json:"productSpecification,omitempty"`
	ProductOffering      *tmfInventoryRef  `json:"productOffering,omitempty"`
	RealizingService     []tmfInventoryRef `json:"realizingService,omitempty"`
	RelatedParty         []tmfRelatedParty `json:"relatedParty"`
	StartDate            time.Time         `json:"startDate"`
	EndDate              *time.Time        `json:"endDate,omitempty"`
	Type                 string            `json:"@type"`
}

func (record tmfProductRecord) response() tmfProduct {
	parties := []tmfRelatedParty{
		{ID: record.TenantID, Role: "tenant", Type: "RelatedParty"},
	}
	if record.AccountID != nil && *record.AccountID != "" {
		parties = append(parties, tmfRelatedParty{ID: *record.AccountID, Role: "customer", Type: "RelatedParty"})
	}
	out := tmfProduct{
		ID: record.ID, Href: tmfProductBase + "/" + record.ID,
		Name: record.Name, Description: record.Description,
		Status:       tmfProductStatus(record.State),
		RelatedParty: parties,
		StartDate:    record.From,
		EndDate:      record.To,
		Type:         "Product",
	}
	if record.SpecID != nil {
		name := ""
		if record.SpecName != nil {
			name = *record.SpecName
		}
		out.ProductSpecification = &tmfInventoryRef{
			ID: *record.SpecID, Href: tmfProductSpecificationBase + "/" + *record.SpecID,
			Name: name, Type: "ProductSpecificationRef",
		}
	}
	if record.OfferingID != nil {
		name := ""
		if record.OfferingName != nil {
			name = *record.OfferingName
		}
		out.ProductOffering = &tmfInventoryRef{
			ID: *record.OfferingID, Href: tmfProductOfferingBase + "/" + *record.OfferingID,
			Name: name, Type: "ProductOfferingRef",
		}
	}
	if record.ServiceID != nil {
		out.RealizingService = []tmfInventoryRef{{
			ID: *record.ServiceID, Href: tmfServiceBase + "/" + *record.ServiceID, Type: "ServiceRef",
		}}
	}
	return out
}

func (a *httpAPI) fetchTMFProduct(ctx context.Context, id string, forUpdate bool) (tmfProductRecord, error) {
	query := `SELECT ` + tmfProductColumns + tmfProductFrom + ` WHERE p.product_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE OF p`
	}
	return scanTMFProduct(a.pool.QueryRow(ctx, query, id))
}

func (a *httpAPI) writeTMFProduct(w http.ResponseWriter, ctx context.Context, id string, status int) {
	record, err := a.fetchTMFProduct(ctx, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read product failed")
		return
	}
	writeJSON(w, status, record.response())
}

func (a *httpAPI) tmfProductByKey(ctx context.Context, tenantID, key string) (string, string, bool, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT product_id::text, request_hash FROM product_inventory
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

func (a *httpAPI) CreateTMFProduct(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfProductCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.Status != "" && req.Status != "created" {
		writeTMFError(w, http.StatusBadRequest, "status must be created on create")
		return
	}
	specificationID := ""
	if req.ProductSpecification != nil {
		specificationID = strings.TrimSpace(req.ProductSpecification.ID)
		if !validInventoryUUID(specificationID) {
			writeTMFError(w, http.StatusBadRequest, "productSpecification.id must be a UUID")
			return
		}
	}
	offeringID := ""
	if req.ProductOffering != nil {
		offeringID = strings.TrimSpace(req.ProductOffering.ID)
		if !validInventoryUUID(offeringID) {
			writeTMFError(w, http.StatusBadRequest, "productOffering.id must be a UUID")
			return
		}
	}
	if len(req.RealizingService) > 1 {
		writeTMFError(w, http.StatusBadRequest, "realizingService takes at most one reference")
		return
	}
	serviceID := ""
	if len(req.RealizingService) == 1 {
		serviceID = strings.TrimSpace(req.RealizingService[0].ID)
		if !validInventoryUUID(serviceID) {
			writeTMFError(w, http.StatusBadRequest, "realizingService.id must be a UUID")
			return
		}
	}
	tenantID, accountID := "", ""
	seenTenant, seenCustomer := false, false
	for _, party := range req.RelatedParty {
		switch party.Role {
		case "tenant":
			if seenTenant {
				writeTMFError(w, http.StatusBadRequest, "relatedParty has more than one tenant role")
				return
			}
			tenantID = strings.TrimSpace(party.ID)
			if !validInventoryUUID(tenantID) {
				writeTMFError(w, http.StatusBadRequest, "relatedParty tenant id must be a UUID")
				return
			}
			seenTenant = true
		case "customer":
			if seenCustomer {
				writeTMFError(w, http.StatusBadRequest, "relatedParty has more than one customer role")
				return
			}
			accountID = strings.TrimSpace(party.ID)
			if accountID == "" {
				writeTMFError(w, http.StatusBadRequest, "relatedParty customer id must not be empty")
				return
			}
			seenCustomer = true
		default:
			writeTMFError(w, http.StatusBadRequest, "relatedParty role must be tenant or customer")
			return
		}
	}
	if !seenTenant {
		writeTMFError(w, http.StatusBadRequest, "relatedParty must include a tenant role")
		return
	}
	from, to, err := tmfInventoryWindowValues(req.StartDate, req.EndDate, time.Now())
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := tmfProductRequestHash(tmfProductCanonicalRequest{
		Operation: "product", Name: req.Name, Description: req.Description,
		StartDate: req.StartDate, EndDate: req.EndDate,
		ProductSpecificationID: specificationID, ProductOfferingID: offeringID,
		ServiceID: serviceID, TenantID: tenantID, AccountID: accountID,
	})

	existingID, existingHash, found, err := a.tmfProductByKey(r.Context(), tenantID, key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFProduct(w, r.Context(), existingID, http.StatusOK)
		return
	}
	if specificationID != "" && !a.validateTMFReference(w, r, productSpecKind, specificationID, "productSpecification") {
		return
	}
	if offeringID != "" && !a.validateTMFReference(w, r, offeringKind, offeringID, "productOffering") {
		return
	}
	if serviceID != "" {
		var exists bool
		if err := a.pool.QueryRow(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM services WHERE service_id = $1::uuid)`, serviceID).Scan(&exists); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read realizingService failed")
			return
		}
		if !exists {
			writeTMFError(w, http.StatusBadRequest, "realizingService not found")
			return
		}
	}

	var id string
	err = a.pool.QueryRow(r.Context(),
		`INSERT INTO product_inventory
		     (tenant_id, account_id, name, description, product_specification_id,
		      product_offering_id, service_id, state, effective_from, effective_to,
		      idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, 'created', $8, $9, $10, $11)
		 RETURNING product_id::text`,
		tenantID, nullableText(accountID), req.Name, req.Description,
		nullableUUID(specificationID), nullableUUID(offeringID), nullableUUID(serviceID),
		from, to, key, requestHash).Scan(&id)
	if isTMFUniqueViolation(err) {
		existingID, existingHash, found, readErr := a.tmfProductByKey(r.Context(), tenantID, key)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFProduct(w, r.Context(), existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product failed")
		return
	}
	a.writeTMFProduct(w, r.Context(), id, http.StatusCreated)
}

func (a *httpAPI) ListTMFProducts(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if status := r.URL.Query().Get("status"); status != "" {
		mapped, ok := tmfProductStatusToState[status]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid status")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "p.state = $"+strconv.Itoa(len(args)))
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "p.name = $"+strconv.Itoa(len(args)))
	}
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenantId")); tenantID != "" {
		if !validInventoryUUID(tenantID) {
			writeTMFError(w, http.StatusBadRequest, "tenantId must be a UUID")
			return
		}
		args = append(args, tenantID)
		clauses = append(clauses, "p.tenant_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if specificationID := strings.TrimSpace(r.URL.Query().Get("productSpecificationId")); specificationID != "" {
		if !validInventoryUUID(specificationID) {
			writeTMFError(w, http.StatusBadRequest, "productSpecificationId must be a UUID")
			return
		}
		args = append(args, specificationID)
		clauses = append(clauses, "p.product_specification_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT ` + tmfProductColumns + `, count(*) OVER()` + tmfProductFrom
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY p.created_at, p.product_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list products failed")
		return
	}
	defer rows.Close()
	out := []tmfProduct{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFProduct(rows, &totalValue)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list products failed")
			return
		}
		total = totalValue
		out = append(out, record.response())
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list products failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) GetTMFProduct(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusNotFound, "product not found")
		return
	}
	a.writeTMFProduct(w, r.Context(), id, http.StatusOK)
}

func (a *httpAPI) PatchTMFProduct(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusNotFound, "product not found")
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	var name, description, status *string
	var endDate *time.Time
	window := false
	for key, raw := range body {
		switch key {
		case "name":
			if err := json.Unmarshal(raw, &name); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid name")
				return
			}
		case "description":
			if err := json.Unmarshal(raw, &description); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid description")
				return
			}
		case "status":
			if err := json.Unmarshal(raw, &status); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid status")
				return
			}
		case "endDate":
			window = true
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &endDate); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid endDate")
					return
				}
			}
		default:
			writeTMFError(w, http.StatusBadRequest, "only name, description, status and endDate are mutable")
			return
		}
	}
	if name == nil && description == nil && status == nil && !window {
		writeTMFError(w, http.StatusBadRequest,
			"at least one of name, description, status, endDate is required")
		return
	}
	if name != nil && strings.TrimSpace(*name) == "" {
		writeTMFError(w, http.StatusBadRequest, "name must not be empty")
		return
	}
	target := ""
	if status != nil {
		mapped, ok := tmfProductStatusToState[*status]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "status must be created, active, suspended or terminated")
			return
		}
		target = mapped
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "patch product failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var current string
	var from time.Time
	if err := tx.QueryRow(r.Context(),
		`SELECT state, effective_from FROM product_inventory WHERE product_id = $1::uuid FOR UPDATE`, id).
		Scan(&current, &from); errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product not found")
		return
	} else if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "patch product failed")
		return
	}
	sets := []string{}
	args := []any{}
	if name != nil {
		args = append(args, strings.TrimSpace(*name))
		sets = append(sets, "name = $"+strconv.Itoa(len(args)))
	}
	if description != nil {
		args = append(args, *description)
		sets = append(sets, "description = $"+strconv.Itoa(len(args)))
	}
	if target != "" {
		if target != current && !productTransitions[current][target] {
			writeTMFError(w, http.StatusConflict, "status "+current+" cannot become "+target)
			return
		}
		args = append(args, target)
		sets = append(sets, "state = $"+strconv.Itoa(len(args)))
	}
	if window {
		var end any
		if endDate != nil {
			if !endDate.After(from) {
				writeTMFError(w, http.StatusBadRequest, "endDate must be after startDate")
				return
			}
			end = endDate.UTC().Truncate(time.Microsecond)
		} else if target == "terminated" {
			end = time.Now().UTC()
		}
		args = append(args, end)
		sets = append(sets, "effective_to = $"+strconv.Itoa(len(args)))
	} else if target == "terminated" && current != "terminated" {
		args = append(args, time.Now().UTC())
		sets = append(sets, "effective_to = $"+strconv.Itoa(len(args)))
	}
	if len(sets) > 0 {
		args = append(args, id)
		if _, err := tx.Exec(r.Context(),
			`UPDATE product_inventory SET `+strings.Join(sets, ", ")+
				`, updated_at = now() WHERE product_id = $`+strconv.Itoa(len(args))+`::uuid`,
			args...); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "patch product failed")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "patch product failed")
		return
	}
	a.writeTMFProduct(w, r.Context(), id, http.StatusOK)
}
