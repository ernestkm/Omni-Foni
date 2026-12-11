package main

import (
	"net/http"
	"time"
)

// FTTx assurance view: the alarms raised on the access line's service (or the
// resources supporting it), the alarm groups they belong to and the trouble
// tickets opened from those groups, with the worst SLA state.

type fttxAssuranceJSON struct {
	Access             fttxAccessJSON      `json:"access"`
	Alarms             []alarmJSON          `json:"alarms"`
	AlarmGroupIDs      []string            `json:"alarm_group_ids"`
	Tickets            []troubleTicketJSON `json:"tickets"`
	SLAStatus          string              `json:"sla_status"`
	ResponseBreached   bool                `json:"response_breached"`
	ResolutionBreached bool                `json:"resolution_breached"`
}

var slaRank = map[string]int{
	"met": 0, "on_track": 1, "response_breached": 2, "resolution_breached": 3,
}

func (a *httpAPI) getFTTXAssurance(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	access, found := a.fttxByID(w, r, id)
	if !found {
		return
	}
	out := fttxAssuranceJSON{
		Access: access, Alarms: []alarmJSON{}, AlarmGroupIDs: []string{},
		Tickets: []troubleTicketJSON{}, SLAStatus: "none",
	}
	if access.ServiceID == nil || *access.ServiceID == "" {
		writeJSON(w, http.StatusOK, out)
		return
	}
	serviceID := *access.ServiceID

	rows, err := a.pool.Query(r.Context(),
		`SELECT `+alarmColumns+`
		 FROM alarms a JOIN alarm_groups g ON g.alarm_group_id = a.alarm_group_id
		 WHERE a.service_id = $1::uuid
		    OR a.resource_id IN (SELECT resource_id FROM service_resources WHERE service_id = $1::uuid)
		 ORDER BY a.raised_at, a.alarm_id`, serviceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read fttx alarms failed")
		return
	}
	groups := map[string]bool{}
	for rows.Next() {
		alarm, err := scanAlarm(rows)
		if err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "read fttx alarms failed")
			return
		}
		out.Alarms = append(out.Alarms, alarm)
		groups[alarm.AlarmGroupID] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "read fttx alarms failed")
		return
	}

	ticketRows, err := a.pool.Query(r.Context(),
		`SELECT `+troubleTicketColumns+`
		 FROM trouble_tickets
		 WHERE alarm_group_id IN (
		     SELECT DISTINCT a.alarm_group_id FROM alarms a
		     WHERE a.service_id = $1::uuid
		        OR a.resource_id IN (SELECT resource_id FROM service_resources WHERE service_id = $1::uuid))
		 ORDER BY created_at DESC`, serviceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read fttx tickets failed")
		return
	}
	defer ticketRows.Close()
	now := time.Now()
	for ticketRows.Next() {
		ticket, err := scanTroubleTicket(ticketRows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read fttx tickets failed")
			return
		}
		evaluateTicketSLA(&ticket, now)
		out.Tickets = append(out.Tickets, ticket)
		out.ResponseBreached = out.ResponseBreached || ticket.ResponseBreached
		out.ResolutionBreached = out.ResolutionBreached || ticket.ResolutionBreached
		if slaRank[ticket.SLAStatus] >= slaRank[out.SLAStatus] {
			out.SLAStatus = ticket.SLAStatus
		}
	}
	if err := ticketRows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "read fttx tickets failed")
		return
	}
	for group := range groups {
		out.AlarmGroupIDs = append(out.AlarmGroupIDs, group)
	}
	writeJSON(w, http.StatusOK, out)
}
