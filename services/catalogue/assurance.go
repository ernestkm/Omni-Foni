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

var severityRank = map[string]int{"info": 1, "minor": 2, "major": 3, "critical": 4}

type alarmInput struct {
	Source          string    `json:"source"`
	ExternalEventID string    `json:"external_event_id"`
	TenantID        string    `json:"tenant_id"`
	CorrelationKey  string    `json:"correlation_key"`
	ServiceID       string    `json:"service_id"`
	ResourceID      string    `json:"resource_id"`
	Severity        string    `json:"severity"`
	Message         string    `json:"message"`
	RaisedAt        time.Time `json:"raised_at"`
}

type alarmJSON struct {
	AlarmID         string     `json:"alarm_id"`
	AlarmGroupID    string     `json:"alarm_group_id"`
	TenantID        string     `json:"tenant_id"`
	CorrelationKey  string     `json:"correlation_key"`
	Source          string     `json:"source"`
	ExternalEventID string     `json:"external_event_id"`
	ServiceID       *string    `json:"service_id"`
	ResourceID      *string    `json:"resource_id"`
	Severity        string     `json:"severity"`
	Message         string     `json:"message"`
	State           string     `json:"state"`
	RaisedAt        time.Time  `json:"raised_at"`
	ClearedAt       *time.Time `json:"cleared_at"`
	CreatedAt       time.Time  `json:"created_at"`
}

type alarmGroupJSON struct {
	AlarmGroupID    string      `json:"alarm_group_id"`
	TenantID        string      `json:"tenant_id"`
	CorrelationKey  string      `json:"correlation_key"`
	State           string      `json:"state"`
	HighestSeverity string      `json:"highest_severity"`
	AlarmCount      int         `json:"alarm_count"`
	FirstRaisedAt   time.Time   `json:"first_raised_at"`
	LastRaisedAt    time.Time   `json:"last_raised_at"`
	ResolvedAt      *time.Time  `json:"resolved_at"`
	CreatedAt       time.Time   `json:"created_at"`
	Alarms          []alarmJSON `json:"alarms"`
}

const alarmColumns = `a.alarm_id::text, a.alarm_group_id::text, g.tenant_id::text,
	g.correlation_key, a.source, a.external_event_id, a.service_id::text, a.resource_id::text,
	a.severity, a.message, a.state, a.raised_at, a.cleared_at, a.created_at`

func scanAlarm(row pgx.Row) (alarmJSON, error) {
	var alarm alarmJSON
	err := row.Scan(&alarm.AlarmID, &alarm.AlarmGroupID, &alarm.TenantID, &alarm.CorrelationKey,
		&alarm.Source, &alarm.ExternalEventID, &alarm.ServiceID, &alarm.ResourceID,
		&alarm.Severity, &alarm.Message, &alarm.State, &alarm.RaisedAt, &alarm.ClearedAt, &alarm.CreatedAt)
	return alarm, err
}

func (a *httpAPI) alarmByID(ctx context.Context, id string) (alarmJSON, error) {
	return scanAlarm(a.pool.QueryRow(ctx,
		`SELECT `+alarmColumns+` FROM alarms a JOIN alarm_groups g ON g.alarm_group_id = a.alarm_group_id
		 WHERE a.alarm_id = $1::uuid`, id))
}

func (a *httpAPI) writeAlarm(w http.ResponseWriter, r *http.Request, id string, status int) {
	alarm, err := a.alarmByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "alarm not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read alarm failed")
		return
	}
	writeJSON(w, status, alarm)
}

