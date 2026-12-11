package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type inventoryKind string

const (
	productSpecKind  inventoryKind = "product_specifications"
	offeringKind     inventoryKind = "product_offerings"
	serviceSpecKind  inventoryKind = "service_specifications"
	serviceKind      inventoryKind = "services"
	resourceSpecKind inventoryKind = "resource_specifications"
	resourceKind     inventoryKind = "resources"
)

type inventoryConfig struct {
	idColumn      string
	initialState  string
	terminalState string
	states        map[string]bool
	transitions   map[string]map[string]bool
	filters       map[string]string
}

var specificationTransitions = map[string]map[string]bool{
	"draft":  {"active": true, "retired": true},
	"active": {"retired": true},
}

var inventoryConfigs = map[inventoryKind]inventoryConfig{
	productSpecKind: {
		idColumn: "product_specification_id", initialState: "draft", terminalState: "retired",
		states: map[string]bool{"draft": true, "active": true, "retired": true}, transitions: specificationTransitions,
	},
	offeringKind: {
		idColumn: "product_offering_id", initialState: "draft", terminalState: "retired",
		states: map[string]bool{"draft": true, "active": true, "retired": true}, transitions: specificationTransitions,
		filters: map[string]string{"product_specification_id": "product_specification_id"},
	},
	serviceSpecKind: {
		idColumn: "service_specification_id", initialState: "draft", terminalState: "retired",
		states: map[string]bool{"draft": true, "active": true, "retired": true}, transitions: specificationTransitions,
	},
	serviceKind: {
		idColumn: "service_id", initialState: "pending", terminalState: "terminated",
		states: map[string]bool{"pending": true, "active": true, "suspended": true, "terminated": true},
		transitions: map[string]map[string]bool{
			"pending":   {"active": true, "terminated": true},
			"active":    {"suspended": true, "terminated": true},
			"suspended": {"active": true, "terminated": true},
		},
		filters: map[string]string{
			"service_specification_id": "service_specification_id", "product_offering_id": "product_offering_id",
			"tenant_id": "tenant_id", "account_id": "account_id",
		},
	},
	resourceSpecKind: {
		idColumn: "resource_specification_id", initialState: "draft", terminalState: "retired",
		states: map[string]bool{"draft": true, "active": true, "retired": true}, transitions: specificationTransitions,
	},
	resourceKind: {
		idColumn: "resource_id", initialState: "available", terminalState: "retired",
		states: map[string]bool{"available": true, "reserved": true, "active": true, "retired": true},
		transitions: map[string]map[string]bool{
			"available": {"reserved": true, "retired": true},
			"reserved":  {"available": true, "active": true, "retired": true},
			"active":    {"retired": true},
		},
		filters: map[string]string{"resource_specification_id": "resource_specification_id"},
	},
}

var inventoryUUIDRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-5][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func validInventoryUUID(v string) bool { return inventoryUUIDRE.MatchString(v) }

type inventoryRecord map[string]any

func scanInventoryRecord(row pgx.Row) (inventoryRecord, error) {
	var raw json.RawMessage
	if err := row.Scan(&raw); err != nil {
		return nil, err
	}
	var record inventoryRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	return record, nil
}

func (a *httpAPI) fetchInventory(ctx context.Context, kind inventoryKind, id string, forUpdate bool) (inventoryRecord, error) {
	cfg := inventoryConfigs[kind]
	query := `SELECT to_jsonb(t) - 'idempotency_key' - 'request_hash' FROM ` + string(kind) + ` t WHERE t.` + cfg.idColumn + ` = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	return scanInventoryRecord(a.pool.QueryRow(ctx, query, id))
}

func recordString(record inventoryRecord, key string) string {
	value, _ := record[key].(string)
	return value
}

func recordTime(record inventoryRecord, key string) (time.Time, error) {
	value := recordString(record, key)
	if value == "" {
		return time.Time{}, fmt.Errorf("%s is missing", key)
	}
	return time.Parse(time.RFC3339Nano, value)
}

type inventoryCreateRequest struct {
	Name                    string     `json:"name"`
	Description             string     `json:"description"`
	ProductSpecificationID  string     `json:"product_specification_id"`
	ServiceSpecificationID  string     `json:"service_specification_id"`
	ResourceSpecificationID string     `json:"resource_specification_id"`
	ProductOfferingID       string     `json:"product_offering_id"`
	TenantID                string     `json:"tenant_id"`
	AccountID               string     `json:"account_id"`
	EffectiveFrom           *time.Time `json:"effective_from"`
	EffectiveTo             *time.Time `json:"effective_to"`
}

func (a *httpAPI) createInventory(w http.ResponseWriter, r *http.Request, kind inventoryKind) {
	if !a.authorize(w, r) {
		return
	}
	var req inventoryCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "name required")
		return
	}
	from := time.Now()
	if req.EffectiveFrom != nil {
		from = *req.EffectiveFrom
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(from) {
		writeErr(w, http.StatusBadRequest, "effective_to must be after effective_from")
		return
	}
	cfg := inventoryConfigs[kind]
	columns := []string{"name", "description", "state", "effective_from", "effective_to"}
	args := []any{req.Name, req.Description, cfg.initialState, from, req.EffectiveTo}
	addUUID := func(column, value string, nullable bool) bool {
		if value == "" && nullable {
			columns = append(columns, column)
			args = append(args, nil)
			return true
		}
		if !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, column+" must be a UUID")
			return false
		}
		columns = append(columns, column)
		args = append(args, value)
		return true
	}
	switch kind {
	case offeringKind:
		if !addUUID("product_specification_id", req.ProductSpecificationID, false) {
			return
		}
		if !a.requireReference(w, r, productSpecKind, req.ProductSpecificationID, false, "product specification") {
			return
		}
	case serviceKind:
		if !addUUID("service_specification_id", req.ServiceSpecificationID, false) ||
			!addUUID("product_offering_id", req.ProductOfferingID, true) ||
			!addUUID("tenant_id", req.TenantID, false) {
			return
		}
		columns = append(columns, "account_id")
		if req.AccountID == "" {
			args = append(args, nil)
		} else {
			args = append(args, req.AccountID)
		}
		if !a.requireReference(w, r, serviceSpecKind, req.ServiceSpecificationID, true, "service specification") {
			return
		}
		if req.ProductOfferingID != "" && !a.requireReference(w, r, offeringKind, req.ProductOfferingID, true, "product offering") {
			return
		}
	case resourceKind:
		if !addUUID("resource_specification_id", req.ResourceSpecificationID, false) {
			return
		}
		if !a.requireReference(w, r, resourceSpecKind, req.ResourceSpecificationID, true, "resource specification") {
			return
		}
	}
	placeholders := make([]string, len(args))
	for i := range args {
		placeholders[i] = "$" + strconv.Itoa(i+1)
	}
	query := `INSERT INTO ` + string(kind) + ` AS t (` + strings.Join(columns, ", ") + `)
		VALUES (` + strings.Join(placeholders, ", ") + `)
		RETURNING to_jsonb(t) - 'idempotency_key' - 'request_hash'`
	record, err := scanInventoryRecord(a.pool.QueryRow(r.Context(), query, args...))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create inventory failed")
		return
	}
	writeJSON(w, http.StatusCreated, record)
}

// requireReference checks a same-database SID reference. When activeOnly is
// false, draft and active are accepted but terminal records are rejected.
func (a *httpAPI) requireReference(w http.ResponseWriter, r *http.Request, kind inventoryKind, id string, activeOnly bool, label string) bool {
	record, err := a.fetchInventory(r.Context(), kind, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusBadRequest, label+" not found")
		return false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read reference failed")
		return false
	}
	state := recordString(record, "state")
	if (activeOnly && state != "active") || (!activeOnly && state == inventoryConfigs[kind].terminalState) {
		writeErr(w, http.StatusConflict, label+" is not active")
		return false
	}
	return true
}

func (a *httpAPI) listInventory(w http.ResponseWriter, r *http.Request, kind inventoryKind) {
	if !a.authorize(w, r) {
		return
	}
	cfg := inventoryConfigs[kind]
	query := `SELECT to_jsonb(t) - 'idempotency_key' - 'request_hash' FROM ` + string(kind) + ` t`
	clauses := []string{}
	args := []any{}
	if state := r.URL.Query().Get("state"); state != "" {
		if !cfg.states[state] {
			writeErr(w, http.StatusBadRequest, "invalid state")
			return
		}
		args = append(args, state)
		clauses = append(clauses, "t.state = $"+strconv.Itoa(len(args)))
	}
	for _, parameter := range []string{
		"product_specification_id", "service_specification_id", "resource_specification_id",
		"product_offering_id", "tenant_id", "account_id",
	} {
		value := r.URL.Query().Get(parameter)
		if value == "" {
			continue
		}
		column, ok := cfg.filters[parameter]
		if !ok {
			writeErr(w, http.StatusBadRequest, "unsupported filter "+parameter)
			return
		}
		if parameter != "account_id" && !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		operator := "="
		if parameter != "account_id" {
			operator = "= $" + strconv.Itoa(len(args)) + "::uuid"
			clauses = append(clauses, "t."+column+" "+operator)
		} else {
			clauses = append(clauses, "t."+column+" = $"+strconv.Itoa(len(args)))
		}
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY t.created_at, t.` + cfg.idColumn
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list inventory failed")
		return
	}
	defer rows.Close()
	out := []inventoryRecord{}
	for rows.Next() {
		record, err := scanInventoryRecord(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list inventory failed")
			return
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list inventory failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getInventory(w http.ResponseWriter, r *http.Request, kind inventoryKind) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	record, err := a.fetchInventory(r.Context(), kind, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "inventory not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read inventory failed")
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (a *httpAPI) patchInventory(w http.ResponseWriter, r *http.Request, kind inventoryKind) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	for key := range body {
		if key != "state" && key != "effective_to" {
			writeErr(w, http.StatusBadRequest, "only state and effective_to are mutable")
			return
		}
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "state or effective_to required")
		return
	}
	cfg := inventoryConfigs[kind]
	targetState := ""
	if raw, ok := body["state"]; ok {
		if err := json.Unmarshal(raw, &targetState); err != nil || !cfg.states[targetState] {
			writeErr(w, http.StatusBadRequest, "invalid state")
			return
		}
	}
	var suppliedEffectiveTo *time.Time
	if raw, ok := body["effective_to"]; ok && string(raw) != "null" {
		var value time.Time
		if err := json.Unmarshal(raw, &value); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid effective_to")
			return
		}
		suppliedEffectiveTo = &value
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update inventory failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	cfg = inventoryConfigs[kind]
	record, err := scanInventoryRecord(tx.QueryRow(r.Context(),
		`SELECT to_jsonb(t) - 'idempotency_key' - 'request_hash' FROM `+string(kind)+` t WHERE t.`+cfg.idColumn+` = $1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "inventory not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update inventory failed")
		return
	}
	currentState := recordString(record, "state")
	if currentState == cfg.terminalState {
		writeErr(w, http.StatusConflict, "terminal inventory is immutable")
		return
	}
	if targetState == "" {
		targetState = currentState
	}
	if targetState != currentState && !cfg.transitions[currentState][targetState] {
		writeErr(w, http.StatusConflict, "invalid lifecycle transition")
		return
	}
	if kind == offeringKind && currentState != "active" && targetState == "active" &&
		!a.requireReference(w, r, productSpecKind, recordString(record, "product_specification_id"), true, "product specification") {
		return
	}
	from, err := recordTime(record, "effective_from")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "stored effective_from is invalid")
		return
	}
	effectiveTo := suppliedEffectiveTo
	if _, supplied := body["effective_to"]; !supplied && record["effective_to"] != nil {
		value, err := recordTime(record, "effective_to")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "stored effective_to is invalid")
			return
		}
		effectiveTo = &value
	}
	if effectiveTo != nil && !effectiveTo.After(from) {
		writeErr(w, http.StatusBadRequest, "effective_to must be after effective_from")
		return
	}
	if targetState == cfg.terminalState && effectiveTo == nil {
		now := time.Now()
		if !now.After(from) {
			// Future-dated inventory may still be abandoned without violating
			// the strictly-positive effective-window constraint.
			now = from.Add(time.Microsecond) // timestamptz has microsecond precision
		}
		effectiveTo = &now
	}
	updated, err := scanInventoryRecord(tx.QueryRow(r.Context(),
		`UPDATE `+string(kind)+` AS t SET state = $2, effective_to = $3
		 WHERE t.`+cfg.idColumn+` = $1::uuid RETURNING row_to_json(t)`, id, targetState, effectiveTo))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update inventory failed")
		return
	}
	// FTTx service lifecycle changes are dispatched to the FNO gateway before
	// the commit: a gateway failure rolls the state change back and the caller
	// can retry safely with the stable key.
	if kind == serviceKind && targetState != currentState {
		fttxType, fnoCode := recordString(record, "fttx_type"), recordString(record, "fno_code")
		if fttxType != "" && fnoCode != "" {
			operation := ""
			switch targetState {
			case "active":
				if currentState == "suspended" {
					operation = "resume_service"
				} else if currentState == "pending" {
					operation = "provision_service"
				}
			case "suspended":
				operation = "suspend_service"
			case "terminated":
				operation = "cease_service"
			}
			if operation != "" {
				payload, _ := json.Marshal(map[string]string{"service_id": id, "fttx_type": fttxType})
				if err := dispatchFNO(r.Context(), a.mno, operation,
					operation+":"+id+":"+targetState, fnoCode, id, string(payload)); err != nil {
					writeErr(w, http.StatusBadGateway, "fno dispatch failed")
					return
				}
			}
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "update inventory failed")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

type serviceResourceJSON struct {
	ServiceID        string    `json:"service_id"`
	ResourceID       string    `json:"resource_id"`
	RelationshipRole string    `json:"relationship_role"`
	CreatedAt        time.Time `json:"created_at"`
}

func (a *httpAPI) serviceAndResource(w http.ResponseWriter, r *http.Request, resourceID string) (inventoryRecord, inventoryRecord, bool) {
	service, err := a.fetchInventory(r.Context(), serviceKind, r.PathValue("service_id"), false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "service not found")
		return nil, nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read service failed")
		return nil, nil, false
	}
	resource, err := a.fetchInventory(r.Context(), resourceKind, resourceID, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "resource not found")
		return nil, nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read resource failed")
		return nil, nil, false
	}
	return service, resource, true
}

func (a *httpAPI) listServiceResources(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	serviceID := r.PathValue("service_id")
	if !validInventoryUUID(serviceID) {
		writeErr(w, http.StatusBadRequest, "invalid service_id")
		return
	}
	if _, err := a.fetchInventory(r.Context(), serviceKind, serviceID, false); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "service not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "read service failed")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT service_id::text, resource_id::text, relationship_role, created_at
		 FROM service_resources WHERE service_id = $1::uuid ORDER BY resource_id`, serviceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list service resources failed")
		return
	}
	defer rows.Close()
	out := []serviceResourceJSON{}
	for rows.Next() {
		var link serviceResourceJSON
		if err := rows.Scan(&link.ServiceID, &link.ResourceID, &link.RelationshipRole, &link.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list service resources failed")
			return
		}
		out = append(out, link)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list service resources failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) putServiceResource(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if !validInventoryUUID(r.PathValue("service_id")) {
		writeErr(w, http.StatusBadRequest, "invalid service_id")
		return
	}
	var req struct {
		ResourceID       string `json:"resource_id"`
		RelationshipRole string `json:"relationship_role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if !validInventoryUUID(req.ResourceID) || (req.RelationshipRole != "primary" && req.RelationshipRole != "supporting") {
		writeErr(w, http.StatusBadRequest, "resource_id and relationship_role(primary|supporting) required")
		return
	}
	service, resource, ok := a.serviceAndResource(w, r, req.ResourceID)
	if !ok {
		return
	}
	if recordString(service, "state") == "terminated" || recordString(resource, "state") == "retired" {
		writeErr(w, http.StatusConflict, "terminated service or retired resource cannot be linked")
		return
	}
	var link serviceResourceJSON
	if err := a.pool.QueryRow(r.Context(),
		`INSERT INTO service_resources (service_id, resource_id, relationship_role)
		 VALUES ($1::uuid, $2::uuid, $3)
		 ON CONFLICT (service_id, resource_id) DO UPDATE SET relationship_role = EXCLUDED.relationship_role
		 RETURNING service_id::text, resource_id::text, relationship_role, created_at`,
		r.PathValue("service_id"), req.ResourceID, req.RelationshipRole).
		Scan(&link.ServiceID, &link.ResourceID, &link.RelationshipRole, &link.CreatedAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "save service resource failed")
		return
	}
	writeJSON(w, http.StatusCreated, link)
}

func (a *httpAPI) deleteServiceResource(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	serviceID, resourceID := r.PathValue("service_id"), r.PathValue("resource_id")
	if !validInventoryUUID(serviceID) || !validInventoryUUID(resourceID) {
		writeErr(w, http.StatusBadRequest, "invalid service_id or resource_id")
		return
	}
	tag, err := a.pool.Exec(r.Context(),
		`DELETE FROM service_resources WHERE service_id = $1::uuid AND resource_id = $2::uuid`, serviceID, resourceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete service resource failed")
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "service resource link not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Entity-specific wrappers keep every route visible to the OpenAPI AST gate.
func (a *httpAPI) createProductSpecification(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, productSpecKind)
}
func (a *httpAPI) listProductSpecifications(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, productSpecKind)
}
func (a *httpAPI) getProductSpecification(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, productSpecKind)
}
func (a *httpAPI) patchProductSpecification(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, productSpecKind)
}
func (a *httpAPI) createProductOffering(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, offeringKind)
}
func (a *httpAPI) listProductOfferings(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, offeringKind)
}
func (a *httpAPI) getProductOffering(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, offeringKind)
}
func (a *httpAPI) patchProductOffering(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, offeringKind)
}
func (a *httpAPI) createServiceSpecification(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, serviceSpecKind)
}
func (a *httpAPI) listServiceSpecifications(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, serviceSpecKind)
}
func (a *httpAPI) getServiceSpecification(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, serviceSpecKind)
}
func (a *httpAPI) patchServiceSpecification(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, serviceSpecKind)
}
func (a *httpAPI) createResourceSpecification(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, resourceSpecKind)
}
func (a *httpAPI) listResourceSpecifications(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, resourceSpecKind)
}
func (a *httpAPI) getResourceSpecification(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, resourceSpecKind)
}
func (a *httpAPI) patchResourceSpecification(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, resourceSpecKind)
}
func (a *httpAPI) createService(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, serviceKind)
}
func (a *httpAPI) listServices(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, serviceKind)
}
func (a *httpAPI) getService(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, serviceKind)
}
func (a *httpAPI) patchService(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, serviceKind)
}
func (a *httpAPI) createResource(w http.ResponseWriter, r *http.Request) {
	a.createInventory(w, r, resourceKind)
}
func (a *httpAPI) listResources(w http.ResponseWriter, r *http.Request) {
	a.listInventory(w, r, resourceKind)
}
func (a *httpAPI) getResource(w http.ResponseWriter, r *http.Request) {
	a.getInventory(w, r, resourceKind)
}
func (a *httpAPI) patchResource(w http.ResponseWriter, r *http.Request) {
	a.patchInventory(w, r, resourceKind)
}
