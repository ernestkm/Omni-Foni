package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type problemIncidentJSON struct {
	IncidentID string `json:"incident_id"`
	Title      string `json:"title"`
	State      string `json:"state"`
	Severity   string `json:"severity"`
}

type problemEventJSON struct {
	ProblemEventID int64     `json:"problem_event_id"`
	ProblemID      string    `json:"problem_id"`
	FromState      *string   `json:"from_state"`
	ToState        string    `json:"to_state"`
	Reason         *string   `json:"reason"`
	CreatedAt      time.Time `json:"created_at"`
}

type problemJSON struct {
	ProblemID      string                `json:"problem_id"`
	TenantID       string                `json:"tenant_id"`
	Title          string                `json:"title"`
	Description    string                `json:"description"`
	Severity       string                `json:"severity"`
	State          string                `json:"state"`
	Owner          string                `json:"owner"`
	RootCause      string                `json:"root_cause"`
	Workaround     string                `json:"workaround"`
	IdempotencyKey *string               `json:"idempotency_key"`
	ResolvedAt     *time.Time            `json:"resolved_at"`
	ClosedAt       *time.Time            `json:"closed_at"`
	CreatedAt      time.Time             `json:"created_at"`
	UpdatedAt      time.Time             `json:"updated_at"`
	Incidents      []problemIncidentJSON `json:"incidents"`
}

const problemColumns = `problem_id::text, tenant_id::text, title, description, severity, state,
	owner, root_cause, workaround, idempotency_key, resolved_at, closed_at, created_at, updated_at`

func scanProblem(row pgx.Row) (problemJSON, error) {
	var problem problemJSON
	err := row.Scan(&problem.ProblemID, &problem.TenantID, &problem.Title, &problem.Description,
		&problem.Severity, &problem.State, &problem.Owner, &problem.RootCause, &problem.Workaround,
		&problem.IdempotencyKey, &problem.ResolvedAt, &problem.ClosedAt, &problem.CreatedAt, &problem.UpdatedAt)
	problem.Incidents = []problemIncidentJSON{}
	return problem, err
}

type problemInput struct {
	TenantID       string   `json:"tenant_id"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	Severity       string   `json:"severity"`
	Owner          string   `json:"owner"`
	RootCause      string   `json:"root_cause"`
	Workaround     string   `json:"workaround"`
	IncidentIDs    []string `json:"incident_ids"`
	IdempotencyKey string   `json:"idempotency_key"`
}

var problemTransitions = map[string]map[string]bool{
	"new":           {"investigating": true},
	"investigating": {"known_error": true, "resolved": true},
	"known_error":   {"investigating": true, "resolved": true},
	"resolved":      {"investigating": true, "closed": true},
}

func (a *httpAPI) normaliseProblemIncidents(ctx context.Context, q itilQuerier, tenantID string, ids []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !validInventoryUUID(id) {
			return nil, fmt.Errorf("incident_ids must be UUIDs")
		}
		if seen[id] {
			return nil, fmt.Errorf("incident %s listed twice", id)
		}
		seen[id] = true
		var owner string
		err := q.QueryRow(ctx, `SELECT tenant_id::text FROM incidents WHERE incident_id = $1::uuid`, id).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("incident %s not found", id)
		}
		if err != nil {
			return nil, err
		}
		if owner != tenantID {
			return nil, fmt.Errorf("incident %s belongs to another tenant", id)
		}
		out = append(out, id)
	}
	sortStrings(out)
	return out, nil
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func (a *httpAPI) writeProblem(w http.ResponseWriter, r *http.Request, id string, status int) {
	problem, err := a.problemByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "problem not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read problem failed")
		return
	}
	writeJSON(w, status, problem)
}

func (a *httpAPI) problemByID(ctx context.Context, id string) (problemJSON, error) {
	problem, err := scanProblem(a.pool.QueryRow(ctx,
		`SELECT `+problemColumns+` FROM problems WHERE problem_id = $1::uuid`, id))
	if err != nil {
		return problem, err
	}
	rows, err := a.pool.Query(ctx,
		`SELECT i.incident_id::text, i.title, i.state, i.severity
		 FROM problem_incidents pi JOIN incidents i ON i.incident_id = pi.incident_id
		 WHERE pi.problem_id = $1::uuid ORDER BY i.created_at, i.incident_id`, id)
	if err != nil {
		return problem, err
	}
	defer rows.Close()
	for rows.Next() {
		var incident problemIncidentJSON
		if err := rows.Scan(&incident.IncidentID, &incident.Title, &incident.State, &incident.Severity); err != nil {
			return problem, err
		}
		problem.Incidents = append(problem.Incidents, incident)
	}
	return problem, rows.Err()
}

func (a *httpAPI) createProblem(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req problemInput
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
	incidentIDs, err := a.normaliseProblemIncidents(r.Context(), a.pool, req.TenantID, req.IncidentIDs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	requestHash := itilRequestHash(struct {
		Title, Description, Severity, Owner, RootCause, Workaround string
		IncidentIDs                                                []string
	}{req.Title, req.Description, req.Severity, req.Owner, req.RootCause, req.Workaround, incidentIDs})
	if replayID, replayHash, err := a.problemIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey); err == nil {
		if replayHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeProblem(w, r, replayID, http.StatusOK)
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read problem replay failed")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create problem failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var problemID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO problems (tenant_id, title, description, severity, owner, root_cause, workaround, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING problem_id::text`,
		req.TenantID, req.Title, req.Description, req.Severity, req.Owner, req.RootCause, req.Workaround,
		req.IdempotencyKey, requestHash).Scan(&problemID); isOrderUniqueViolation(err) {
		_ = tx.Rollback(r.Context())
		replayID, replayHash, findErr := a.problemIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey)
		if findErr != nil {
			writeErr(w, http.StatusInternalServerError, "read problem replay failed")
			return
		}
		if replayHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeProblem(w, r, replayID, http.StatusOK)
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "create problem failed")
		return
	}
	for _, incidentID := range incidentIDs {
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO problem_incidents (problem_id, incident_id) VALUES ($1::uuid, $2::uuid)`,
			problemID, incidentID); err != nil {
			writeErr(w, http.StatusInternalServerError, "link problem incident failed")
			return
		}
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO problem_events (problem_id, to_state) VALUES ($1::uuid, 'new')`, problemID); err != nil {
		writeErr(w, http.StatusInternalServerError, "record problem event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create problem failed")
		return
	}
	a.writeProblem(w, r, problemID, http.StatusCreated)
}

