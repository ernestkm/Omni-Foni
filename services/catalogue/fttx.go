package main

import (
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

	"omnifoni/changeaudit"
)

// FTTx access inventory (FTTH/FTTP/FTTB/FTTC/FTTN/FTTA): one row per FNO
// access line carrying the physical/logical elements and the premises. The
// FNO gateway dispatches provisioning from these rows; see services/mnogateway.

var fttxTypes = map[string]bool{
	"ftth": true, "fttp": true, "fttb": true, "fttc": true, "fttn": true, "ftta": true,
}

var fttxAccessStatuses = map[string]bool{
	"available": true, "reserved": true, "provisioning": true,
	"active": true, "suspended": true, "ceased": true,
}

// fttxTransitions is forward-only; ceased is terminal.
var fttxTransitions = map[string]map[string]bool{
	"available":    {"reserved": true, "provisioning": true, "ceased": true},
	"reserved":     {"available": true, "provisioning": true, "ceased": true},
	"provisioning": {"active": true, "reserved": true, "ceased": true},
	"active":       {"suspended": true, "ceased": true},
	"suspended":    {"active": true, "ceased": true},
}

var fttxCoverageStatuses = map[string]bool{
	"covered": true, "uncovered": true, "unknown": true, "planned": true,
}

var fttxCodeRE = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)
var fttxCircuitRE = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,100}$`)

type fttxValidationError struct{ msg string }

func (e fttxValidationError) Error() string { return e.msg }

func fttxBad(format string, args ...any) error {
	return fttxValidationError{msg: fmt.Sprintf(format, args...)}
}

type fttxAccessJSON struct {
	AccessID       string    `json:"access_id"`
	TenantID       string    `json:"tenant_id"`
	AccountID      *string   `json:"account_id"`
	ServiceID      *string   `json:"service_id"`
	FTTXType       string    `json:"fttx_type"`
	FNOCode        string    `json:"fno_code"`
	CircuitID      string    `json:"circuit_id"`
	ONTSerial      *string   `json:"ont_serial"`
	CPESerial      *string   `json:"cpe_serial"`
	OLTPort        *string   `json:"olt_port"`
	SplitterPort   *string   `json:"splitter_port"`
	CabinetID      *string   `json:"cabinet_id"`
	NodeID         *string   `json:"node_id"`
	AntennaLinkID  *string   `json:"antenna_link_id"`
	SVLAN          *int32    `json:"svlan"`
	CVLAN          *int32    `json:"cvlan"`
	PPPoEUsername  *string   `json:"pppoe_username"`
	AccessStatus   string    `json:"access_status"`
	StreetAddress  string    `json:"street_address"`
	ErfOrStand     string    `json:"erf_or_stand"`
	BuildingOrUnit string    `json:"building_or_unit"`
	CoverageStatus string    `json:"coverage_status"`
	SLATier        string    `json:"sla_tier"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type fttxEventJSON struct {
	EventID    int64     `json:"event_id"`
	AccessID   string    `json:"access_id"`
	FromStatus *string   `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Reason     string    `json:"reason"`
	Actor      string    `json:"actor"`
	CreatedAt  time.Time `json:"created_at"`
}

const fttxColumns = `access_id::text, tenant_id::text, account_id, service_id::text,
	fttx_type, fno_code, circuit_id, ont_serial, cpe_serial, olt_port, splitter_port,
	cabinet_id, node_id, antenna_link_id, svlan, cvlan, pppoe_username, access_status,
	street_address, erf_or_stand, building_or_unit, coverage_status, sla_tier,
	created_at, updated_at`

func scanFTTX(row pgx.Row) (fttxAccessJSON, error) {
	var f fttxAccessJSON
	err := row.Scan(&f.AccessID, &f.TenantID, &f.AccountID, &f.ServiceID,
		&f.FTTXType, &f.FNOCode, &f.CircuitID, &f.ONTSerial, &f.CPESerial,
		&f.OLTPort, &f.SplitterPort, &f.CabinetID, &f.NodeID, &f.AntennaLinkID,
		&f.SVLAN, &f.CVLAN, &f.PPPoEUsername, &f.AccessStatus,
		&f.StreetAddress, &f.ErfOrStand, &f.BuildingOrUnit, &f.CoverageStatus,
		&f.SLATier, &f.CreatedAt, &f.UpdatedAt)
	return f, err
}

func (a *httpAPI) fttxByID(w http.ResponseWriter, r *http.Request, id string) (fttxAccessJSON, bool) {
	record, err := scanFTTX(a.pool.QueryRow(r.Context(),
		`SELECT `+fttxColumns+` FROM fttx_access_lines WHERE access_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "access line not found")
		return fttxAccessJSON{}, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read access line failed")
		return fttxAccessJSON{}, false
	}
	return record, true
}

