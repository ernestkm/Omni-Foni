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

type slaPolicyJSON struct {
	SLAPolicyID       string    `json:"sla_policy_id"`
	Name              string    `json:"name"`
	ResponseSeconds   int64     `json:"response_seconds"`
	ResolutionSeconds int64     `json:"resolution_seconds"`
	CreatedAt         time.Time `json:"created_at"`
}

type troubleTicketJSON struct {
	TroubleTicketID    string     `json:"trouble_ticket_id"`
	AlarmGroupID       string     `json:"alarm_group_id"`
	SLAPolicyID        string     `json:"sla_policy_id"`
	Title              string     `json:"title"`
	Description        string     `json:"description"`
	Owner              string     `json:"owner"`
	Severity           string     `json:"severity"`
	State              string     `json:"state"`
	ResponseDueAt      time.Time  `json:"response_due_at"`
	ResolutionDueAt    time.Time  `json:"resolution_due_at"`
	ResponseAt         *time.Time `json:"response_at"`
	ResolvedAt         *time.Time `json:"resolved_at"`
	ClosedAt           *time.Time `json:"closed_at"`
	SLAStatus          string     `json:"sla_status"`
	ResponseBreached   bool       `json:"response_breached"`
	ResolutionBreached bool       `json:"resolution_breached"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type troubleTicketEventJSON struct {
	TroubleTicketEventID int64     `json:"trouble_ticket_event_id"`
	TroubleTicketID      string    `json:"trouble_ticket_id"`
	FromState            *string   `json:"from_state"`
	ToState              string    `json:"to_state"`
	Reason               *string   `json:"reason"`
	CreatedAt            time.Time `json:"created_at"`
}

type troubleTicketInput struct {
	AlarmGroupID string `json:"alarm_group_id"`
	SLAPolicyID  string `json:"sla_policy_id"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	Owner        string `json:"owner"`
}