func (a *httpAPI) createAlarm(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req alarmInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Source = strings.TrimSpace(req.Source)
	req.ExternalEventID = strings.TrimSpace(req.ExternalEventID)
	req.CorrelationKey = strings.TrimSpace(req.CorrelationKey)
	req.Message = strings.TrimSpace(req.Message)
	if req.Source == "" || req.ExternalEventID == "" || !validInventoryUUID(req.TenantID) ||
		req.CorrelationKey == "" || severityRank[req.Severity] == 0 || req.Message == "" {
		writeErr(w, http.StatusBadRequest, "source, external_event_id, tenant_id, correlation_key, severity and message required")
		return
	}
	if req.ServiceID != "" && !validInventoryUUID(req.ServiceID) || req.ResourceID != "" && !validInventoryUUID(req.ResourceID) {
		writeErr(w, http.StatusBadRequest, "service_id and resource_id must be UUIDs")
		return
	}
	canonical, _ := json.Marshal(req)
	sum := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(sum[:])
	if req.RaisedAt.IsZero() {
		req.RaisedAt = time.Now()
	}
	for _, reference := range []struct{ table, id, label string }{
		{"services", req.ServiceID, "service"}, {"resources", req.ResourceID, "resource"},
	} {
		if reference.id == "" {
			continue
		}
		var exists bool
		if err := a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM `+reference.table+` WHERE `+
			map[string]string{"services": "service_id", "resources": "resource_id"}[reference.table]+` = $1::uuid)`, reference.id).Scan(&exists); err != nil {
			writeErr(w, http.StatusInternalServerError, "validate alarm reference failed")
			return
		}
		if !exists {
			writeErr(w, http.StatusBadRequest, reference.label+" not found")
			return
		}
	}
	var existingID, existingHash string
	err := a.pool.QueryRow(r.Context(),
		`SELECT alarm_id::text, request_hash FROM alarms WHERE source = $1 AND external_event_id = $2`,
		req.Source, req.ExternalEventID).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "alarm event already used with a different payload")
			return
		}
		a.writeAlarm(w, r, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read alarm replay failed")
		return
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create alarm failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, req.TenantID+"|"+req.CorrelationKey); err != nil {
		writeErr(w, http.StatusInternalServerError, "lock alarm group failed")
		return
	}
	var groupID, highest string
	err = tx.QueryRow(r.Context(),
		`SELECT alarm_group_id::text, highest_severity FROM alarm_groups
		 WHERE tenant_id = $1::uuid AND correlation_key = $2 AND state = 'active' FOR UPDATE`,
		req.TenantID, req.CorrelationKey).Scan(&groupID, &highest)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO alarm_groups (tenant_id, correlation_key, highest_severity, alarm_count, first_raised_at, last_raised_at)
			 VALUES ($1::uuid, $2, $3, 0, $4, $4) RETURNING alarm_group_id::text`,
			req.TenantID, req.CorrelationKey, req.Severity, req.RaisedAt).Scan(&groupID); err != nil {
			writeErr(w, http.StatusInternalServerError, "create alarm group failed")
			return
		}
		highest = req.Severity
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "read alarm group failed")
		return
	}
	if severityRank[req.Severity] > severityRank[highest] {
		highest = req.Severity
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE alarm_groups SET alarm_count = alarm_count + 1, highest_severity = $2,
		 first_raised_at = LEAST(first_raised_at, $3), last_raised_at = GREATEST(last_raised_at, $3)
		 WHERE alarm_group_id = $1::uuid`, groupID, highest, req.RaisedAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "update alarm group failed")
		return
	}
	var alarmID string
	var service, resource any
	if req.ServiceID != "" {
		service = req.ServiceID
	}
	if req.ResourceID != "" {
		resource = req.ResourceID
	}
	if err := tx.QueryRow(r.Context(),
		`INSERT INTO alarms (alarm_group_id, source, external_event_id, request_hash,
		 service_id, resource_id, severity, message, raised_at)
		 VALUES ($1::uuid, $2, $3, $4, $5::uuid, $6::uuid, $7, $8, $9) RETURNING alarm_id::text`,
		groupID, req.Source, req.ExternalEventID, requestHash, service, resource,
		req.Severity, req.Message, req.RaisedAt).Scan(&alarmID); isOrderUniqueViolation(err) {
		_ = tx.Rollback(context.Background())
		if err := a.pool.QueryRow(r.Context(),
			`SELECT alarm_id::text, request_hash FROM alarms WHERE source = $1 AND external_event_id = $2`,
			req.Source, req.ExternalEventID).Scan(&existingID, &existingHash); err != nil {
			writeErr(w, http.StatusInternalServerError, "read alarm replay failed")
			return
		}
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "alarm event already used with a different payload")
			return
		}
		a.writeAlarm(w, r, existingID, http.StatusOK)
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "create alarm failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create alarm failed")
		return
	}
	a.writeAlarm(w, r, alarmID, http.StatusCreated)
}

func (a *httpAPI) getAlarm(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if !validInventoryUUID(r.PathValue("id")) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeAlarm(w, r, r.PathValue("id"), http.StatusOK)
}

func (a *httpAPI) clearAlarm(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	alarmID := r.PathValue("id")
	if !validInventoryUUID(alarmID) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "clear alarm failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var groupID, state string
	if err := tx.QueryRow(r.Context(),
		`SELECT alarm_group_id::text, state FROM alarms WHERE alarm_id = $1::uuid FOR UPDATE`, alarmID).Scan(&groupID, &state); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "alarm not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "clear alarm failed")
		return
	}
	if state == "cleared" {
		_ = tx.Rollback(context.Background())
		a.writeAlarm(w, r, alarmID, http.StatusOK)
		return
	}
	if _, err := tx.Exec(r.Context(), `UPDATE alarms SET state = 'cleared', cleared_at = now() WHERE alarm_id = $1::uuid`, alarmID); err != nil {
		writeErr(w, http.StatusInternalServerError, "clear alarm failed")
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE alarm_groups SET state = 'resolved', resolved_at = now()
		 WHERE alarm_group_id = $1::uuid AND NOT EXISTS
		 (SELECT 1 FROM alarms WHERE alarm_group_id = $1::uuid AND state = 'raised')`, groupID); err != nil {
		writeErr(w, http.StatusInternalServerError, "resolve alarm group failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "clear alarm failed")
		return
	}
	a.writeAlarm(w, r, alarmID, http.StatusOK)
}

