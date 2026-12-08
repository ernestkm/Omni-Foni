package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	tmfTroubleTicketBase = "/tmf-api/troubleTicket/v5/troubleTicket"
	tmfEventBase         = "/tmf-api/event/v4/event"
)

var tmfTroubleTicketStatusToState = map[string]string{
	"new":          "new",
	"acknowledged": "acknowledged",
	"inProgress":   "in_progress",
	"resolved":     "resolved",
	"closed":       "closed",
}

func tmfTroubleTicketStatus(state string) string {
	if state == "in_progress" {
		return "inProgress"
	}
	return state
}

type tmfTroubleTicketEntityCreate struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type tmfTroubleTicketPartyCreate struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type tmfTroubleTicketCreate struct {
	Name          string                         `json:"name"`
	Description   string                         `json:"description"`
	Status        string                         `json:"status"`
	RelatedEntity []tmfTroubleTicketEntityCreate `json:"relatedEntity"`
	RelatedParty  []tmfTroubleTicketPartyCreate  `json:"relatedParty"`
}

type tmfTroubleTicketEntity struct {
	ID           string `json:"id"`
	Role         string `json:"role"`
	Type         string `json:"@type"`
	ReferredType string `json:"@referredType"`
}

type tmfTroubleTicket struct {
	ID                     string                   `json:"id"`
	Href                   string                   `json:"href"`
	Name                   string                   `json:"name"`
	Description            string                   `json:"description"`
	Severity               string                   `json:"severity"`
	Status                 string                   `json:"status"`
	RelatedEntity          []tmfTroubleTicketEntity `json:"relatedEntity"`
	RelatedParty           []tmfRelatedParty        `json:"relatedParty"`
	ResponseDueDate        time.Time                `json:"responseDueDate"`
	ExpectedResolutionDate time.Time                `json:"expectedResolutionDate"`
	ResponseDate           *time.Time               `json:"responseDate,omitempty"`
	ResolutionDate         *time.Time               `json:"resolutionDate,omitempty"`
	CloseDate              *time.Time               `json:"closeDate,omitempty"`
	SLAStatus              string                   `json:"slaStatus"`
	ResponseBreached       bool                     `json:"responseBreached"`
	ResolutionBreached     bool                     `json:"resolutionBreached"`
	CreationDate           time.Time                `json:"creationDate"`
	LastUpdate             time.Time                `json:"lastUpdate"`
	Type                   string                   `json:"@type"`
}

func tmfTroubleTicketResponse(ticket troubleTicketJSON, tenantID string) tmfTroubleTicket {
	parties := []tmfRelatedParty{{ID: tenantID, Role: "tenant", Type: "RelatedParty"}}
	if ticket.Owner != "" {
		parties = append(parties, tmfRelatedParty{ID: ticket.Owner, Role: "owner", Type: "RelatedParty"})
	}
	return tmfTroubleTicket{
		ID: ticket.TroubleTicketID, Href: tmfTroubleTicketBase + "/" + ticket.TroubleTicketID,
		Name: ticket.Title, Description: ticket.Description,
		Severity: ticket.Severity, Status: tmfTroubleTicketStatus(ticket.State),
		RelatedEntity: []tmfTroubleTicketEntity{
			{ID: ticket.AlarmGroupID, Role: "alarmGroup", Type: "RelatedEntity", ReferredType: "AlarmGroup"},
			{ID: ticket.SLAPolicyID, Role: "slaPolicy", Type: "RelatedEntity", ReferredType: "SLAPolicy"},
		},
		RelatedParty:    parties,
		ResponseDueDate: ticket.ResponseDueAt, ExpectedResolutionDate: ticket.ResolutionDueAt,
		ResponseDate: ticket.ResponseAt, ResolutionDate: ticket.ResolvedAt, CloseDate: ticket.ClosedAt,
		SLAStatus: ticket.SLAStatus, ResponseBreached: ticket.ResponseBreached,
		ResolutionBreached: ticket.ResolutionBreached,
		CreationDate:       ticket.CreatedAt, LastUpdate: ticket.UpdatedAt, Type: "TroubleTicket",
	}
}

