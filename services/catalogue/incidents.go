package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// itilQuerier is the subset of pgxpool.Pool and pgx.Tx used by the incident
// and problem stores, so the same validation runs inside and outside a
// transaction.
type itilQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type incidentCIJSON struct {
	CIID   string `json:"ci_id"`
	Name   string `json:"name"`
	CIType string `json:"ci_type"`
	Impact string `json:"impact"`
}

type incidentEventJSON struct {
	IncidentEventID int64     `json:"incident_event_id"`
	IncidentID      string    `json:"incident_id"`
	FromState       *string   `json:"from_state"`
	ToState         string    `json:"to_state"`
	Reason          *string   `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

type incidentJSON struct {
	IncidentID     string           `json:"incident_id"`
	TenantID       string           `json:"tenant_id"`
	Title          string           `json:"title"`
	Description    string           `json:"description"`
	Severity       string           `json:"severity"`
	State          string           `json:"state"`
	Owner          string           `json:"owner"`
	Origin         string           `json:"origin"`
	IdempotencyKey *string          `json:"idempotency_key"`
	AcknowledgedAt *time.Time       `json:"acknowledged_at"`
	ResolvedAt     *time.Time       `json:"resolved_at"`
	ClosedAt       *time.Time       `json:"closed_at"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	CIs            []incidentCIJSON `json:"cis"`
}

const incidentColumns = `incident_id::text, tenant_id::text, title, description, severity, state,
	owner, origin, idempotency_key, acknowledged_at, resolved_at, closed_at, created_at, updated_at`

func scanIncident(row pgx.Row) (incidentJSON, error) {
	var incident incidentJSON
	err := row.Scan(&incident.IncidentID, &incident.TenantID, &incident.Title, &incident.Description,
		&incident.Severity, &incident.State, &incident.Owner, &incident.Origin, &incident.IdempotencyKey,
		&incident.AcknowledgedAt, &incident.ResolvedAt, &incident.ClosedAt, &incident.CreatedAt, &incident.UpdatedAt)
	incident.CIs = []incidentCIJSON{}
	return incident, err
}

type incidentCIInput struct {
	CIID   string `json:"ci_id"`
	Impact string `json:"impact"`
}

type incidentInput struct {
	TenantID       string            `json:"tenant_id"`
	Title          string            `json:"title"`
	Description    string            `json:"description"`
	Severity       string            `json:"severity"`
	Owner          string            `json:"owner"`
	CIs            []incidentCIInput `json:"cis"`
	IdempotencyKey string            `json:"idempotency_key"`
}

var itilSeverities = map[string]bool{"info": true, "minor": true, "major": true, "critical": true}

var incidentTransitions = map[string]map[string]bool{
	"new":          {"acknowledged": true, "in_progress": true},
	"acknowledged": {"in_progress": true, "resolved": true},
	"in_progress":  {"resolved": true},
	"resolved":     {"in_progress": true, "closed": true},
}

func itilRequestHash(v any) string {
	canonical, _ := json.Marshal(v)
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// normaliseIncidentCIs validates the CI references against the tenant and
// returns them in a deterministic order for hashing and storage.
func (a *httpAPI) normaliseIncidentCIs(ctx context.Context, q itilQuerier, tenantID string, cis []incidentCIInput) ([]incidentCIInput, error) {
	seen := map[string]bool{}
	out := make([]incidentCIInput, 0, len(cis))
	for _, ci := range cis {
		ci.CIID = strings.TrimSpace(ci.CIID)
		if !validInventoryUUID(ci.CIID) {
			return nil, fmt.Errorf("ci_id must be a UUID")
		}
		if ci.Impact == "" {
			ci.Impact = "affected"
		}
		if ci.Impact != "primary" && ci.Impact != "affected" {
			return nil, fmt.Errorf("impact must be primary or affected")
		}
		if seen[ci.CIID] {
			return nil, fmt.Errorf("configuration item %s listed twice", ci.CIID)
		}
		seen[ci.CIID] = true
		var owner string
		err := q.QueryRow(ctx, `SELECT tenant_id::text FROM configuration_items WHERE ci_id = $1::uuid`, ci.CIID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("configuration item %s not found", ci.CIID)
		}
		if err != nil {
			return nil, err
		}
		if owner != tenantID {
			return nil, fmt.Errorf("configuration item %s belongs to another tenant", ci.CIID)
		}
		out = append(out, ci)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CIID == out[j].CIID {
			return out[i].Impact < out[j].Impact
		}
		return out[i].CIID < out[j].CIID
	})
	return out, nil
}

func (a *httpAPI) writeIncident(w http.ResponseWriter, r *http.Request, id string, status int) {
	incident, err := a.incidentByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "incident not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read incident failed")
		return
	}
	writeJSON(w, status, incident)
}