func (a *httpAPI) listAlarms(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct {
		name, column string
		uuid         bool
	}{
		{"alarm_group_id", "a.alarm_group_id", true}, {"service_id", "a.service_id", true},
		{"resource_id", "a.resource_id", true}, {"tenant_id", "g.tenant_id", true},
		{"state", "a.state", false}, {"severity", "a.severity", false}, {"correlation_key", "g.correlation_key", false},
	} {
		value := r.URL.Query().Get(filter.name)
		if value == "" {
			continue
		}
		if filter.uuid && !validInventoryUUID(value) || filter.name == "state" && value != "raised" && value != "cleared" ||
			filter.name == "severity" && severityRank[value] == 0 {
			writeErr(w, http.StatusBadRequest, "invalid "+filter.name)
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT ` + alarmColumns + ` FROM alarms a JOIN alarm_groups g ON g.alarm_group_id = a.alarm_group_id`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY a.raised_at, a.alarm_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list alarms failed")
		return
	}
	defer rows.Close()
	out := []alarmJSON{}
	for rows.Next() {
		alarm, err := scanAlarm(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list alarms failed")
			return
		}
		out = append(out, alarm)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list alarms failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

const alarmGroupColumns = `alarm_group_id::text, tenant_id::text, correlation_key, state,
	highest_severity, alarm_count, first_raised_at, last_raised_at, resolved_at, created_at`

func scanAlarmGroup(row pgx.Row) (alarmGroupJSON, error) {
	var group alarmGroupJSON
	err := row.Scan(&group.AlarmGroupID, &group.TenantID, &group.CorrelationKey, &group.State,
		&group.HighestSeverity, &group.AlarmCount, &group.FirstRaisedAt, &group.LastRaisedAt,
		&group.ResolvedAt, &group.CreatedAt)
	return group, err
}

func (a *httpAPI) loadGroupAlarms(ctx context.Context, group *alarmGroupJSON) error {
	rows, err := a.pool.Query(ctx,
		`SELECT `+alarmColumns+` FROM alarms a JOIN alarm_groups g ON g.alarm_group_id = a.alarm_group_id
		 WHERE a.alarm_group_id = $1::uuid ORDER BY a.raised_at, a.alarm_id`, group.AlarmGroupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	group.Alarms = []alarmJSON{}
	for rows.Next() {
		alarm, err := scanAlarm(rows)
		if err != nil {
			return err
		}
		group.Alarms = append(group.Alarms, alarm)
	}
	return rows.Err()
}

func (a *httpAPI) alarmGroupByID(ctx context.Context, id string) (alarmGroupJSON, error) {
	group, err := scanAlarmGroup(a.pool.QueryRow(ctx,
		`SELECT `+alarmGroupColumns+` FROM alarm_groups WHERE alarm_group_id = $1::uuid`, id))
	if err != nil {
		return group, err
	}
	err = a.loadGroupAlarms(ctx, &group)
	return group, err
}

func (a *httpAPI) writeAlarmGroup(w http.ResponseWriter, r *http.Request, id string) {
	group, err := a.alarmGroupByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "alarm group not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read alarm group failed")
		return
	}
	writeJSON(w, http.StatusOK, group)
}

func (a *httpAPI) getAlarmGroup(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if !validInventoryUUID(r.PathValue("id")) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeAlarmGroup(w, r, r.PathValue("id"))
}

func (a *httpAPI) listAlarmGroups(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct {
		name, column string
		uuid         bool
	}{
		{"tenant_id", "tenant_id", true}, {"correlation_key", "correlation_key", false}, {"state", "state", false},
	} {
		value := r.URL.Query().Get(filter.name)
		if value == "" {
			continue
		}
		if filter.uuid && !validInventoryUUID(value) || filter.name == "state" && value != "active" && value != "resolved" {
			writeErr(w, http.StatusBadRequest, "invalid "+filter.name)
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT alarm_group_id::text FROM alarm_groups`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, alarm_group_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list alarm groups failed")
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "list alarm groups failed")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []alarmGroupJSON{}
	for _, id := range ids {
		group, err := a.alarmGroupByID(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read alarm group failed")
			return
		}
		out = append(out, group)
	}
	writeJSON(w, http.StatusOK, out)
}