func (a *httpAPI) problemIdempotencyMatch(ctx context.Context, tenantID, key string) (string, string, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT problem_id::text, request_hash FROM problems
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	return id, hash, err
}

func (a *httpAPI) listProblems(w http.ResponseWriter, r *http.Request) {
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
	if incidentID := r.URL.Query().Get("incident_id"); incidentID != "" {
		if !validInventoryUUID(incidentID) {
			writeErr(w, http.StatusBadRequest, "incident_id must be a UUID")
			return
		}
		args = append(args, incidentID)
		clauses = append(clauses, `EXISTS (SELECT 1 FROM problem_incidents pi WHERE pi.problem_id = problems.problem_id
			AND pi.incident_id = $`+strconv.Itoa(len(args))+`::uuid)`)
	}
	query := `SELECT problem_id::text FROM problems`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at DESC, problem_id LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, queryLimit(r.URL.Query().Get("limit"), 200, 1000))
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list problems failed")
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "list problems failed")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []problemJSON{}
	for _, id := range ids {
		problem, err := a.problemByID(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read problem failed")
			return
		}
		out = append(out, problem)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getProblem(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeProblem(w, r, id, http.StatusOK)
}

func (a *httpAPI) patchProblem(w http.ResponseWriter, r *http.Request) {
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
		case "state", "owner", "root_cause", "workaround":
		default:
			writeErr(w, http.StatusBadRequest, "only state, owner, root_cause and workaround are mutable")
			return
		}
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "at least one mutable field required")
		return
	}
	values := map[string]string{}
	supplied := map[string]bool{}
	for key := range body {
		var value string
		if err := json.Unmarshal(body[key], &value); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid "+key)
			return
		}
		values[key] = value
		supplied[key] = true
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update problem failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	problem, err := scanProblem(tx.QueryRow(r.Context(),
		`SELECT `+problemColumns+` FROM problems WHERE problem_id = $1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "problem not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update problem failed")
		return
	}
	if problem.State == "closed" {
		writeErr(w, http.StatusConflict, "closed problem is terminal")
		return
	}
	targetState := values["state"]
	if !supplied["state"] {
		targetState = problem.State
	}
	if targetState != problem.State && !problemTransitions[problem.State][targetState] {
		writeErr(w, http.StatusConflict, "invalid problem lifecycle transition")
		return
	}
	now := time.Now()
	resolvedAt, closedAt := problem.ResolvedAt, problem.ClosedAt
	if targetState == "resolved" {
		resolvedAt = &now
	}
	if problem.State == "resolved" && targetState == "investigating" {
		resolvedAt = nil
	}
	if targetState == "closed" {
		closedAt = &now
	}
	owner := problem.Owner
	if supplied["owner"] {
		owner = values["owner"]
	}
	rootCause, workaround := problem.RootCause, problem.Workaround
	if supplied["root_cause"] {
		rootCause = values["root_cause"]
	}
	if supplied["workaround"] {
		workaround = values["workaround"]
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE problems SET state = $2, owner = $3, root_cause = $4, workaround = $5,
		 resolved_at = $6, closed_at = $7, updated_at = now() WHERE problem_id = $1::uuid`,
		id, targetState, owner, rootCause, workaround, resolvedAt, closedAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "update problem failed")
		return
	}
	if targetState != problem.State || supplied["owner"] {
		var reason any
		if targetState == problem.State && supplied["owner"] {
			reason = "owner updated"
		}
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO problem_events (problem_id, from_state, to_state, reason)
			 VALUES ($1::uuid, $2, $3, $4)`, id, problem.State, targetState, reason); err != nil {
			writeErr(w, http.StatusInternalServerError, "record problem event failed")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "update problem failed")
		return
	}
	a.writeProblem(w, r, id, http.StatusOK)
}

func (a *httpAPI) listProblemEvents(w http.ResponseWriter, r *http.Request) {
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
		`SELECT EXISTS(SELECT 1 FROM problems WHERE problem_id = $1::uuid)`, id).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "read problem failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "problem not found")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT problem_event_id, problem_id::text, from_state, to_state, reason, created_at
		 FROM problem_events WHERE problem_id = $1::uuid ORDER BY problem_event_id`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list problem events failed")
		return
	}
	defer rows.Close()
	out := []problemEventJSON{}
	for rows.Next() {
		var event problemEventJSON
		if err := rows.Scan(&event.ProblemEventID, &event.ProblemID, &event.FromState,
			&event.ToState, &event.Reason, &event.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list problem events failed")
			return
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list problem events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