func fttxWriteError(w http.ResponseWriter, err error, fallback string) {
	var pgErr interface{ SQLState() string }
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeErr(w, http.StatusNotFound, "access line not found")
	case errors.As(err, &pgErr) && pgErr.SQLState() == "23505":
		writeErr(w, http.StatusConflict, "circuit or ONT serial already allocated")
	default:
		writeErr(w, http.StatusInternalServerError, fallback)
	}
}

type fttxCreateRequest struct {
	TenantID       string `json:"tenant_id"`
	AccountID      string `json:"account_id"`
	ServiceID      string `json:"service_id"`
	FTTXType       string `json:"fttx_type"`
	FNOCode        string `json:"fno_code"`
	CircuitID      string `json:"circuit_id"`
	ONTSerial      string `json:"ont_serial"`
	CPESerial      string `json:"cpe_serial"`
	OLTPort        string `json:"olt_port"`
	SplitterPort   string `json:"splitter_port"`
	CabinetID      string `json:"cabinet_id"`
	NodeID         string `json:"node_id"`
	AntennaLinkID  string `json:"antenna_link_id"`
	SVLAN          *int32 `json:"svlan"`
	CVLAN          *int32 `json:"cvlan"`
	PPPoEUsername  string `json:"pppoe_username"`
	StreetAddress  string `json:"street_address"`
	ErfOrStand     string `json:"erf_or_stand"`
	BuildingOrUnit string `json:"building_or_unit"`
	CoverageStatus string `json:"coverage_status"`
	SLATier        string `json:"sla_tier"`
}

func validVLAN(v *int32) bool { return v == nil || (*v >= 0 && *v <= 4094) }

// validateFTTX enforces the shared and type-specific FTTx requirements.
func validateFTTX(fttxType, fnoCode, circuitID, coverage, street, building,
	cabinet, node, antenna, sla string, svlan, cvlan *int32) error {
	if !fttxTypes[fttxType] {
		return fttxBad("fttx_type must be one of ftth|fttp|fttb|fttc|fttn|ftta")
	}
	if !fttxCodeRE.MatchString(fnoCode) {
		return fttxBad("fno_code must be a short lowercase token")
	}
	if !fttxCircuitRE.MatchString(circuitID) {
		return fttxBad("circuit_id is required (max 100, letters/digits/._:/-)")
	}
	if !fttxCoverageStatuses[coverage] {
		return fttxBad("coverage_status must be covered|uncovered|unknown|planned")
	}
	if strings.TrimSpace(sla) == "" || len(sla) > 32 {
		return fttxBad("sla_tier is required (max 32 chars)")
	}
	if strings.TrimSpace(street) == "" {
		return fttxBad("street_address is required")
	}
	if !validVLAN(svlan) || !validVLAN(cvlan) {
		return fttxBad("svlan/cvlan must be 0-4094")
	}
	switch fttxType {
	case "fttb":
		if strings.TrimSpace(building) == "" {
			return fttxBad("fttb requires building_or_unit")
		}
	case "fttc":
		if strings.TrimSpace(cabinet) == "" {
			return fttxBad("fttc requires cabinet_id")
		}
	case "fttn":
		if strings.TrimSpace(node) == "" {
			return fttxBad("fttn requires node_id")
		}
	case "ftta":
		if strings.TrimSpace(antenna) == "" {
			return fttxBad("ftta requires antenna_link_id")
		}
	}
	return nil
}

func nullText(v string) any {
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	return v
}

func optionalText(v string) *string {
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	return &v
}

func textOr(v *string, fallback string) string {
	if v == nil {
		return fallback
	}
	return *v
}

