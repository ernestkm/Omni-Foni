package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"omnifoni/changeaudit"
)

// newUUID returns a random RFC 4122 version 4 UUID. Configuration item and
// relationship ids are generated before the change-audit event so the event
// key is the final primary key.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type configurationItemJSON struct {
	CIID        string          `json:"ci_id"`
	TenantID    string          `json:"tenant_id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	CIType      string          `json:"ci_type"`
	Status      string          `json:"status"`
	ServiceID   *string         `json:"service_id"`
	ResourceID  *string         `json:"resource_id"`
	Attributes  json.RawMessage `json:"attributes"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

const configurationItemColumns = `ci_id::text, tenant_id::text, name, description, ci_type, status,
	service_id::text, resource_id::text, attributes, created_at, updated_at`

func scanConfigurationItem(row pgx.Row) (configurationItemJSON, error) {
	var item configurationItemJSON
	var attributes []byte
	err := row.Scan(&item.CIID, &item.TenantID, &item.Name, &item.Description, &item.CIType,
		&item.Status, &item.ServiceID, &item.ResourceID, &attributes, &item.CreatedAt, &item.UpdatedAt)
	if err == nil {
		item.Attributes = json.RawMessage(attributes)
	}
	return item, err
}

var configurationItemTypes = map[string]bool{
	"service": true, "resource": true, "network": true,
	"application": true, "hardware": true, "other": true,
}

var configurationItemTransitions = map[string]map[string]bool{
	"active":      {"maintenance": true, "retired": true},
	"maintenance": {"active": true, "retired": true},
}

type configurationItemInput struct {
	TenantID    string          `json:"tenant_id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	CIType      string          `json:"ci_type"`
	ServiceID   string          `json:"service_id"`
	ResourceID  string          `json:"resource_id"`
	Attributes  json.RawMessage `json:"attributes"`
}

func validAttributes(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var object map[string]any
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func (a *httpAPI) createConfigurationItem(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var req configurationItemInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.CIType = strings.TrimSpace(req.CIType)
	if !validInventoryUUID(req.TenantID) || req.Name == "" || !configurationItemTypes[req.CIType] {
		writeErr(w, http.StatusBadRequest, "tenant_id, name and a valid ci_type required")
		return
	}
	if req.ServiceID != "" && req.ResourceID != "" {
		writeErr(w, http.StatusBadRequest, "a configuration item links to a service or a resource, not both")
		return
	}
	if req.ServiceID != "" {
		service, err := a.fetchInventory(r.Context(), serviceKind, req.ServiceID, false)
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusBadRequest, "service not found")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read service failed")
			return
		}
		if recordString(service, "tenant_id") != req.TenantID {
			writeErr(w, http.StatusBadRequest, "service belongs to another tenant")
			return
		}
	}
	if req.ResourceID != "" {
		if _, err := a.fetchInventory(r.Context(), resourceKind, req.ResourceID, false); errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusBadRequest, "resource not found")
			return
		} else if err != nil {
			writeErr(w, http.StatusInternalServerError, "read resource failed")
			return
		}
	}
	if !validAttributes(req.Attributes) {
		writeErr(w, http.StatusBadRequest, "attributes must be a JSON object")
		return
	}
	attributes := "{}"
	if len(req.Attributes) > 0 {
		attributes = string(req.Attributes)
	}
	ciID := newUUID()
	event := userChangeEvent(me, "configuration_item", ciID, changeRequestID(r))
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		item, err := scanConfigurationItem(tx.QueryRow(r.Context(),
			`INSERT INTO configuration_items
			 (ci_id, tenant_id, name, description, ci_type, service_id, resource_id, attributes)
			 VALUES ($1::uuid, $2::uuid, $3, $4, $5, NULLIF($6, '')::uuid, NULLIF($7, '')::uuid, $8::jsonb)
			 RETURNING `+configurationItemColumns,
			ciID, req.TenantID, req.Name, req.Description, req.CIType,
			req.ServiceID, req.ResourceID, attributes))
		if err != nil {
			return nil, nil, false, err
		}
		return nil, item, false, nil
	})
	if isOrderUniqueViolation(err) {
		writeErr(w, http.StatusConflict, "a configuration item with that name already exists for the tenant")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create configuration item failed")
		return
	}
	a.writeConfigurationItem(w, r, ciID, http.StatusCreated)
}

func (a *httpAPI) getConfigurationItem(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeConfigurationItem(w, r, id, http.StatusOK)
}

func (a *httpAPI) writeConfigurationItem(w http.ResponseWriter, r *http.Request, id string, status int) {
	item, err := scanConfigurationItem(a.pool.QueryRow(r.Context(),
		`SELECT `+configurationItemColumns+` FROM configuration_items WHERE ci_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "configuration item not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item failed")
		return
	}
	writeJSON(w, status, item)
}