func (a *httpAPI) createSLAPolicy(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		Name              string `json:"name"`
		ResponseSeconds   int64  `json:"response_seconds"`
		ResolutionSeconds int64  `json:"resolution_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || req.ResponseSeconds <= 0 || req.ResolutionSeconds <= 0 {
		writeErr(w, http.StatusBadRequest, "name and positive response_seconds and resolution_seconds required")
		return
	}
	var policy slaPolicyJSON
	if err := a.pool.QueryRow(r.Context(),
		`INSERT INTO sla_policies (name, response_seconds, resolution_seconds) VALUES ($1, $2, $3)
		 RETURNING sla_policy_id::text, name, response_seconds, resolution_seconds, created_at`,
		req.Name, req.ResponseSeconds, req.ResolutionSeconds).
		Scan(&policy.SLAPolicyID, &policy.Name, &policy.ResponseSeconds, &policy.ResolutionSeconds, &policy.CreatedAt); isOrderUniqueViolation(err) {
		writeErr(w, http.StatusConflict, "SLA policy name already exists")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "create SLA policy failed")
		return
	}
	writeJSON(w, http.StatusCreated, policy)
}

func scanSLAPolicy(row pgx.Row) (slaPolicyJSON, error) {
	var policy slaPolicyJSON
	err := row.Scan(&policy.SLAPolicyID, &policy.Name, &policy.ResponseSeconds, &policy.ResolutionSeconds, &policy.CreatedAt)
	return policy, err
}

func (a *httpAPI) listSLAPolicies(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT sla_policy_id::text, name, response_seconds, resolution_seconds, created_at FROM sla_policies ORDER BY name`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list SLA policies failed")
		return
	}
	defer rows.Close()
	out := []slaPolicyJSON{}
	for rows.Next() {
		policy, err := scanSLAPolicy(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list SLA policies failed")
			return
		}
		out = append(out, policy)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list SLA policies failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getSLAPolicy(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	policy, err := scanSLAPolicy(a.pool.QueryRow(r.Context(),
		`SELECT sla_policy_id::text, name, response_seconds, resolution_seconds, created_at FROM sla_policies WHERE sla_policy_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "SLA policy not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read SLA policy failed")
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

const troubleTicketColumns = `trouble_ticket_id::text, alarm_group_id::text, sla_policy_id::text,
	title, description, owner, severity, state, response_due_at, resolution_due_at,
	response_at, resolved_at, closed_at, created_at, updated_at`

func scanTroubleTicket(row pgx.Row) (troubleTicketJSON, error) {
	var ticket troubleTicketJSON
	err := row.Scan(&ticket.TroubleTicketID, &ticket.AlarmGroupID, &ticket.SLAPolicyID,
		&ticket.Title, &ticket.Description, &ticket.Owner, &ticket.Severity, &ticket.State,
		&ticket.ResponseDueAt, &ticket.ResolutionDueAt, &ticket.ResponseAt, &ticket.ResolvedAt,
		&ticket.ClosedAt, &ticket.CreatedAt, &ticket.UpdatedAt)
	return ticket, err
}

func evaluateTicketSLA(ticket *troubleTicketJSON, now time.Time) {
	ticket.ResponseBreached = ticket.ResponseAt == nil && now.After(ticket.ResponseDueAt) ||
		ticket.ResponseAt != nil && ticket.ResponseAt.After(ticket.ResponseDueAt)
	ticket.ResolutionBreached = ticket.ResolvedAt == nil && now.After(ticket.ResolutionDueAt) ||
		ticket.ResolvedAt != nil && ticket.ResolvedAt.After(ticket.ResolutionDueAt)
	switch {
	case ticket.ResolutionBreached:
		ticket.SLAStatus = "resolution_breached"
	case ticket.ResponseBreached:
		ticket.SLAStatus = "response_breached"
	case ticket.State == "resolved" || ticket.State == "closed":
		ticket.SLAStatus = "met"
	default:
		ticket.SLAStatus = "on_track"
	}
}

func (a *httpAPI) troubleTicketByID(ctx context.Context, id string) (troubleTicketJSON, error) {
	ticket, err := scanTroubleTicket(a.pool.QueryRow(ctx,
		`SELECT `+troubleTicketColumns+` FROM trouble_tickets WHERE trouble_ticket_id = $1::uuid`, id))
	if err == nil {
		evaluateTicketSLA(&ticket, time.Now())
	}
	return ticket, err
}

func (a *httpAPI) writeTroubleTicket(w http.ResponseWriter, r *http.Request, id string, status int) {
	ticket, err := a.troubleTicketByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "trouble ticket not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read trouble ticket failed")
		return
	}
	writeJSON(w, status, ticket)
}

type ticketErrorWriter func(http.ResponseWriter, int, string)
type ticketResponseWriter func(http.ResponseWriter, *http.Request, string, int)

func (a *httpAPI) createTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req troubleTicketInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	a.createTicket(w, r, req, "", writeErr, a.writeTroubleTicket)
}

func (a *httpAPI) createTicket(w http.ResponseWriter, r *http.Request, req troubleTicketInput, idempotencyKey string, writeError ticketErrorWriter, writeTicket ticketResponseWriter) {
	writeErr := writeError
	req.Title = strings.TrimSpace(req.Title)
	if !validInventoryUUID(req.AlarmGroupID) || !validInventoryUUID(req.SLAPolicyID) || req.Title == "" {
		writeErr(w, http.StatusBadRequest, "alarm_group_id, sla_policy_id and title required")
		return
	}
	canonical, _ := json.Marshal(req)
	sum := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(sum[:])
	var existingID, existingHash string
	var existingKey *string
	err := a.pool.QueryRow(r.Context(),
		`SELECT trouble_ticket_id::text, request_hash, idempotency_key FROM trouble_tickets WHERE alarm_group_id = $1::uuid`,
		req.AlarmGroupID).Scan(&existingID, &existingHash, &existingKey)
	if err == nil {
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "alarm group already has a different ticket")
			return
		}
		if idempotencyKey != "" && existingKey != nil && *existingKey != idempotencyKey {
			writeErr(w, http.StatusConflict, "idempotency key already used for this alarm group")
			return
		}
		writeTicket(w, r, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read ticket replay failed")
		return
	}
	var severity string
	var responseSeconds, resolutionSeconds int64
	if err := a.pool.QueryRow(r.Context(),
		`SELECT g.highest_severity, p.response_seconds, p.resolution_seconds
		 FROM alarm_groups g, sla_policies p
		 WHERE g.alarm_group_id = $1::uuid AND p.sla_policy_id = $2::uuid`,
		req.AlarmGroupID, req.SLAPolicyID).Scan(&severity, &responseSeconds, &resolutionSeconds); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusBadRequest, "alarm group or SLA policy not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "read ticket references failed")
		return
	}
	now := time.Now()
	responseDue := now.Add(time.Duration(responseSeconds) * time.Second)
	resolutionDue := now.Add(time.Duration(resolutionSeconds) * time.Second)
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create trouble ticket failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var ticketID string
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO trouble_tickets (alarm_group_id, sla_policy_id, request_hash, idempotency_key, title, description,
		 owner, severity, response_due_at, resolution_due_at)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING trouble_ticket_id::text`,
		req.AlarmGroupID, req.SLAPolicyID, requestHash, nullableText(idempotencyKey), req.Title, req.Description, req.Owner,
		severity, responseDue, resolutionDue).Scan(&ticketID); isOrderUniqueViolation(err) {
		_ = tx.Rollback(context.Background())
		if err := a.pool.QueryRow(r.Context(),
			`SELECT trouble_ticket_id::text, request_hash, idempotency_key FROM trouble_tickets WHERE alarm_group_id = $1::uuid`,
			req.AlarmGroupID).Scan(&existingID, &existingHash, &existingKey); err != nil {
			writeErr(w, http.StatusInternalServerError, "read ticket replay failed")
			return
		}
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "alarm group already has a different ticket")
			return
		}
		if idempotencyKey != "" && existingKey != nil && *existingKey != idempotencyKey {
			writeErr(w, http.StatusConflict, "idempotency key already used for this alarm group")
			return
		}
		writeTicket(w, r, existingID, http.StatusOK)
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "create trouble ticket failed")
		return
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO trouble_ticket_events (trouble_ticket_id, to_state) VALUES ($1::uuid, 'new')`, ticketID); err != nil {
		writeErr(w, http.StatusInternalServerError, "record ticket event failed")
		return
	}
	if err := enqueueTMFTicketEvent(r.Context(), tx, ticketID,
		eventTypeForTicketEvent("", "new"), "new", ""); err != nil {
		writeErr(w, http.StatusInternalServerError, "record ticket event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create trouble ticket failed")
		return
	}
	writeTicket(w, r, ticketID, http.StatusCreated)
}

func (a *httpAPI) getTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if !validInventoryUUID(r.PathValue("id")) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTroubleTicket(w, r, r.PathValue("id"), http.StatusOK)
}

func (a *httpAPI) listTroubleTickets(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct {
		name, column string
		uuid         bool
	}{
		{"alarm_group_id", "alarm_group_id", true}, {"sla_policy_id", "sla_policy_id", true},
		{"state", "state", false}, {"owner", "owner", false},
	} {
		value := r.URL.Query().Get(filter.name)
		if value == "" {
			continue
		}
		if filter.uuid && !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, "invalid "+filter.name)
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT trouble_ticket_id::text FROM trouble_tickets`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, trouble_ticket_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list trouble tickets failed")
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "list trouble tickets failed")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	wantedStatus := r.URL.Query().Get("sla_status")
	out := []troubleTicketJSON{}
	for _, id := range ids {
		ticket, err := a.troubleTicketByID(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read trouble ticket failed")
			return
		}
		if wantedStatus == "" || ticket.SLAStatus == wantedStatus {
			out = append(out, ticket)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) patchTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	a.updateTroubleTicket(w, r, writeErr, a.writeTroubleTicket)
}