func (a *httpAPI) tmfTroubleTicketByID(ctx context.Context, id string) (tmfTroubleTicket, error) {
	ticket, err := a.troubleTicketByID(ctx, id)
	if err != nil {
		return tmfTroubleTicket{}, err
	}
	var tenantID string
	if err := a.pool.QueryRow(ctx,
		`SELECT tenant_id::text FROM alarm_groups WHERE alarm_group_id = $1::uuid`,
		ticket.AlarmGroupID).Scan(&tenantID); err != nil {
		return tmfTroubleTicket{}, err
	}
	return tmfTroubleTicketResponse(ticket, tenantID), nil
}

func (a *httpAPI) writeTMFTroubleTicket(w http.ResponseWriter, r *http.Request, id string, status int) {
	ticket, err := a.tmfTroubleTicketByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "trouble ticket not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read trouble ticket failed")
		return
	}
	writeJSON(w, status, ticket)
}

func (a *httpAPI) CreateTMFTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfTroubleTicketCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeTMFError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.Status != "" && req.Status != "new" {
		writeTMFError(w, http.StatusBadRequest, "status must be new on create")
		return
	}
	legacy := troubleTicketInput{Title: req.Name, Description: req.Description}
	seenAlarmGroup, seenSLAPolicy := false, false
	for _, entity := range req.RelatedEntity {
		id := strings.TrimSpace(entity.ID)
		if !validInventoryUUID(id) {
			writeTMFError(w, http.StatusBadRequest, "relatedEntity ids must be UUIDs")
			return
		}
		switch entity.Role {
		case "alarmGroup":
			if seenAlarmGroup {
				writeTMFError(w, http.StatusBadRequest, "relatedEntity has more than one alarmGroup role")
				return
			}
			legacy.AlarmGroupID = id
			seenAlarmGroup = true
		case "slaPolicy":
			if seenSLAPolicy {
				writeTMFError(w, http.StatusBadRequest, "relatedEntity has more than one slaPolicy role")
				return
			}
			legacy.SLAPolicyID = id
			seenSLAPolicy = true
		default:
			writeTMFError(w, http.StatusBadRequest, "relatedEntity role must be alarmGroup or slaPolicy")
			return
		}
	}
	if !seenAlarmGroup || !seenSLAPolicy {
		writeTMFError(w, http.StatusBadRequest, "relatedEntity must include alarmGroup and slaPolicy roles")
		return
	}
	seenOwner := false
	for _, party := range req.RelatedParty {
		if party.Role != "owner" || seenOwner {
			writeTMFError(w, http.StatusBadRequest, "relatedParty may contain only one owner role")
			return
		}
		legacy.Owner = strings.TrimSpace(party.ID)
		if legacy.Owner == "" {
			writeTMFError(w, http.StatusBadRequest, "relatedParty owner id must not be empty")
			return
		}
		seenOwner = true
	}
	a.createTicket(w, r, legacy, key, writeTMFError, a.writeTMFTroubleTicket)
}