func (a *httpAPI) listConfigurationItems(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	if tenantID := r.URL.Query().Get("tenant_id"); tenantID != "" {
		if !validInventoryUUID(tenantID) {
			writeErr(w, http.StatusBadRequest, "tenant_id must be a UUID")
			return
		}
		args = append(args, tenantID)
		clauses = append(clauses, "tenant_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if status := r.URL.Query().Get("status"); status != "" {
		if status != "active" && status != "maintenance" && status != "retired" {
			writeErr(w, http.StatusBadRequest, "invalid status")
			return
		}
		args = append(args, status)
		clauses = append(clauses, "status = $"+strconv.Itoa(len(args)))
	}
	if ciType := r.URL.Query().Get("ci_type"); ciType != "" {
		if !configurationItemTypes[ciType] {
			writeErr(w, http.StatusBadRequest, "invalid ci_type")
			return
		}
		args = append(args, ciType)
		clauses = append(clauses, "ci_type = $"+strconv.Itoa(len(args)))
	}
	for _, reference := range []struct{ parameter, column string }{
		{"service_id", "service_id"}, {"resource_id", "resource_id"},
	} {
		value := r.URL.Query().Get(reference.parameter)
		if value == "" {
			continue
		}
		if !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, reference.parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		clauses = append(clauses, reference.column+" = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT ` + configurationItemColumns + ` FROM configuration_items`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY name, ci_id LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, queryLimit(r.URL.Query().Get("limit"), 200, 1000))
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list configuration items failed")
		return
	}
	defer rows.Close()
	out := []configurationItemJSON{}
	for rows.Next() {
		item, err := scanConfigurationItem(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list configuration items failed")
			return
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list configuration items failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) patchConfigurationItem(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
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
		switch key {
		case "name", "description", "status", "attributes":
		default:
			writeErr(w, http.StatusBadRequest, "only name, description, status and attributes are mutable")
			return
		}
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "at least one mutable field required")
		return
	}
	var name, description *string
	var status string
	if raw, ok := body["name"]; ok {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || strings.TrimSpace(value) == "" {
			writeErr(w, http.StatusBadRequest, "invalid name")
			return
		}
		value = strings.TrimSpace(value)
		name = &value
	}
	if raw, ok := body["description"]; ok {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid description")
			return
		}
		description = &value
	}
	if raw, ok := body["status"]; ok {
		if err := json.Unmarshal(raw, &status); err != nil ||
			(status != "active" && status != "maintenance" && status != "retired") {
			writeErr(w, http.StatusBadRequest, "invalid status")
			return
		}
	}
	var attributes *string
	if raw, ok := body["attributes"]; ok {
		if !validAttributes(raw) {
			writeErr(w, http.StatusBadRequest, "attributes must be a JSON object")
			return
		}
		value := string(raw)
		attributes = &value
	}
	event := userChangeEvent(me, "configuration_item", id, changeRequestID(r))
	var conflict string
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		before, err := scanConfigurationItem(tx.QueryRow(r.Context(),
			`SELECT `+configurationItemColumns+` FROM configuration_items WHERE ci_id = $1::uuid FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, changeaudit.ErrNotFound
		}
		if err != nil {
			return nil, nil, false, err
		}
		if before.Status == "retired" {
			conflict = "retired configuration item is immutable"
			return nil, nil, true, errors.New(conflict)
		}
		targetStatus := status
		if targetStatus == "" {
			targetStatus = before.Status
		}
		if targetStatus != before.Status && !configurationItemTransitions[before.Status][targetStatus] {
			conflict = "invalid configuration item lifecycle transition"
			return nil, nil, true, errors.New(conflict)
		}
		newName := before.Name
		if name != nil {
			newName = *name
		}
		newDescription := before.Description
		if description != nil {
			newDescription = *description
		}
		newAttributes := string(before.Attributes)
		if attributes != nil {
			newAttributes = *attributes
		}
		after, err := scanConfigurationItem(tx.QueryRow(r.Context(),
			`UPDATE configuration_items SET name = $2, description = $3, status = $4,
			 attributes = $5::jsonb, updated_at = now()
			 WHERE ci_id = $1::uuid RETURNING `+configurationItemColumns,
			id, newName, newDescription, targetStatus, newAttributes))
		if err != nil {
			return nil, nil, true, err
		}
		return before, after, true, nil
	})
	if conflict != "" {
		writeErr(w, http.StatusConflict, conflict)
		return
	}
	if errors.Is(err, changeaudit.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "configuration item not found")
		return
	}
	if isOrderUniqueViolation(err) {
		writeErr(w, http.StatusConflict, "a configuration item with that name already exists for the tenant")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update configuration item failed")
		return
	}
	a.writeConfigurationItem(w, r, id, http.StatusOK)
}

type ciRelationshipJSON struct {
	RelationshipID   string    `json:"relationship_id"`
	TenantID         string    `json:"tenant_id"`
	FromCIID         string    `json:"from_ci_id"`
	ToCIID           string    `json:"to_ci_id"`
	RelationshipType string    `json:"relationship_type"`
	CreatedAt        time.Time `json:"created_at"`
}

const ciRelationshipColumns = `relationship_id::text, tenant_id::text, from_ci_id::text, to_ci_id::text,
	relationship_type, created_at`

func scanCIRelationship(row pgx.Row) (ciRelationshipJSON, error) {
	var relationship ciRelationshipJSON
	err := row.Scan(&relationship.RelationshipID, &relationship.TenantID, &relationship.FromCIID,
		&relationship.ToCIID, &relationship.RelationshipType, &relationship.CreatedAt)
	return relationship, err
}

var ciRelationshipTypes = map[string]bool{
	"depends_on": true, "part_of": true, "connected_to": true,
}

type ciRelationshipInput struct {
	FromCIID         string `json:"from_ci_id"`
	ToCIID           string `json:"to_ci_id"`
	RelationshipType string `json:"relationship_type"`
}

// relationshipCreatesCycle reports whether adding from -> to of the given type
// closes a directed cycle. Only depends_on and part_of are hierarchy-like and
// therefore acyclic; connected_to is symmetric in meaning and may loop.
func relationshipCreatesCycle(ctx context.Context, tx pgx.Tx, from, to, relationshipType string) (bool, error) {
	var cycle bool
	err := tx.QueryRow(ctx,
		`WITH RECURSIVE reach(ci_id, depth) AS (
			SELECT to_ci_id, 1 FROM ci_relationships
			 WHERE from_ci_id = $1::uuid AND relationship_type = $3
			UNION ALL
			SELECT r.to_ci_id, reach.depth + 1
			 FROM ci_relationships r JOIN reach ON r.from_ci_id = reach.ci_id
			 WHERE r.relationship_type = $3 AND reach.depth < 50
		 )
		 SELECT EXISTS (SELECT 1 FROM reach WHERE ci_id = $2::uuid)`,
		to, from, relationshipType).Scan(&cycle)
	return cycle, err
}

func (a *httpAPI) createCIRelationship(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var req ciRelationshipInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if !validInventoryUUID(req.FromCIID) || !validInventoryUUID(req.ToCIID) || !ciRelationshipTypes[req.RelationshipType] {
		writeErr(w, http.StatusBadRequest, "from_ci_id, to_ci_id and a valid relationship_type required")
		return
	}
	if req.FromCIID == req.ToCIID {
		writeErr(w, http.StatusBadRequest, "a configuration item cannot relate to itself")
		return
	}
	var fromTenant, toTenant string
	if err := a.pool.QueryRow(r.Context(),
		`SELECT tenant_id::text FROM configuration_items WHERE ci_id = $1::uuid`, req.FromCIID).Scan(&fromTenant); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusBadRequest, "from configuration item not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item failed")
		return
	}
	if err := a.pool.QueryRow(r.Context(),
		`SELECT tenant_id::text FROM configuration_items WHERE ci_id = $1::uuid`, req.ToCIID).Scan(&toTenant); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusBadRequest, "to configuration item not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item failed")
		return
	}
	if fromTenant != toTenant {
		writeErr(w, http.StatusBadRequest, "configuration items belong to different tenants")
		return
	}
	relationshipID := newUUID()
	event := userChangeEvent(me, "ci_relationship", relationshipID, changeRequestID(r))
	var conflict string
	var created ciRelationshipJSON
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		// Serialise relationship writes so two opposing hierarchy edges cannot
		// both pass the cycle check concurrently.
		if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext('ci_relationships'))`); err != nil {
			return nil, nil, false, err
		}
		if req.RelationshipType != "connected_to" {
			cycle, err := relationshipCreatesCycle(r.Context(), tx, req.FromCIID, req.ToCIID, req.RelationshipType)
			if err != nil {
				return nil, nil, false, err
			}
			if cycle {
				conflict = "relationship would create a cycle"
				return nil, nil, false, errors.New(conflict)
			}
		}
		relationship, err := scanCIRelationship(tx.QueryRow(r.Context(),
			`INSERT INTO ci_relationships
			 (relationship_id, tenant_id, from_ci_id, to_ci_id, relationship_type)
			 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5)
			 RETURNING `+ciRelationshipColumns,
			relationshipID, fromTenant, req.FromCIID, req.ToCIID, req.RelationshipType))
		if err != nil {
			return nil, nil, false, err
		}
		created = relationship
		return nil, relationship, false, nil
	})
	if conflict != "" {
		writeErr(w, http.StatusConflict, conflict)
		return
	}
	if isOrderUniqueViolation(err) {
		writeErr(w, http.StatusConflict, "relationship already exists")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create relationship failed")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (a *httpAPI) listCIRelationships(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct{ parameter, column string }{
		{"tenant_id", "tenant_id"}, {"from_ci_id", "from_ci_id"}, {"to_ci_id", "to_ci_id"},
	} {
		value := r.URL.Query().Get(filter.parameter)
		if value == "" {
			continue
		}
		if !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, filter.parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if relationshipType := r.URL.Query().Get("relationship_type"); relationshipType != "" {
		if !ciRelationshipTypes[relationshipType] {
			writeErr(w, http.StatusBadRequest, "invalid relationship_type")
			return
		}
		args = append(args, relationshipType)
		clauses = append(clauses, "relationship_type = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT ` + ciRelationshipColumns + ` FROM ci_relationships`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY from_ci_id, to_ci_id, relationship_type LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, queryLimit(r.URL.Query().Get("limit"), 500, 2000))
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list relationships failed")
		return
	}
	defer rows.Close()
	out := []ciRelationshipJSON{}
	for rows.Next() {
		relationship, err := scanCIRelationship(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list relationships failed")
			return
		}
		out = append(out, relationship)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list relationships failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) deleteCIRelationship(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	event := userChangeEvent(me, "ci_relationship", id, changeRequestID(r))
	event.Action = "delete"
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		relationship, err := scanCIRelationship(tx.QueryRow(r.Context(),
			`SELECT `+ciRelationshipColumns+` FROM ci_relationships WHERE relationship_id = $1::uuid FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, nil
		}
		if err != nil {
			return nil, nil, false, err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM ci_relationships WHERE relationship_id = $1::uuid`, id); err != nil {
			return nil, nil, false, err
		}
		return relationship, nil, true, nil
	})
	if errors.Is(err, changeaudit.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "relationship not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete relationship failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type impactedConfigurationItem struct {
	configurationItemJSON
	Depth int `json:"depth"`
}

// configurationItemImpact walks incoming depends_on and part_of edges: if a
// dependency or parent fails, the items pointing at it are impacted.
func (a *httpAPI) configurationItemImpact(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var exists bool
	if err := a.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM configuration_items WHERE ci_id = $1::uuid)`, id).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "configuration item not found")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`WITH RECURSIVE impact(ci_id, depth) AS (
			SELECT $1::uuid, 0
			UNION ALL
			SELECT rel.from_ci_id, impact.depth + 1
			 FROM ci_relationships rel JOIN impact ON rel.to_ci_id = impact.ci_id
			 WHERE rel.relationship_type IN ('depends_on', 'part_of') AND impact.depth < 20
		 ),
		 nearest AS (
			SELECT ci_id, MIN(depth) AS depth FROM impact WHERE depth > 0 GROUP BY ci_id
		 )
		 SELECT `+strings.ReplaceAll(configurationItemColumns, "ci_id::text", "c.ci_id::text")+`, nearest.depth
		 FROM nearest
		 JOIN configuration_items c ON c.ci_id = nearest.ci_id
		 ORDER BY nearest.depth, c.name, c.ci_id`,
		id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item impact failed")
		return
	}
	defer rows.Close()
	out := []impactedConfigurationItem{}
	for rows.Next() {
		var item impactedConfigurationItem
		var attributes []byte
		if err := rows.Scan(&item.CIID, &item.TenantID, &item.Name, &item.Description, &item.CIType,
			&item.Status, &item.ServiceID, &item.ResourceID, &attributes, &item.CreatedAt, &item.UpdatedAt,
			&item.Depth); err != nil {
			writeErr(w, http.StatusInternalServerError, "read configuration item impact failed")
			return
		}
		item.Attributes = json.RawMessage(attributes)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "read configuration item impact failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ci_id": id, "impacted": out, "count": len(out)})
}
