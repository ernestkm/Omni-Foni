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

const (
	tmfServiceBase  = "/tmf-api/serviceInventoryManagement/v4/service"
	tmfResourceBase = "/tmf-api/resourceInventoryManagement/v4/resource"
)

// TMF638 service states map onto the SID service machine. States we do not
// model are rejected rather than guessed.
var tmfServiceStateToState = map[string]string{
	"designed":   "pending",
	"active":     "active",
	"inactive":   "suspended",
	"terminated": "terminated",
}

func tmfServiceState(state string) string {
	switch state {
	case "pending":
		return "designed"
	case "active":
		return "active"
	case "suspended":
		return "inactive"
	case "terminated":
		return "terminated"
	}
	return state
}

// TMF639 resource statuses map onto the SID resource machine. retired is
// exposed as terminated.
var tmfResourceStatusToState = map[string]string{
	"available":  "available",
	"reserved":   "reserved",
	"active":     "active",
	"terminated": "retired",
}

func tmfResourceStatus(state string) string {
	if state == "retired" {
		return "terminated"
	}
	return state
}

func tmfInventoryWindowValues(start, end *time.Time, fallback time.Time) (time.Time, *time.Time, error) {
	from := fallback
	if start != nil {
		from = *start
	}
	from = from.UTC().Truncate(time.Microsecond)
	var to *time.Time
	if end != nil {
		value := end.UTC().Truncate(time.Microsecond)
		if !value.After(from) {
			return time.Time{}, nil, errors.New("endDate must be after startDate")
		}
		to = &value
	}
	return from, to, nil
}

type tmfInventoryCanonicalRequest struct {
	Operation               string     `json:"operation"`
	Name                    string     `json:"name"`
	Description             string     `json:"description"`
	StartDate               *time.Time `json:"startDate,omitempty"`
	EndDate                 *time.Time `json:"endDate,omitempty"`
	ServiceSpecificationID  string     `json:"serviceSpecificationId,omitempty"`
	ResourceSpecificationID string     `json:"resourceSpecificationId,omitempty"`
	ProductOfferingID       string     `json:"productOfferingId,omitempty"`
	TenantID                string     `json:"tenantId,omitempty"`
	AccountID               string     `json:"accountId,omitempty"`
}

func tmfInventoryRequestHash(c tmfInventoryCanonicalRequest) string {
	encoded, _ := json.Marshal(c)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type tmfRelatedParty struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Type string `json:"@type"`
}

type tmfRelatedPartyCreate struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

// tmfInventoryRef is a TMF resource reference. Href is omitted for references
// whose target is not exposed as a TMF route in this slice.
type tmfInventoryRef struct {
	ID   string `json:"id"`
	Href string `json:"href,omitempty"`
	Name string `json:"name,omitempty"`
	Type string `json:"@type"`
}

type tmfServiceCreate struct {
	Name                 string                  `json:"name"`
	Description          string                  `json:"description"`
	State                string                  `json:"state"`
	ServiceSpecification *tmfReferenceCreate     `json:"serviceSpecification"`
	ProductOffering      *tmfReferenceCreate     `json:"productOffering"`
	RelatedParty         []tmfRelatedPartyCreate `json:"relatedParty"`
	StartDate            *time.Time              `json:"startDate"`
	EndDate              *time.Time              `json:"endDate"`
}

type tmfResourceCreate struct {
	Name                  string              `json:"name"`
	Description           string              `json:"description"`
	ResourceStatus        string              `json:"resourceStatus"`
	ResourceSpecification *tmfReferenceCreate `json:"resourceSpecification"`
	StartDate             *time.Time          `json:"startDate"`
	EndDate               *time.Time          `json:"endDate"`
}

type tmfServicePatch struct {
	Name        *string
	Description *string
	State       *string
	StartDate   *time.Time
	EndDate     *time.Time
	Window      bool
}

type tmfResourcePatch struct {
	Name           *string
	Description    *string
	ResourceStatus *string
	StartDate      *time.Time
	EndDate        *time.Time
	Window         bool
}