func (a *httpAPI) incidentByID(ctx context.Context, id string) (incidentJSON, error) {
	incident, err := scanIncident(a.pool.QueryRow(ctx,
		`SELECT `+incidentColumns+` FROM incidents WHERE incident_id = $1::uuid`, id))
	if err != nil {
		return incident, err
	}
	rows, err := a.pool.Query(ctx,
		`SELECT ic.ci_id::text, c.name, c.ci_type, ic.impact
		 FROM incident_cis ic JOIN configuration_items c ON c.ci_id = ic.ci_id
		 WHERE ic.incident_id = $1::uuid ORDER BY ic.impact, c.name, ic.ci_id`, id)
	if err != nil {
		return incident, err
	}
	defer rows.Close()
	for rows.Next() {
		var ci incidentCIJSON
		if err := rows.Scan(&ci.CIID, &ci.Name, &ci.CIType, &ci.Impact); err != nil {
			return incident, err
		}
		incident.CIs = append(incident.CIs, ci)
	}
	return incident, rows.Err()
}

func (a *httpAPI) createIncident(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req incidentInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Severity = strings.TrimSpace(req.Severity)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if !validInventoryUUID(req.TenantID) || req.Title == "" || !itilSeverities[req.Severity] || req.IdempotencyKey == "" {
		writeErr(w, http.StatusBadRequest, "tenant_id, title, a valid severity and idempotency_key required")
		return
	}
	cis, err := a.normaliseIncidentCIs(r.Context(), a.pool, req.TenantID, req.CIs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := itilRequestHash(struct {
		Title, Description, Severity, Owner string
		CIs                                 []incidentCIInput
	}{req.Title, req.Description, req.Severity, req.Owner, cis})
	if replayID, replayHash, err := a.incidentIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey); err == nil {
		if replayHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeIncident(w, r, replayID, http.StatusOK)
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read incident replay failed")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create incident failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var incident incidentJSON
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO incidents (tenant_id, title, description, severity, owner, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7) RETURNING `+incidentColumns,
		req.TenantID, req.Title, req.Description, req.Severity, req.Owner, req.IdempotencyKey, requestHash).
		Scan(&incident.IncidentID, &incident.TenantID, &incident.Title, &incident.Description,
			&incident.Severity, &incident.State, &incident.Owner, &incident.Origin, &incident.IdempotencyKey,
			&incident.AcknowledgedAt, &incident.ResolvedAt, &incident.ClosedAt, &incident.CreatedAt, &incident.UpdatedAt); isOrderUniqueViolation(err) {
		// A concurrent create won the idempotency race; replay or conflict.
		_ = tx.Rollback(r.Context())
		replayID, replayHash, findErr := a.incidentIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey)
		if findErr != nil {
			writeErr(w, http.StatusInternalServerError, "read incident replay failed")
			return
		}
		if replayHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeIncident(w, r, replayID, http.StatusOK)
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "create incident failed")
		return
	}
	for _, ci := range cis {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO incident_cis (incident_id, ci_id, impact) VALUES ($1::uuid, $2::uuid, $3)`,
			incident.IncidentID, ci.CIID, ci.Impact); err != nil {
			writeErr(w, http.StatusInternalServerError, "link incident configuration item failed")
			return
		}
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO incident_events (incident_id, to_state) VALUES ($1::uuid, 'new')`, incident.IncidentID); err != nil {
		writeErr(w, http.StatusInternalServerError, "record incident event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create incident failed")
		return
	}
	a.writeIncident(w, r, incident.IncidentID, http.StatusCreated)
}

func (a *httpAPI) incidentIdempotencyMatch(ctx context.Context, tenantID, key string) (string, string, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT incident_id::text, request_hash FROM incidents
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	return id, hash, err
}

func (a *httpAPI) listIncidents(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct {
		parameter, column string
		uuid              bool
	}{
		{"tenant_id", "tenant_id", true}, {"state", "state", false},
		{"severity", "severity", false}, {"owner", "owner", false},
	} {
		value := r.URL.Query().Get(filter.parameter)
		if value == "" {
			continue
		}
		if filter.uuid && !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, filter.parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args)))
	}
	if ciID := r.URL.Query().Get("ci_id"); ciID != "" {
		if !validInventoryUUID(ciID) {
			writeErr(w, http.StatusBadRequest, "ci_id must be a UUID")
			return
		}
		args = append(args, ciID)
		clauses = append(clauses, `EXISTS (SELECT 1 FROM incident_cis ic WHERE ic.incident_id = incidents.incident_id
			AND ic.ci_id = $`+strconv.Itoa(len(args))+`::uuid)`)
	}
	query := `SELECT incident_id::text FROM incidents`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at DESC, incident_id LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, queryLimit(r.URL.Query().Get("limit"), 200, 1000))
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list incidents failed")
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "list incidents failed")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []incidentJSON{}
	for _, id := range ids {
		incident, err := a.incidentByID(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read incident failed")
			return
		}
		out = append(out, incident)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getIncident(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeIncident(w, r, id, http.StatusOK)
}

func (a *httpAPI) patchIncident(w http.ResponseWriter, r *http.Request) {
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
		switch key {
		case "state", "owner", "title", "description", "severity", "cis":
		default:
			writeErr(w, http.StatusBadRequest, "only state, owner, title, description, severity and cis are mutable")
			return
		}
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "at least one mutable field required")
		return
	}
	var targetState, owner, title, description, severity string
	supplied := map[string]bool{}
	for key, target := range map[string]*string{
		"state": &targetState, "owner": &owner, "title": &title,
		"description": &description, "severity": &severity,
	} {
		raw, ok := body[key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(raw, target); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid "+key)
			return
		}
		supplied[key] = true
	}
	if supplied["title"] && strings.TrimSpace(title) == "" {
		writeErr(w, http.StatusBadRequest, "title cannot be empty")
		return
	}
	title = strings.TrimSpace(title)
	if supplied["severity"] && !itilSeverities[severity] {
		writeErr(w, http.StatusBadRequest, "invalid severity")
		return
	}
	var cis []incidentCIInput
	cisSupplied := false
	if raw, ok := body["cis"]; ok {
		cisSupplied = true
		if err := json.Unmarshal(raw, &cis); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid cis")
			return
		}
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update incident failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	incident, err := scanIncident(tx.QueryRow(r.Context(),
		`SELECT `+incidentColumns+` FROM incidents WHERE incident_id = $1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "incident not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update incident failed")
		return
	}
	if incident.State == "closed" {
		writeErr(w, http.StatusConflict, "closed incident is terminal")
		return
	}
	normalisedCIs := []incidentCIInput{}
	if cisSupplied {
		normalisedCIs, err = a.normaliseIncidentCIs(r.Context(), tx, incident.TenantID, cis)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if targetState == "" {
		targetState = incident.State
	}
	if targetState != incident.State && !incidentTransitions[incident.State][targetState] {
		writeErr(w, http.StatusConflict, "invalid incident lifecycle transition")
		return
	}
	now := time.Now()
	acknowledgedAt, resolvedAt, closedAt := incident.AcknowledgedAt, incident.ResolvedAt, incident.ClosedAt
	if (targetState == "acknowledged" || targetState == "in_progress") && acknowledgedAt == nil {
		acknowledgedAt = &now
	}
	if targetState == "resolved" {
		resolvedAt = &now
	}
	if incident.State == "resolved" && targetState == "in_progress" {
		resolvedAt = nil
	}
	if targetState == "closed" {
		closedAt = &now
	}
	if !supplied["owner"] {
		owner = incident.Owner
	}
	if !supplied["title"] {
		title = incident.Title
	}
	if !supplied["description"] {
		description = incident.Description
	}
	if !supplied["severity"] {
		severity = incident.Severity
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE incidents SET state = $2, owner = $3, title = $4, description = $5, severity = $6,
		 acknowledged_at = $7, resolved_at = $8, closed_at = $9, updated_at = now()
		 WHERE incident_id = $1::uuid`,
		id, targetState, owner, title, description, severity, acknowledgedAt, resolvedAt, closedAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "update incident failed")
		return
	}
	if targetState != incident.State || supplied["owner"] {
		var reason any
		if targetState == incident.State && supplied["owner"] {
			reason = "owner updated"
		}
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO incident_events (incident_id, from_state, to_state, reason)
			 VALUES ($1::uuid, $2, $3, $4)`, id, incident.State, targetState, reason); err != nil {
			writeErr(w, http.StatusInternalServerError, "record incident event failed")
			return
		}
	}
	if cisSupplied {
		if _, err := tx.Exec(r.Context(), `DELETE FROM incident_cis WHERE incident_id = $1::uuid`, id); err != nil {
			writeErr(w, http.StatusInternalServerError, "link incident configuration item failed")
			return
		}
		for _, ci := range normalisedCIs {
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO incident_cis (incident_id, ci_id, impact) VALUES ($1::uuid, $2::uuid, $3)`,
				id, ci.CIID, ci.Impact); err != nil {
				writeErr(w, http.StatusInternalServerError, "link incident configuration item failed")
				return
			}
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "update incident failed")
		return
	}
	a.writeIncident(w, r, id, http.StatusOK)
}

func (a *httpAPI) listIncidentEvents(w http.ResponseWriter, r *http.Request) {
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
		`SELECT EXISTS(SELECT 1 FROM incidents WHERE incident_id = $1::uuid)`, id).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "read incident failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "incident not found")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT incident_event_id, incident_id::text, from_state, to_state, reason, created_at
		 FROM incident_events WHERE incident_id = $1::uuid ORDER BY incident_event_id`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list incident events failed")
		return
	}
	defer rows.Close()
	out := []incidentEventJSON{}
	for rows.Next() {
		var event incidentEventJSON
		if err := rows.Scan(&event.IncidentEventID, &event.IncidentID, &event.FromState,
			&event.ToState, &event.Reason, &event.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list incident events failed")
			return
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list incident events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