func (a *httpAPI) ListTMFTroubleTickets(w http.ResponseWriter, r *http.Request) {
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
		mapped, ok := tmfTroubleTicketStatusToState[status]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid status")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "t.state = $"+strconv.Itoa(len(args)))
	}
	if severity := r.URL.Query().Get("severity"); severity != "" {
		if severityRank[severity] == 0 {
			writeTMFError(w, http.StatusBadRequest, "invalid severity")
			return
		}
		args = append(args, severity)
		clauses = append(clauses, "t.severity = $"+strconv.Itoa(len(args)))
	}
	if owner := strings.TrimSpace(r.URL.Query().Get("ownerId")); owner != "" {
		args = append(args, owner)
		clauses = append(clauses, "t.owner = $"+strconv.Itoa(len(args)))
	}
	for _, filter := range []struct{ parameter, column string }{
		{"tenantId", "g.tenant_id"}, {"alarmGroupId", "t.alarm_group_id"}, {"slaPolicyId", "t.sla_policy_id"},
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
	query := `SELECT t.trouble_ticket_id::text, count(*) OVER()
		 FROM trouble_tickets t JOIN alarm_groups g ON g.alarm_group_id = t.alarm_group_id`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY t.created_at, t.trouble_ticket_id OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list trouble tickets failed")
		return
	}
	ids := []string{}
	total := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &total); err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list trouble tickets failed")
			return
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list trouble tickets failed")
		return
	}
	rows.Close()

	tickets := make([]tmfTroubleTicket, 0, len(ids))
	for _, id := range ids {
		ticket, err := a.tmfTroubleTicketByID(r.Context(), id)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read trouble ticket failed")
			return
		}
		tickets = append(tickets, ticket)
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, tickets)
}

func (a *httpAPI) GetTMFTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFTroubleTicket(w, r, id, http.StatusOK)
}

func (a *httpAPI) PatchTMFTroubleTicket(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	var input map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(input) == 0 {
		writeTMFError(w, http.StatusBadRequest, "status or relatedParty required")
		return
	}
	body := map[string]json.RawMessage{}
	for key, raw := range input {
		switch key {
		case "status":
			var status string
			if err := json.Unmarshal(raw, &status); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid status")
				return
			}
			state, ok := tmfTroubleTicketStatusToState[status]
			if !ok {
				writeTMFError(w, http.StatusBadRequest, "invalid status")
				return
			}
			encoded, _ := json.Marshal(state)
			body["state"] = encoded
		case "relatedParty":
			if string(raw) == "null" {
				writeTMFError(w, http.StatusBadRequest, "relatedParty must be an array")
				return
			}
			var parties []tmfTroubleTicketPartyCreate
			if err := json.Unmarshal(raw, &parties); err != nil {
				writeTMFError(w, http.StatusBadRequest, "invalid relatedParty")
				return
			}
			if len(parties) > 1 || len(parties) == 1 && parties[0].Role != "owner" {
				writeTMFError(w, http.StatusBadRequest, "relatedParty may contain only one owner role")
				return
			}
			owner := ""
			if len(parties) == 1 {
				owner = strings.TrimSpace(parties[0].ID)
				if owner == "" {
					writeTMFError(w, http.StatusBadRequest, "relatedParty owner id must not be empty")
					return
				}
			}
			encoded, _ := json.Marshal(owner)
			body["owner"] = encoded
		default:
			writeTMFError(w, http.StatusBadRequest, "only status and relatedParty are mutable")
			return
		}
	}
	a.updateTroubleTicketBody(w, r, body, writeTMFError, a.writeTMFTroubleTicket)
}

type tmfTroubleTicketEventDetail struct {
	TroubleTicket tmfInventoryRef `json:"troubleTicket"`
	FromStatus    string          `json:"fromStatus,omitempty"`
	ToStatus      string          `json:"toStatus"`
	Reason        string          `json:"reason,omitempty"`
}

type tmfTroubleTicketEvent struct {
	ID          string                      `json:"id"`
	Href        string                      `json:"href"`
	EventTime   time.Time                   `json:"eventTime"`
	EventType   string                      `json:"eventType"`
	Title       string                      `json:"title"`
	Description string                      `json:"description,omitempty"`
	Event       tmfTroubleTicketEventDetail `json:"event"`
	Type        string                      `json:"@type"`
}

func tmfTroubleTicketEventType(event troubleTicketEventJSON) string {
	if event.FromState == nil {
		return "TroubleTicketCreated"
	}
	if *event.FromState == event.ToState && event.Reason != nil && *event.Reason == "owner updated" {
		return "TroubleTicketOwnerUpdated"
	}
	return "TroubleTicketStateChanged"
}

