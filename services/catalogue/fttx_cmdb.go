package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"omnifoni/changeaudit"
)

// FTTx topology in the CMDB: an access line becomes a configuration item and
// can be attached under a parent node/cabinet CI with depends_on, so the
// existing transitive impact query shows which FTTH/FTTP services a failed
// FTTN/FTTC/FTTB element affects.

type fttxCIResponse struct {
	CIID           string `json:"ci_id"`
	RelationshipID string `json:"relationship_id,omitempty"`
}

func (a *httpAPI) createFTTXConfigurationItem(w http.ResponseWriter, r *http.Request) {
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
		ParentCIID       string `json:"parent_ci_id"`
		CIType           string `json:"ci_type"`
		RelationshipType string `json:"relationship_type"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	}
	if req.CIType == "" {
		req.CIType = "network"
	}
	if !configurationItemTypes[req.CIType] {
		writeErr(w, http.StatusBadRequest, "invalid ci_type")
		return
	}
	if req.RelationshipType == "" {
		req.RelationshipType = "depends_on"
	}
	if req.ParentCIID != "" && !validInventoryUUID(req.ParentCIID) {
		writeErr(w, http.StatusBadRequest, "invalid parent_ci_id")
		return
	}

	access, err := scanFTTX(a.pool.QueryRow(r.Context(),
		`SELECT `+fttxColumns+` FROM fttx_access_lines WHERE access_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "access line not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read access line failed")
		return
	}

	// Idempotent: one CI per access line, keyed by the access id in attributes.
	var existing string
	err = a.pool.QueryRow(r.Context(),
		`SELECT ci_id::text FROM configuration_items
		 WHERE tenant_id = $1::uuid AND attributes->>'fttx_access_id' = $2`,
		access.TenantID, access.AccessID).Scan(&existing)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read configuration item failed")
		return
	}
	if existing != "" {
		writeJSON(w, http.StatusOK, fttxCIResponse{CIID: existing})
		return
	}
	if req.ParentCIID != "" {
		var parentTenant string
		if err := a.pool.QueryRow(r.Context(),
			`SELECT tenant_id::text FROM configuration_items WHERE ci_id = $1::uuid`,
			req.ParentCIID).Scan(&parentTenant); errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusBadRequest, "parent configuration item not found")
			return
		} else if err != nil {
			writeErr(w, http.StatusInternalServerError, "read parent configuration item failed")
			return
		}
		if parentTenant != access.TenantID {
			writeErr(w, http.StatusBadRequest, "parent configuration item belongs to another tenant")
			return
		}
	}

	ciID := newUUID()
	attributes, _ := json.Marshal(map[string]any{
		"fttx_access_id": access.AccessID, "fttx_type": access.FTTXType,
		"fno_code": access.FNOCode, "circuit_id": access.CircuitID,
		"access_status": access.AccessStatus, "street_address": access.StreetAddress,
		"cabinet_id": access.CabinetID, "node_id": access.NodeID,
		"antenna_link_id": access.AntennaLinkID,
	})
	event := userChangeEvent(me, "configuration_item", ciID, changeRequestID(r))
	var relationshipID string
	err = changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO configuration_items
			 (ci_id, tenant_id, name, description, ci_type, attributes)
			 VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::jsonb)`,
			ciID, access.TenantID, "FTTx "+access.CircuitID,
			access.FTTXType+" access "+access.AccessStatus, req.CIType, string(attributes)); err != nil {
			return nil, nil, false, err
		}
		if req.ParentCIID == "" {
			return nil, map[string]string{"ci_id": ciID}, false, nil
		}
		relationshipID = newUUID()
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO ci_relationships
			 (relationship_id, tenant_id, from_ci_id, to_ci_id, relationship_type)
			 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5)`,
			relationshipID, access.TenantID, ciID, req.ParentCIID, req.RelationshipType); err != nil {
			return nil, nil, false, err
		}
		return nil, map[string]string{"ci_id": ciID, "relationship_id": relationshipID}, false, nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create fttx configuration item failed")
		return
	}
	writeJSON(w, http.StatusCreated, fttxCIResponse{CIID: ciID, RelationshipID: relationshipID})
}

// listFTTXTopology returns the FTTx CIs and their relationships for a tenant.
func (a *httpAPI) listFTTXTopology(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	tenantID := r.URL.Query().Get("tenant_id")
	if !validInventoryUUID(tenantID) {
		writeErr(w, http.StatusBadRequest, "tenant_id must be a UUID")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT c.ci_id::text, c.name, c.ci_type, c.status, c.attributes->>'fttx_type',
		        c.attributes->>'circuit_id', c.attributes->>'fno_code',
		        COALESCE(rel.parent_id, '')
		 FROM configuration_items c
		 LEFT JOIN LATERAL (
		     SELECT to_ci_id::text AS parent_id FROM ci_relationships
		     WHERE from_ci_id = c.ci_id AND relationship_type IN ('depends_on', 'part_of')
		     ORDER BY created_at LIMIT 1
		 ) rel ON true
		 WHERE c.tenant_id = $1::uuid AND c.attributes ? 'fttx_access_id'
		 ORDER BY c.name`, tenantID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list fttx topology failed")
		return
	}
	defer rows.Close()
	out := []map[string]string{}
	for rows.Next() {
		var ciID, name, ciType, state, fttxType, circuit, fno, parent string
		if err := rows.Scan(&ciID, &name, &ciType, &state, &fttxType, &circuit, &fno, &parent); err != nil {
			writeErr(w, http.StatusInternalServerError, "list fttx topology failed")
			return
		}
		out = append(out, map[string]string{
			"ci_id": ciID, "name": name, "ci_type": ciType, "status": state,
			"fttx_type": fttxType, "circuit_id": circuit, "fno_code": fno, "parent_ci_id": parent,
		})
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list fttx topology failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