func (a *httpAPI) createFTTXAccess(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var req fttxCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.TenantID = strings.TrimSpace(req.TenantID)
	req.FTTXType = strings.ToLower(strings.TrimSpace(req.FTTXType))
	req.FNOCode = strings.ToLower(strings.TrimSpace(req.FNOCode))
	req.CircuitID = strings.TrimSpace(req.CircuitID)
	req.CoverageStatus = strings.ToLower(strings.TrimSpace(req.CoverageStatus))
	req.SLATier = strings.TrimSpace(req.SLATier)
	if req.CoverageStatus == "" {
		req.CoverageStatus = "unknown"
	}
	if req.SLATier == "" {
		req.SLATier = "standard"
	}
	if !validInventoryUUID(req.TenantID) {
		writeErr(w, http.StatusBadRequest, "tenant_id is required")
		return
	}
	if req.ServiceID != "" && !validInventoryUUID(req.ServiceID) {
		writeErr(w, http.StatusBadRequest, "invalid service_id")
		return
	}
	if err := validateFTTX(req.FTTXType, req.FNOCode, req.CircuitID, req.CoverageStatus,
		req.StreetAddress, req.BuildingOrUnit, req.CabinetID, req.NodeID,
		req.AntennaLinkID, req.SLATier, req.SVLAN, req.CVLAN); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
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
		`SELECT access_id::text, request_hash FROM fttx_access_lines
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, req.TenantID, idempotencyKey).
		Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		if record, found := a.fttxByID(w, r, existingID); found {
			writeJSON(w, http.StatusOK, record)
		}
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read access replay failed")
		return
	}

	entityKey := req.FNOCode + "/" + req.CircuitID
	event := userChangeEvent(me, "fttx_access_line", entityKey, changeRequestID(r))
	var accessID string
	err = changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		err := tx.QueryRow(r.Context(),
			`INSERT INTO fttx_access_lines
			     (tenant_id, account_id, service_id, fttx_type, fno_code, circuit_id,
			      ont_serial, cpe_serial, olt_port, splitter_port, cabinet_id, node_id,
			      antenna_link_id, svlan, cvlan, pppoe_username, street_address,
			      erf_or_stand, building_or_unit, coverage_status, sla_tier,
			      idempotency_key, request_hash)
			 VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
			         $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
			 RETURNING access_id::text`,
			req.TenantID, nullText(req.AccountID), nullText(req.ServiceID), req.FTTXType,
			req.FNOCode, req.CircuitID, nullText(req.ONTSerial), nullText(req.CPESerial),
			nullText(req.OLTPort), nullText(req.SplitterPort), nullText(req.CabinetID),
			nullText(req.NodeID), nullText(req.AntennaLinkID), req.SVLAN, req.CVLAN,
			nullText(req.PPPoEUsername), req.StreetAddress, req.ErfOrStand,
			req.BuildingOrUnit, req.CoverageStatus, req.SLATier, idempotencyKey,
			requestHash).Scan(&accessID)
		if err != nil {
			return nil, nil, false, err
		}
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO fttx_access_events (access_id, from_status, to_status, reason, actor)
			 VALUES ($1::uuid, NULL, 'available', 'created', $2)`, accessID, me.Email); err != nil {
			return nil, nil, false, err
		}
		after, err := scanFTTX(tx.QueryRow(r.Context(),
			`SELECT `+fttxColumns+` FROM fttx_access_lines WHERE access_id = $1::uuid`, accessID))
		return nil, after, false, err
	})
	if err != nil {
		fttxWriteError(w, err, "create access line failed")
		return
	}
	if record, found := a.fttxByID(w, r, accessID); found {
		writeJSON(w, http.StatusCreated, record)
	}
}