func tmfTroubleTicketEventResponse(event troubleTicketEventJSON) tmfTroubleTicketEvent {
	id := strconv.FormatInt(event.TroubleTicketEventID, 10)
	eventType := tmfTroubleTicketEventType(event)
	title := map[string]string{
		"TroubleTicketCreated":      "Trouble ticket created",
		"TroubleTicketStateChanged": "Trouble ticket state changed",
		"TroubleTicketOwnerUpdated": "Trouble ticket owner updated",
	}[eventType]
	detail := tmfTroubleTicketEventDetail{
		TroubleTicket: tmfInventoryRef{
			ID: event.TroubleTicketID, Href: tmfTroubleTicketBase + "/" + event.TroubleTicketID,
			Type: "TroubleTicketRef",
		},
		ToStatus: tmfTroubleTicketStatus(event.ToState),
	}
	if event.FromState != nil {
		detail.FromStatus = tmfTroubleTicketStatus(*event.FromState)
	}
	description := ""
	if event.Reason != nil {
		detail.Reason = *event.Reason
		description = *event.Reason
	}
	return tmfTroubleTicketEvent{
		ID: id, Href: tmfEventBase + "/" + id, EventTime: event.CreatedAt,
		EventType: eventType, Title: title, Description: description,
		Event: detail, Type: "TroubleTicketEvent",
	}
}

func scanTroubleTicketEvent(row pgx.Row, extra ...any) (troubleTicketEventJSON, error) {
	var event troubleTicketEventJSON
	dest := []any{&event.TroubleTicketEventID, &event.TroubleTicketID, &event.FromState,
		&event.ToState, &event.Reason, &event.CreatedAt}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return event, err
}

const tmfEventTypeSQL = `CASE
	 WHEN from_state IS NULL THEN 'TroubleTicketCreated'
	 WHEN from_state = to_state AND reason = 'owner updated' THEN 'TroubleTicketOwnerUpdated'
	 ELSE 'TroubleTicketStateChanged' END`

func (a *httpAPI) ListTMFEvents(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if eventType := r.URL.Query().Get("eventType"); eventType != "" {
		switch eventType {
		case "TroubleTicketCreated", "TroubleTicketStateChanged", "TroubleTicketOwnerUpdated":
		default:
			writeTMFError(w, http.StatusBadRequest, "invalid eventType")
			return
		}
		args = append(args, eventType)
		clauses = append(clauses, tmfEventTypeSQL+" = $"+strconv.Itoa(len(args)))
	}
	if ticketID := strings.TrimSpace(r.URL.Query().Get("troubleTicketId")); ticketID != "" {
		if !validInventoryUUID(ticketID) {
			writeTMFError(w, http.StatusBadRequest, "troubleTicketId must be a UUID")
			return
		}
		args = append(args, ticketID)
		clauses = append(clauses, "trouble_ticket_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT trouble_ticket_event_id, trouble_ticket_id::text, from_state, to_state, reason,
		 created_at, count(*) OVER() FROM trouble_ticket_events`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, trouble_ticket_event_id OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list trouble ticket events failed")
		return
	}
	events := []tmfTroubleTicketEvent{}
	total := 0
	for rows.Next() {
		totalValue := 0
		event, err := scanTroubleTicketEvent(rows, &totalValue)
		if err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list trouble ticket events failed")
			return
		}
		total = totalValue
		events = append(events, tmfTroubleTicketEventResponse(event))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list trouble ticket events failed")
		return
	}
	rows.Close()
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, events)
}

func (a *httpAPI) GetTMFEvent(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	event, err := scanTroubleTicketEvent(a.pool.QueryRow(r.Context(),
		`SELECT trouble_ticket_event_id, trouble_ticket_id::text, from_state, to_state, reason, created_at
		 FROM trouble_ticket_events WHERE trouble_ticket_event_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "trouble ticket event not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read trouble ticket event failed")
		return
	}
	writeJSON(w, http.StatusOK, tmfTroubleTicketEventResponse(event))
}