func decodeTMFServicePatch(w http.ResponseWriter, r *http.Request) (tmfServicePatch, bool) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return tmfServicePatch{}, false
	}
	var patch tmfServicePatch
	for key, raw := range body {
		switch key {
		case "name":
			if err := json.Unmarshal(raw, &patch.Name); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid name")
				return tmfServicePatch{}, false
			}
		case "description":
			if err := json.Unmarshal(raw, &patch.Description); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid description")
				return tmfServicePatch{}, false
			}
		case "state":
			if err := json.Unmarshal(raw, &patch.State); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid state")
				return tmfServicePatch{}, false
			}
		case "startDate":
			patch.Window = true
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &patch.StartDate); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid startDate")
					return tmfServicePatch{}, false
				}
			}
		case "endDate":
			patch.Window = true
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &patch.EndDate); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid endDate")
					return tmfServicePatch{}, false
				}
			}
		default:
			writeTMFError(w, http.StatusBadRequest,
				"only name, description, state, startDate and endDate are mutable")
			return tmfServicePatch{}, false
		}
	}
	if patch.Name == nil && patch.Description == nil && patch.State == nil && !patch.Window {
		writeTMFError(w, http.StatusBadRequest,
			"at least one of name, description, state, startDate, endDate is required")
		return tmfServicePatch{}, false
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) == "" {
		writeTMFError(w, http.StatusBadRequest, "name must not be empty")
		return tmfServicePatch{}, false
	}
	if patch.State != nil {
		if _, ok := tmfServiceStateToState[*patch.State]; !ok {
			writeTMFError(w, http.StatusBadRequest,
				"state must be designed, active, inactive or terminated")
			return tmfServicePatch{}, false
		}
	}
	return patch, true
}

func decodeTMFResourcePatch(w http.ResponseWriter, r *http.Request) (tmfResourcePatch, bool) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return tmfResourcePatch{}, false
	}
	var patch tmfResourcePatch
	for key, raw := range body {
		switch key {
		case "name":
			if err := json.Unmarshal(raw, &patch.Name); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid name")
				return tmfResourcePatch{}, false
			}
		case "description":
			if err := json.Unmarshal(raw, &patch.Description); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid description")
				return tmfResourcePatch{}, false
			}
		case "resourceStatus":
			if err := json.Unmarshal(raw, &patch.ResourceStatus); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid resourceStatus")
				return tmfResourcePatch{}, false
			}
		case "startDate":
			patch.Window = true
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &patch.StartDate); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid startDate")
					return tmfResourcePatch{}, false
				}
			}
		case "endDate":
			patch.Window = true
			if string(raw) != "null" {
				if err := json.Unmarshal(raw, &patch.EndDate); err != nil {
					writeTMFError(w, http.StatusBadRequest, "invalid endDate")
					return tmfResourcePatch{}, false
				}
			}
		default:
			writeTMFError(w, http.StatusBadRequest,
				"only name, description, resourceStatus, startDate and endDate are mutable")
			return tmfResourcePatch{}, false
		}
	}
	if patch.Name == nil && patch.Description == nil && patch.ResourceStatus == nil && !patch.Window {
		writeTMFError(w, http.StatusBadRequest,
			"at least one of name, description, resourceStatus, startDate, endDate is required")
		return tmfResourcePatch{}, false
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) == "" {
		writeTMFError(w, http.StatusBadRequest, "name must not be empty")
		return tmfResourcePatch{}, false
	}
	if patch.ResourceStatus != nil {
		if _, ok := tmfResourceStatusToState[*patch.ResourceStatus]; !ok {
			writeTMFError(w, http.StatusBadRequest,
				"resourceStatus must be available, reserved, active or terminated")
			return tmfResourcePatch{}, false
		}
	}
	return patch, true
}

type tmfServiceRecord struct {
	ID             string
	Name           string
	Description    string
	State          string
	From           time.Time
	To             *time.Time
	TenantID       string
	AccountID      *string
	SpecID         string
	SpecName       string
	OfferingID     *string
	OfferingName   *string
	FTTXType       *string
	FNOCode        *string
	CoverageStatus *string
	SLATier        *string
	StreetAddress  *string
	ErfOrStand     *string
	BuildingOrUnit *string
}