func (a *httpAPI) listFTTXAccesses(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	query := `SELECT ` + fttxColumns + ` FROM fttx_access_lines`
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
	if v := strings.ToLower(q.Get("fttx_type")); v != "" {
		if !fttxTypes[v] {
			writeErr(w, http.StatusBadRequest, "invalid fttx_type")
			return
		}
		add("fttx_type", v, false)
	}
	if v := q.Get("access_status"); v != "" {
		if !fttxAccessStatuses[v] {
			writeErr(w, http.StatusBadRequest, "invalid access_status")
			return
		}
		add("access_status", v, false)
	}
	if v := strings.ToLower(q.Get("fno_code")); v != "" {
		add("fno_code", v, false)
	}
	for _, f := range []struct{ parameter, column string }{
		{"tenant_id", "tenant_id"}, {"service_id", "service_id"},
	} {
		if v := q.Get(f.parameter); v != "" {
			if !validInventoryUUID(v) {
				writeErr(w, http.StatusBadRequest, "invalid "+f.parameter)
				return
			}
			add(f.column, v, true)
		}
	}
	if v := strings.TrimSpace(q.Get("account_id")); v != "" {
		add("account_id", v, false)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, access_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list access lines failed")
		return
	}
	defer rows.Close()
	out := []fttxAccessJSON{}
	for rows.Next() {
		record, err := scanFTTX(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list access lines failed")
			return
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list access lines failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getFTTXAccess(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	if record, found := a.fttxByID(w, r, id); found {
		writeJSON(w, http.StatusOK, record)
	}
}

type fttxPatchRequest struct {
	AccessStatus   *string `json:"access_status"`
	ServiceID      *string `json:"service_id"`
	AccountID      *string `json:"account_id"`
	ONTSerial      *string `json:"ont_serial"`
	CPESerial      *string `json:"cpe_serial"`
	OLTPort        *string `json:"olt_port"`
	SplitterPort   *string `json:"splitter_port"`
	CabinetID      *string `json:"cabinet_id"`
	NodeID         *string `json:"node_id"`
	AntennaLinkID  *string `json:"antenna_link_id"`
	SVLAN          *int32  `json:"svlan"`
	CVLAN          *int32  `json:"cvlan"`
	PPPoEUsername  *string `json:"pppoe_username"`
	StreetAddress  *string `json:"street_address"`
	ErfOrStand     *string `json:"erf_or_stand"`
	BuildingOrUnit *string `json:"building_or_unit"`
	CoverageStatus *string `json:"coverage_status"`
	SLATier        *string `json:"sla_tier"`
	Reason         string  `json:"reason"`
}

func (a *httpAPI) patchFTTXAccess(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req fttxPatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if (req.SVLAN != nil && !validVLAN(req.SVLAN)) || (req.CVLAN != nil && !validVLAN(req.CVLAN)) {
		writeErr(w, http.StatusBadRequest, "svlan/cvlan must be 0-4094")
		return
	}
	if req.AccessStatus != nil && !fttxAccessStatuses[*req.AccessStatus] {
		writeErr(w, http.StatusBadRequest, "invalid access_status")
		return
	}
	if req.CoverageStatus != nil && !fttxCoverageStatuses[*req.CoverageStatus] {
		writeErr(w, http.StatusBadRequest, "invalid coverage_status")
		return
	}
	if req.ServiceID != nil && *req.ServiceID != "" && !validInventoryUUID(*req.ServiceID) {
		writeErr(w, http.StatusBadRequest, "invalid service_id")
		return
	}

	event := userChangeEvent(me, "fttx_access_line", id, changeRequestID(r))
	var after fttxAccessJSON
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		before, err := scanFTTX(tx.QueryRow(r.Context(),
			`SELECT `+fttxColumns+` FROM fttx_access_lines WHERE access_id = $1::uuid FOR UPDATE`, id))
		if err != nil {
			return nil, nil, false, err
		}
		next := before
		if req.AccessStatus != nil && *req.AccessStatus != before.AccessStatus {
			if !fttxTransitions[before.AccessStatus][*req.AccessStatus] {
				return nil, nil, false, fttxBad("illegal transition %s -> %s",
					before.AccessStatus, *req.AccessStatus)
			}
			next.AccessStatus = *req.AccessStatus
		}
		if req.ServiceID != nil {
			if *req.ServiceID == "" {
				next.ServiceID = nil
			} else {
				next.ServiceID = req.ServiceID
			}
		}
		if req.AccountID != nil {
			next.AccountID = optionalText(*req.AccountID)
		}
		set := func(dst **string, src *string) {
			if src != nil {
				*dst = optionalText(*src)
			}
		}
		set(&next.ONTSerial, req.ONTSerial)
		set(&next.CPESerial, req.CPESerial)
		set(&next.OLTPort, req.OLTPort)
		set(&next.SplitterPort, req.SplitterPort)
		set(&next.CabinetID, req.CabinetID)
		set(&next.NodeID, req.NodeID)
		set(&next.AntennaLinkID, req.AntennaLinkID)
		set(&next.PPPoEUsername, req.PPPoEUsername)
		if req.SVLAN != nil {
			next.SVLAN = req.SVLAN
		}
		if req.CVLAN != nil {
			next.CVLAN = req.CVLAN
		}
		if req.StreetAddress != nil {
			next.StreetAddress = strings.TrimSpace(*req.StreetAddress)
		}
		if req.ErfOrStand != nil {
			next.ErfOrStand = strings.TrimSpace(*req.ErfOrStand)
		}
		if req.BuildingOrUnit != nil {
			next.BuildingOrUnit = strings.TrimSpace(*req.BuildingOrUnit)
		}
		if req.CoverageStatus != nil {
			next.CoverageStatus = *req.CoverageStatus
		}
		if req.SLATier != nil {
			next.SLATier = strings.TrimSpace(*req.SLATier)
		}
		if err := validateFTTX(next.FTTXType, next.FNOCode, next.CircuitID, next.CoverageStatus,
			next.StreetAddress, next.BuildingOrUnit, textOr(next.CabinetID, ""),
			textOr(next.NodeID, ""), textOr(next.AntennaLinkID, ""), next.SLATier,
			next.SVLAN, next.CVLAN); err != nil {
			return nil, nil, false, err
		}
		if _, err := tx.Exec(r.Context(),
			`UPDATE fttx_access_lines SET
			     account_id = $2, service_id = $3::uuid, ont_serial = $4, cpe_serial = $5,
			     olt_port = $6, splitter_port = $7, cabinet_id = $8, node_id = $9,
			     antenna_link_id = $10, svlan = $11, cvlan = $12, pppoe_username = $13,
			     access_status = $14, street_address = $15, erf_or_stand = $16,
			     building_or_unit = $17, coverage_status = $18, sla_tier = $19,
			     updated_at = now()
			 WHERE access_id = $1::uuid`,
			id, next.AccountID, next.ServiceID, next.ONTSerial, next.CPESerial,
			next.OLTPort, next.SplitterPort, next.CabinetID, next.NodeID,
			next.AntennaLinkID, next.SVLAN, next.CVLAN, next.PPPoEUsername,
			next.AccessStatus, next.StreetAddress, next.ErfOrStand,
			next.BuildingOrUnit, next.CoverageStatus, next.SLATier); err != nil {
			return nil, nil, false, err
		}
		if next.AccessStatus != before.AccessStatus {
			reason := strings.TrimSpace(req.Reason)
			if reason == "" {
				reason = "status_changed"
			}
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO fttx_access_events (access_id, from_status, to_status, reason, actor)
				 VALUES ($1::uuid, $2, $3, $4, $5)`,
				id, before.AccessStatus, next.AccessStatus, reason, me.Email); err != nil {
				return nil, nil, false, err
			}
		}
		after = next
		return before, next, true, nil
	})
	if err != nil {
		var invalid fttxValidationError
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			writeErr(w, http.StatusNotFound, "access line not found")
		case errors.As(err, &invalid):
			writeErr(w, http.StatusBadRequest, invalid.msg)
		default:
			fttxWriteError(w, err, "update access line failed")
		}
		return
	}
	writeJSON(w, http.StatusOK, after)
}

func (a *httpAPI) listFTTXAccessEvents(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT event_id, access_id::text, from_status, to_status, reason, actor, created_at
		 FROM fttx_access_events WHERE access_id = $1::uuid ORDER BY event_id`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list access events failed")
		return
	}
	defer rows.Close()
	out := []fttxEventJSON{}
	for rows.Next() {
		var e fttxEventJSON
		if err := rows.Scan(&e.EventID, &e.AccessID, &e.FromStatus, &e.ToStatus,
			&e.Reason, &e.Actor, &e.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list access events failed")
			return
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list access events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