func (a *httpAPI) updateTroubleTicket(w http.ResponseWriter, r *http.Request, writeError ticketErrorWriter, writeTicket ticketResponseWriter) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	a.updateTroubleTicketBody(w, r, body, writeError, writeTicket)
}

func (a *httpAPI) updateTroubleTicketBody(w http.ResponseWriter, r *http.Request, body map[string]json.RawMessage, writeError ticketErrorWriter, writeTicket ticketResponseWriter) {
	writeErr := writeError
	ticketID := r.PathValue("id")
	if !validInventoryUUID(ticketID) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	for key := range body {
		if key != "state" && key != "owner" {
			writeErr(w, http.StatusBadRequest, "only state and owner are mutable")
			return
		}
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "state or owner required")
		return
	}
	targetState := ""
	if raw, ok := body["state"]; ok {
		if err := json.Unmarshal(raw, &targetState); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid state")
			return
		}
	}
	owner := ""
	ownerSupplied := false
	if raw, ok := body["owner"]; ok {
		if err := json.Unmarshal(raw, &owner); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid owner")
			return
		}
		ownerSupplied = true
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update trouble ticket failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	ticket, err := scanTroubleTicket(tx.QueryRow(r.Context(),
		`SELECT `+troubleTicketColumns+` FROM trouble_tickets WHERE trouble_ticket_id = $1::uuid FOR UPDATE`, ticketID))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "trouble ticket not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update trouble ticket failed")
		return
	}
	if ticket.State == "closed" {
		writeErr(w, http.StatusConflict, "closed ticket is terminal")
		return
	}
	if targetState == "" {
		targetState = ticket.State
	}
	transitions := map[string]map[string]bool{
		"new":          {"acknowledged": true, "in_progress": true},
		"acknowledged": {"in_progress": true},
		"in_progress":  {"resolved": true},
		"resolved":     {"in_progress": true, "closed": true},
	}
	if targetState != ticket.State && !transitions[ticket.State][targetState] {
		writeErr(w, http.StatusConflict, "invalid ticket lifecycle transition")
		return
	}
	now := time.Now()
	if (targetState == "acknowledged" || targetState == "in_progress") && ticket.ResponseAt == nil {
		ticket.ResponseAt = &now
	}
	if targetState == "resolved" {
		ticket.ResolvedAt = &now
	}
	if ticket.State == "resolved" && targetState == "in_progress" {
		ticket.ResolvedAt = nil
	}
	if targetState == "closed" {
		ticket.ClosedAt = &now
	}
	if !ownerSupplied {
		owner = ticket.Owner
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE trouble_tickets SET state = $2, owner = $3, response_at = $4,
		 resolved_at = $5, closed_at = $6, updated_at = now() WHERE trouble_ticket_id = $1::uuid`,
		ticketID, targetState, owner, ticket.ResponseAt, ticket.ResolvedAt, ticket.ClosedAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "update trouble ticket failed")
		return
	}
	if targetState != ticket.State || ownerSupplied {
		var reason any
		if targetState == ticket.State && ownerSupplied {
			reason = "owner updated"
		}
		if _, err := tx.Exec(r.Context(),
			`INSERT INTO trouble_ticket_events (trouble_ticket_id, from_state, to_state, reason)
			 VALUES ($1::uuid, $2, $3, $4)`, ticketID, ticket.State, targetState, reason); err != nil {
			writeErr(w, http.StatusInternalServerError, "record ticket event failed")
			return
		}
		reasonText := ""
		if reason != nil {
			reasonText = reason.(string)
		}
		if err := enqueueTMFTicketEvent(r.Context(), tx, ticketID,
			eventTypeForTicketEvent(ticket.State, targetState), targetState, reasonText); err != nil {
			writeErr(w, http.StatusInternalServerError, "record ticket event failed")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "update trouble ticket failed")
		return
	}
	writeTicket(w, r, ticketID, http.StatusOK)
}

func (a *httpAPI) listTroubleTicketEvents(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	ticketID := r.PathValue("id")
	if !validInventoryUUID(ticketID) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var exists bool
	if err := a.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM trouble_tickets WHERE trouble_ticket_id = $1::uuid)`, ticketID).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "read trouble ticket failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "trouble ticket not found")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT trouble_ticket_event_id, trouble_ticket_id::text, from_state, to_state, reason, created_at
		 FROM trouble_ticket_events WHERE trouble_ticket_id = $1::uuid ORDER BY trouble_ticket_event_id`, ticketID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list ticket events failed")
		return
	}
	defer rows.Close()
	out := []troubleTicketEventJSON{}
	for rows.Next() {
		var event troubleTicketEventJSON
		if err := rows.Scan(&event.TroubleTicketEventID, &event.TroubleTicketID, &event.FromState,
			&event.ToState, &event.Reason, &event.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list ticket events failed")
			return
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list ticket events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