const tmfServiceColumns = `s.service_id::text, s.name, s.description, s.state,
	s.effective_from, s.effective_to, s.tenant_id::text, s.account_id,
	ss.service_specification_id::text, ss.name, po.product_offering_id::text, po.name,
	s.fttx_type, s.fno_code, s.coverage_status, s.sla_tier,
	s.street_address, s.erf_or_stand, s.building_or_unit`

const tmfServiceFrom = ` FROM services s
	JOIN service_specifications ss ON ss.service_specification_id = s.service_specification_id
	LEFT JOIN product_offerings po ON po.product_offering_id = s.product_offering_id`

func scanTMFService(row pgx.Row, extra ...any) (tmfServiceRecord, error) {
	var record tmfServiceRecord
	dest := []any{&record.ID, &record.Name, &record.Description, &record.State,
		&record.From, &record.To, &record.TenantID, &record.AccountID,
		&record.SpecID, &record.SpecName, &record.OfferingID, &record.OfferingName,
		&record.FTTXType, &record.FNOCode, &record.CoverageStatus, &record.SLATier,
		&record.StreetAddress, &record.ErfOrStand, &record.BuildingOrUnit}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

func (record tmfServiceRecord) response(resources []tmfInventoryRef) tmfService {
	if resources == nil {
		resources = []tmfInventoryRef{}
	}
	parties := []tmfRelatedParty{
		{ID: record.TenantID, Role: "tenant", Type: "RelatedParty"},
	}
	if record.AccountID != nil && *record.AccountID != "" {
		parties = append(parties, tmfRelatedParty{ID: *record.AccountID, Role: "customer", Type: "RelatedParty"})
	}
	out := tmfService{
		ID: record.ID, Href: tmfServiceBase + "/" + record.ID,
		Name: record.Name, Description: record.Description,
		State:                tmfServiceState(record.State),
		ServiceSpecification: tmfInventoryRef{ID: record.SpecID, Name: record.SpecName, Type: "ServiceSpecificationRef"},
		RelatedParty:         parties,
		SupportingResource:   resources,
		StartDate:            record.From,
		EndDate:              record.To,
		Type:                 "Service",
	}
	for _, c := range []struct {
		name  string
		value *string
	}{
		{"fttxType", record.FTTXType}, {"fnoCode", record.FNOCode},
		{"coverageStatus", record.CoverageStatus}, {"slaTier", record.SLATier},
		{"streetAddress", record.StreetAddress}, {"erfOrStand", record.ErfOrStand},
		{"buildingOrUnit", record.BuildingOrUnit},
	} {
		if c.value != nil && *c.value != "" {
			out.ServiceCharacteristic = append(out.ServiceCharacteristic,
				tmfCharacteristic{Name: c.name, ValueType: "string", Value: *c.value})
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
	return out
}

type tmfService struct {
	ID                    string              `json:"id"`
	Href                  string              `json:"href"`
	Name                  string              `json:"name"`
	Description           string              `json:"description"`
	State                 string              `json:"state"`
	ServiceSpecification  tmfInventoryRef     `json:"serviceSpecification"`
	ProductOffering       *tmfInventoryRef    `json:"productOffering,omitempty"`
	RelatedParty          []tmfRelatedParty   `json:"relatedParty"`
	SupportingResource    []tmfInventoryRef   `json:"supportingResource"`
	ServiceCharacteristic []tmfCharacteristic `json:"serviceCharacteristic,omitempty"`
	StartDate             time.Time           `json:"startDate"`
	EndDate               *time.Time          `json:"endDate,omitempty"`
	Type                  string              `json:"@type"`
}

// tmfCharacteristic is the TMF common characteristic shape.
type tmfCharacteristic struct {
	Name      string `json:"name"`
	ValueType string `json:"valueType"`
	Value     any    `json:"value"`
}

type tmfResourceRecord struct {
	ID            string
	Name          string
	Description   string
	State         string
	From          time.Time
	To            *time.Time
	SpecID        string
	SpecName      string
	FTTXType      string
	FNOCode       string
	CircuitID     string
	StreetAddress string
}

const tmfResourceColumns = `r.resource_id::text, r.name, r.description, r.state,
	r.effective_from, r.effective_to, rs.resource_specification_id::text, rs.name,
	COALESCE(f.fttx_type, ''), COALESCE(f.fno_code, ''), COALESCE(f.circuit_id, ''),
	COALESCE(f.street_address, '')`

// A resource supporting an FTTx service carries that access line's
// characteristics, which is how FTTx shows up in TMF639 without a second
// resource table.
const tmfResourceFrom = ` FROM resources r
	JOIN resource_specifications rs ON rs.resource_specification_id = r.resource_specification_id
	LEFT JOIN LATERAL (
	    SELECT fl.fttx_type, fl.fno_code, fl.circuit_id, fl.street_address
	    FROM service_resources sr
	    JOIN services svc ON svc.service_id = sr.service_id
	    JOIN fttx_access_lines fl ON fl.service_id = svc.service_id
	    WHERE sr.resource_id = r.resource_id
	    ORDER BY fl.created_at DESC LIMIT 1
	) f ON true`

func scanTMFResource(row pgx.Row, extra ...any) (tmfResourceRecord, error) {
	var record tmfResourceRecord
	dest := []any{&record.ID, &record.Name, &record.Description, &record.State,
		&record.From, &record.To, &record.SpecID, &record.SpecName,
		&record.FTTXType, &record.FNOCode, &record.CircuitID, &record.StreetAddress}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

func (record tmfResourceRecord) response() tmfResource {
	out := tmfResource{
		ID: record.ID, Href: tmfResourceBase + "/" + record.ID,
		Name: record.Name, Description: record.Description,
		ResourceStatus:        tmfResourceStatus(record.State),
		ResourceSpecification: tmfInventoryRef{ID: record.SpecID, Name: record.SpecName, Type: "ResourceSpecificationRef"},
		StartDate:             record.From,
		EndDate:               record.To,
		Type:                  "Resource",
	}
	for name, value := range map[string]string{
		"fttxType": record.FTTXType, "fnoCode": record.FNOCode,
		"circuitId": record.CircuitID, "streetAddress": record.StreetAddress,
	} {
		if value != "" {
			out.ResourceCharacteristic = append(out.ResourceCharacteristic,
				tmfCharacteristic{Name: name, ValueType: "string", Value: value})
		}
	}
	return out
}

type tmfResource struct {
	ID                     string              `json:"id"`
	Href                   string              `json:"href"`
	Name                   string              `json:"name"`
	Description            string              `json:"description"`
	ResourceStatus         string              `json:"resourceStatus"`
	ResourceSpecification  tmfInventoryRef     `json:"resourceSpecification"`
	ResourceCharacteristic []tmfCharacteristic `json:"resourceCharacteristic,omitempty"`
	StartDate              time.Time           `json:"startDate"`
	EndDate                *time.Time          `json:"endDate,omitempty"`
	Type                   string              `json:"@type"`
}

func (a *httpAPI) fetchTMFService(r *http.Request, id string, forUpdate bool) (tmfServiceRecord, error) {
	query := `SELECT ` + tmfServiceColumns + tmfServiceFrom + `
		WHERE s.service_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE OF s`
	}
	return scanTMFService(a.pool.QueryRow(r.Context(), query, id))
}

func (a *httpAPI) fetchTMFResource(r *http.Request, id string, forUpdate bool) (tmfResourceRecord, error) {
	query := `SELECT ` + tmfResourceColumns + tmfResourceFrom + `
		WHERE r.resource_id = $1::uuid`
	if forUpdate {
		query += ` FOR UPDATE OF r`
	}
	return scanTMFResource(a.pool.QueryRow(r.Context(), query, id))
}

// tmfResourcesForServices loads the supportingResource refs for a page of
// services in one query so listing never nests a query inside an open rows set.
func (a *httpAPI) tmfResourcesForServices(ctx context.Context, ids []string) (map[string][]tmfInventoryRef, error) {
	out := map[string][]tmfInventoryRef{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := a.pool.Query(ctx,
		`SELECT sr.service_id::text, r.resource_id::text, r.name
		 FROM service_resources sr
		 JOIN resources r ON r.resource_id = sr.resource_id
		 WHERE sr.service_id::text = ANY($1::text[])
		 ORDER BY sr.service_id, sr.resource_id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var serviceID, resourceID, name string
		if err := rows.Scan(&serviceID, &resourceID, &name); err != nil {
			return nil, err
		}
		out[serviceID] = append(out[serviceID], tmfInventoryRef{
			ID: resourceID, Href: tmfResourceBase + "/" + resourceID,
			Name: name, Type: "ResourceRef",
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *httpAPI) writeTMFService(w http.ResponseWriter, r *http.Request, id string, status int) {
	record, err := a.fetchTMFService(r, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service failed")
		return
	}
	resources, err := a.tmfResourcesForServices(r.Context(), []string{id})
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service resources failed")
		return
	}
	writeJSON(w, status, record.response(resources[id]))
}

func (a *httpAPI) writeTMFResource(w http.ResponseWriter, r *http.Request, id string, status int) {
	record, err := a.fetchTMFResource(r, id, false)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "resource not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read resource failed")
		return
	}
	writeJSON(w, status, record.response())
}

func (a *httpAPI) tmfServiceByKey(ctx context.Context, tenantID, key string) (string, string, bool, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT service_id::text, request_hash FROM services
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

func (a *httpAPI) tmfResourceByKey(ctx context.Context, key string) (string, string, bool, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT resource_id::text, request_hash FROM resources
		 WHERE idempotency_key = $1`, key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return id, hash, true, nil
}

// tmfReferenceState reads a same-database SID reference state for TMF creates,
// returning pgx.ErrNoRows when the reference does not exist.
func (a *httpAPI) tmfReferenceState(ctx context.Context, kind inventoryKind, id string) (string, error) {
	var state string
	err := a.pool.QueryRow(ctx,
		`SELECT state FROM `+string(kind)+` WHERE `+inventoryConfigs[kind].idColumn+` = $1::uuid`,
		id).Scan(&state)
	return state, err
}

// validateTMFReference rejects terminal references and reports missing ones with
// the TMF error envelope.
func (a *httpAPI) validateTMFReference(w http.ResponseWriter, r *http.Request, kind inventoryKind, id, label string) bool {
	state, err := a.tmfReferenceState(r.Context(), kind, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusBadRequest, label+" not found")
		return false
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read "+label+" failed")
		return false
	}
	if state == inventoryConfigs[kind].terminalState {
		writeTMFError(w, http.StatusConflict, label+" is retired")
		return false
	}
	return true
}

func (a *httpAPI) CreateTMFService(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfServiceCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.State != "" && req.State != "designed" {
		writeTMFError(w, http.StatusBadRequest, "state must be designed on create")
		return
	}
	specificationID := ""
	if req.ServiceSpecification != nil {
		specificationID = strings.TrimSpace(req.ServiceSpecification.ID)
	}
	if !validInventoryUUID(specificationID) {
		writeTMFError(w, http.StatusBadRequest, "serviceSpecification.id must be a UUID")
		return
	}
	offeringID := ""
	if req.ProductOffering != nil {
		offeringID = strings.TrimSpace(req.ProductOffering.ID)
		if !validInventoryUUID(offeringID) {
			writeTMFError(w, http.StatusBadRequest, "productOffering.id must be a UUID")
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
	requestHash := tmfInventoryRequestHash(tmfInventoryCanonicalRequest{
		Operation: "service", Name: req.Name, Description: req.Description,
		StartDate: req.StartDate, EndDate: req.EndDate,
		ServiceSpecificationID: specificationID, ProductOfferingID: offeringID,
		TenantID: tenantID, AccountID: accountID,
	})

	existingID, existingHash, found, err := a.tmfServiceByKey(r.Context(), tenantID, key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFService(w, r, existingID, http.StatusOK)
		return
	}
	if !a.validateTMFReference(w, r, serviceSpecKind, specificationID, "serviceSpecification") {
		return
	}
	if offeringID != "" && !a.validateTMFReference(w, r, offeringKind, offeringID, "productOffering") {
		return
	}

	var id string
	err = a.pool.QueryRow(r.Context(),
		`INSERT INTO services
		     (service_specification_id, product_offering_id, tenant_id, account_id,
		      name, description, state, effective_from, effective_to, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, 'pending', $7, $8, $9, $10)
		 RETURNING service_id::text`,
		specificationID, nullableUUID(offeringID), tenantID, nullableText(accountID),
		req.Name, req.Description, from, to, key, requestHash).Scan(&id)
	if isTMFUniqueViolation(err) {
		existingID, existingHash, found, readErr := a.tmfServiceByKey(r.Context(), tenantID, key)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFService(w, r, existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create service failed")
		return
	}
	a.writeTMFService(w, r, id, http.StatusCreated)
}

func (a *httpAPI) CreateTMFResource(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfResourceCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.ResourceStatus != "" && req.ResourceStatus != "available" {
		writeTMFError(w, http.StatusBadRequest, "resourceStatus must be available on create")
		return
	}
	specificationID := ""
	if req.ResourceSpecification != nil {
		specificationID = strings.TrimSpace(req.ResourceSpecification.ID)
	}
	if !validInventoryUUID(specificationID) {
		writeTMFError(w, http.StatusBadRequest, "resourceSpecification.id must be a UUID")
		return
	}
	from, to, err := tmfInventoryWindowValues(req.StartDate, req.EndDate, time.Now())
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := tmfInventoryRequestHash(tmfInventoryCanonicalRequest{
		Operation: "resource", Name: req.Name, Description: req.Description,
		StartDate: req.StartDate, EndDate: req.EndDate,
		ResourceSpecificationID: specificationID,
	})

	existingID, existingHash, found, err := a.tmfResourceByKey(r.Context(), key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFResource(w, r, existingID, http.StatusOK)
		return
	}
	if !a.validateTMFReference(w, r, resourceSpecKind, specificationID, "resourceSpecification") {
		return
	}

	var id string
	err = a.pool.QueryRow(r.Context(),
		`INSERT INTO resources
		     (resource_specification_id, name, description, state, effective_from, effective_to,
		      idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, 'available', $4, $5, $6, $7)
		 RETURNING resource_id::text`,
		specificationID, req.Name, req.Description, from, to, key, requestHash).Scan(&id)
	if isTMFUniqueViolation(err) {
		existingID, existingHash, found, readErr := a.tmfResourceByKey(r.Context(), key)
		if readErr != nil || !found {
			writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFResource(w, r, existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create resource failed")
		return
	}
	a.writeTMFResource(w, r, id, http.StatusCreated)
}

func nullableUUID(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (a *httpAPI) ListTMFServices(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if state := r.URL.Query().Get("state"); state != "" {
		mapped, ok := tmfServiceStateToState[state]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid state")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "s.state = $"+strconv.Itoa(len(args)))
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "s.name = $"+strconv.Itoa(len(args)))
	}
	for _, filter := range []struct{ parameter, column string }{
		{"serviceSpecificationId", "s.service_specification_id"},
		{"productOfferingId", "s.product_offering_id"},
		{"tenantId", "s.tenant_id"},
	} {
		value := strings.TrimSpace(r.URL.Query().Get(filter.parameter))
		if value == "" {
			continue
		}
		if !validInventoryUUID(value) {
			writeTMFError(w, http.StatusBadRequest, filter.parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if accountID := strings.TrimSpace(r.URL.Query().Get("accountId")); accountID != "" {
		args = append(args, accountID)
		clauses = append(clauses, "s.account_id = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT ` + tmfServiceColumns + `, count(*) OVER()` + tmfServiceFrom
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY s.created_at, s.service_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list services failed")
		return
	}
	records := []tmfServiceRecord{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFService(rows, &totalValue)
		if err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list services failed")
			return
		}
		total = totalValue
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list services failed")
		return
	}
	rows.Close()

	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	resources, err := a.tmfResourcesForServices(r.Context(), ids)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service resources failed")
		return
	}
	out := make([]tmfService, 0, len(records))
	for _, record := range records {
		out = append(out, record.response(resources[record.ID]))
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) ListTMFResources(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if status := r.URL.Query().Get("resourceStatus"); status != "" {
		mapped, ok := tmfResourceStatusToState[status]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid resourceStatus")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "r.state = $"+strconv.Itoa(len(args)))
	}
	if name := strings.TrimSpace(r.URL.Query().Get("name")); name != "" {
		args = append(args, name)
		clauses = append(clauses, "r.name = $"+strconv.Itoa(len(args)))
	}
	if specificationID := strings.TrimSpace(r.URL.Query().Get("resourceSpecificationId")); specificationID != "" {
		if !validInventoryUUID(specificationID) {
			writeTMFError(w, http.StatusBadRequest, "resourceSpecificationId must be a UUID")
			return
		}
		args = append(args, specificationID)
		clauses = append(clauses, "r.resource_specification_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT ` + tmfResourceColumns + `, count(*) OVER()` + tmfResourceFrom
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY r.created_at, r.resource_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list resources failed")
		return
	}
	defer rows.Close()
	out := []tmfResource{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFResource(rows, &totalValue)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list resources failed")
			return
		}
		total = totalValue
		out = append(out, record.response())
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list resources failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) GetTMFService(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFService(w, r, id, http.StatusOK)
}

func (a *httpAPI) GetTMFResource(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFResource(w, r, id, http.StatusOK)
}

func (a *httpAPI) PatchTMFService(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, ok := decodeTMFServicePatch(w, r)
	if !ok {
		return
	}
	record, err := a.fetchTMFService(r, id, true)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update service failed")
		return
	}
	if record.State == "terminated" {
		writeTMFError(w, http.StatusConflict, "terminated service is immutable")
		return
	}
	targetState := record.State
	if patch.State != nil {
		targetState = tmfServiceStateToState[*patch.State]
		if targetState != record.State &&
			!inventoryConfigs[serviceKind].transitions[record.State][targetState] {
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
	if patch.Window {
		from, to, err = tmfInventoryWindowValues(patch.StartDate, patch.EndDate, record.From)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if targetState == "terminated" && to == nil {
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.After(from) {
			now = from.Add(time.Microsecond) // timestamptz has microsecond precision
		}
		to = &now
	}
	if _, err := a.pool.Exec(r.Context(),
		`UPDATE services
		 SET name = $2, description = $3, state = $4, effective_from = $5, effective_to = $6
		 WHERE service_id = $1::uuid`,
		id, name, description, targetState, from, to); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update service failed")
		return
	}
	a.writeTMFService(w, r, id, http.StatusOK)
}

func (a *httpAPI) PatchTMFResource(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, ok := decodeTMFResourcePatch(w, r)
	if !ok {
		return
	}
	record, err := a.fetchTMFResource(r, id, true)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "resource not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update resource failed")
		return
	}
	if record.State == "retired" {
		writeTMFError(w, http.StatusConflict, "terminated resource is immutable")
		return
	}
	targetState := record.State
	if patch.ResourceStatus != nil {
		targetState = tmfResourceStatusToState[*patch.ResourceStatus]
		if targetState != record.State &&
			!inventoryConfigs[resourceKind].transitions[record.State][targetState] {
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
	if patch.Window {
		from, to, err = tmfInventoryWindowValues(patch.StartDate, patch.EndDate, record.From)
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
		`UPDATE resources
		 SET name = $2, description = $3, state = $4, effective_from = $5, effective_to = $6
		 WHERE resource_id = $1::uuid`,
		id, name, description, targetState, from, to); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "update resource failed")
		return
	}
	a.writeTMFResource(w, r, id, http.StatusOK)
}
