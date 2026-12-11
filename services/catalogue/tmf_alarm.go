package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const tmfAlarmBase = "/tmf-api/alarmManagement/v4/alarm"

// TMF642 perceived severities map onto the stored assurance severities. The
// platform has no "indeterminate"; info is exposed as warning.
var tmfSeverity = map[string]string{
	"critical": "critical", "major": "major", "minor": "minor", "info": "warning",
}

var tmfSeverityToState = map[string]string{
	"critical": "critical", "major": "major", "minor": "minor", "warning": "info",
}

var tmfAlarmStates = map[string]bool{"raised": true, "cleared": true}

type tmfAlarmObject struct {
	ID   string `json:"id"`
	Type string `json:"@type"`
}

type tmfAlarm struct {
	ID                string            `json:"id"`
	Href              string            `json:"href"`
	AlarmType         string            `json:"alarmType"`
	PerceivedSeverity string            `json:"perceivedSeverity"`
	ProbableCause     string            `json:"probableCause"`
	AlarmDetails      string            `json:"alarmDetails"`
	AlarmRaisedTime   time.Time         `json:"alarmRaisedTime"`
	AlarmClearedTime  *time.Time        `json:"alarmClearedTime,omitempty"`
	AlarmState        string            `json:"alarmState"`
	AlarmedObject     tmfAlarmObject    `json:"alarmedObject"`
	RelatedParty      []tmfRelatedParty `json:"relatedParty"`
	Type              string            `json:"@type"`
}

type tmfAlarmRecord struct {
	ID         string
	GroupID    string
	TenantID   string
	Source     string
	ServiceID  *string
	ResourceID *string
	Severity   string
	Message    string
	State      string
	RaisedAt   time.Time
	ClearedAt  *time.Time
}

const tmfAlarmColumns = `a.alarm_id::text, a.alarm_group_id::text, g.tenant_id::text, a.source,
	a.service_id::text, a.resource_id::text, a.severity, a.message, a.state, a.raised_at, a.cleared_at`

const tmfAlarmFrom = ` FROM alarms a JOIN alarm_groups g ON g.alarm_group_id = a.alarm_group_id`

func scanTMFAlarm(row pgx.Row, extra ...any) (tmfAlarmRecord, error) {
	var record tmfAlarmRecord
	dest := []any{&record.ID, &record.GroupID, &record.TenantID, &record.Source,
		&record.ServiceID, &record.ResourceID, &record.Severity, &record.Message,
		&record.State, &record.RaisedAt, &record.ClearedAt}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return record, err
}

func (record tmfAlarmRecord) response() tmfAlarm {
	object := tmfAlarmObject{ID: record.GroupID, Type: "AlarmGroup"}
	alarmType := "communicationsAlarm"
	if record.ResourceID != nil {
		object = tmfAlarmObject{ID: *record.ResourceID, Type: "Resource"}
		alarmType = "equipmentAlarm"
	} else if record.ServiceID != nil {
		object = tmfAlarmObject{ID: *record.ServiceID, Type: "Service"}
		alarmType = "qualityOfServiceAlarm"
	}
	severity := tmfSeverity[record.Severity]
	if severity == "" {
		severity = "indeterminate"
	}
	return tmfAlarm{
		ID: record.ID, Href: tmfAlarmBase + "/" + record.ID,
		AlarmType:         alarmType,
		PerceivedSeverity: severity,
		ProbableCause:     record.Source,
		AlarmDetails:      record.Message,
		AlarmRaisedTime:   record.RaisedAt,
		AlarmClearedTime:  record.ClearedAt,
		AlarmState:        record.State,
		AlarmedObject:     object,
		RelatedParty: []tmfRelatedParty{
			{ID: record.TenantID, Role: "tenant", Type: "RelatedParty"},
		},
		Type: "Alarm",
	}
}

// ListTMFAlarms is the read-only TMF642 view of the assurance alarm store.
// Mutations stay on the legacy assurance routes.
func (a *httpAPI) ListTMFAlarms(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if severity := r.URL.Query().Get("perceivedSeverity"); severity != "" {
		mapped, ok := tmfSeverityToState[severity]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid perceivedSeverity")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "a.severity = $"+strconv.Itoa(len(args)))
	}
	if state := r.URL.Query().Get("alarmState"); state != "" {
		if !tmfAlarmStates[state] {
			writeTMFError(w, http.StatusBadRequest, "invalid alarmState")
			return
		}
		args = append(args, state)
		clauses = append(clauses, "a.state = $"+strconv.Itoa(len(args)))
	}
	for column, param := range map[string]string{
		"a.alarm_group_id": "alarmGroupId", "a.service_id": "serviceId", "a.resource_id": "resourceId",
	} {
		if value := strings.TrimSpace(r.URL.Query().Get(param)); value != "" {
			if !validInventoryUUID(value) {
				writeTMFError(w, http.StatusBadRequest, param+" must be a UUID")
				return
			}
			args = append(args, value)
			clauses = append(clauses, column+" = $"+strconv.Itoa(len(args))+"::uuid")
		}
	}
	query := `SELECT ` + tmfAlarmColumns + `, count(*) OVER()` + tmfAlarmFrom
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY a.raised_at, a.alarm_id` +
		` OFFSET $` + strconv.Itoa(len(args)+1) + ` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)

	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list alarms failed")
		return
	}
	defer rows.Close()
	out := []tmfAlarm{}
	total := 0
	for rows.Next() {
		totalValue := 0
		record, err := scanTMFAlarm(rows, &totalValue)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list alarms failed")
			return
		}
		total = totalValue
		out = append(out, record.response())
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list alarms failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) GetTMFAlarm(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusNotFound, "alarm not found")
		return
	}
	record, err := scanTMFAlarm(a.pool.QueryRow(r.Context(),
		`SELECT `+tmfAlarmColumns+tmfAlarmFrom+` WHERE a.alarm_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "alarm not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read alarm failed")
		return
	}
	writeJSON(w, http.StatusOK, record.response())
}
