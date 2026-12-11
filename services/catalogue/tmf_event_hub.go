package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const tmfEventHubBase = "/tmf-api/event/v4/hub"

// TMF event types the hub emits. Only trouble-ticket lifecycle writes through
// the ticket API are fanned out; SLA-breach rows written by the scheduler are
// not delivered in this slice.
const (
	tmfEventTicketCreate    = "TroubleTicketCreateEvent"
	tmfEventTicketState     = "TroubleTicketStateChangeEvent"
	tmfEventTicketAttribute = "TroubleTicketAttributeValueChangeEvent"
)

var tmfEventTypes = map[string]bool{
	tmfEventTicketCreate:    true,
	tmfEventTicketState:     true,
	tmfEventTicketAttribute: true,
}

type tmfEventSubscription struct {
	ID         string    `json:"id"`
	Href       string    `json:"href"`
	Callback   string    `json:"callback"`
	EventTypes []string  `json:"eventTypes"`
	State      string    `json:"state"`
	Type       string    `json:"@type"`
	CreatedAt  time.Time `json:"createdAt"`
}

const tmfSubscriptionColumns = `subscription_id::text, callback, event_types, state, created_at`

func scanTMFSubscription(row pgx.Row) (tmfEventSubscription, error) {
	var sub tmfEventSubscription
	err := row.Scan(&sub.ID, &sub.Callback, &sub.EventTypes, &sub.State, &sub.CreatedAt)
	sub.Href = tmfEventHubBase + "/" + sub.ID
	sub.Type = "EventSubscription"
	return sub, err
}

// validateCallback accepts absolute http(s) URLs only.
func validateCallback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (a *httpAPI) tmfSubscriptionByKey(ctx context.Context, tenantID, key string) (tmfEventSubscription, string, bool, error) {
	var sub tmfEventSubscription
	var hash string
	err := a.pool.QueryRow(ctx,
		`SELECT `+tmfSubscriptionColumns+`, request_hash FROM tmf_event_subscriptions
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).
		Scan(&sub.ID, &sub.Callback, &sub.EventTypes, &sub.State, &sub.CreatedAt, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return sub, "", false, nil
	}
	if err != nil {
		return sub, "", false, err
	}
	sub.Href = tmfEventHubBase + "/" + sub.ID
	sub.Type = "EventSubscription"
	return sub, hash, true, nil
}

// CreateTMFEventSubscription is POST /tmf-api/event/v4/hub: an admin registers
// a callback for a set of event types. Idempotency keys are scoped per tenant.
func (a *httpAPI) CreateTMFEventSubscription(w http.ResponseWriter, r *http.Request) {
	me, status, message := a.verifyAdmin(r)
	if status != 0 {
		writeTMFError(w, status, message)
		return
	}
	tenantID := me.TenantID
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req struct {
		Callback   string   `json:"callback"`
		EventTypes []string `json:"eventTypes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Callback = strings.TrimSpace(req.Callback)
	if !validateCallback(req.Callback) {
		writeTMFError(w, http.StatusBadRequest, "callback must be an absolute http(s) URL")
		return
	}
	if len(req.EventTypes) == 0 {
		writeTMFError(w, http.StatusBadRequest, "eventTypes must not be empty")
		return
	}
	for _, eventType := range req.EventTypes {
		if !tmfEventTypes[eventType] {
			writeTMFError(w, http.StatusBadRequest, "unknown eventType "+eventType)
			return
		}
	}
	canonical, _ := json.Marshal(map[string]any{"callback": req.Callback, "eventTypes": req.EventTypes})
	sum := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(sum[:])

	existing, existingHash, found, err := a.tmfSubscriptionByKey(r.Context(), tenantID, key)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read idempotency record failed")
		return
	}
	if found {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		writeJSON(w, http.StatusOK, existing)
		return
	}
	sub, err := scanTMFSubscription(a.pool.QueryRow(r.Context(),
		`INSERT INTO tmf_event_subscriptions (tenant_id, callback, event_types, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4, $5)
		 RETURNING `+tmfSubscriptionColumns,
		tenantID, req.Callback, req.EventTypes, key, requestHash))
	if err != nil {
		if existing, existingHash, found, readErr := a.tmfSubscriptionByKey(r.Context(), tenantID, key); readErr == nil && found {
			if existingHash != requestHash {
				writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
				return
			}
			writeJSON(w, http.StatusOK, existing)
			return
		}
		writeTMFError(w, http.StatusInternalServerError, "create subscription failed")
		return
	}
	writeJSON(w, http.StatusCreated, sub)
}

// ListTMFEventSubscriptions is GET /tmf-api/event/v4/hub: the caller tenant's
// subscriptions, newest last, with X-Total-Count.
func (a *httpAPI) ListTMFEventSubscriptions(w http.ResponseWriter, r *http.Request) {
	me, status, message := a.verifyAdmin(r)
	if status != 0 {
		writeTMFError(w, status, message)
		return
	}
	tenantID := me.TenantID
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT `+tmfSubscriptionColumns+`, count(*) OVER()
		 FROM tmf_event_subscriptions WHERE tenant_id = $1::uuid
		 ORDER BY created_at, subscription_id OFFSET $2 LIMIT $3`, tenantID, offset, limit)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list subscriptions failed")
		return
	}
	defer rows.Close()
	out := []tmfEventSubscription{}
	total := 0
	for rows.Next() {
		var sub tmfEventSubscription
		if err := rows.Scan(&sub.ID, &sub.Callback, &sub.EventTypes, &sub.State, &sub.CreatedAt, &total); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "list subscriptions failed")
			return
		}
		sub.Href = tmfEventHubBase + "/" + sub.ID
		sub.Type = "EventSubscription"
		out = append(out, sub)
	}
	if err := rows.Err(); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list subscriptions failed")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) fetchTMFSubscription(ctx context.Context, id, tenantID string) (tmfEventSubscription, error) {
	return scanTMFSubscription(a.pool.QueryRow(ctx,
		`SELECT `+tmfSubscriptionColumns+` FROM tmf_event_subscriptions
		 WHERE subscription_id = $1::uuid AND tenant_id = $2::uuid`, id, tenantID))
}

// GetTMFEventSubscription is GET /tmf-api/event/v4/hub/{id}.
func (a *httpAPI) GetTMFEventSubscription(w http.ResponseWriter, r *http.Request) {
	me, status, message := a.verifyAdmin(r)
	if status != 0 {
		writeTMFError(w, status, message)
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusNotFound, "subscription not found")
		return
	}
	sub, err := a.fetchTMFSubscription(r.Context(), id, me.TenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "subscription not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read subscription failed")
		return
	}
	writeJSON(w, http.StatusOK, sub)
}

// DeleteTMFEventSubscription is DELETE /tmf-api/event/v4/hub/{id}: the row is
// kept as deleted so the id is never reused.
func (a *httpAPI) DeleteTMFEventSubscription(w http.ResponseWriter, r *http.Request) {
	me, status, message := a.verifyAdmin(r)
	if status != 0 {
		writeTMFError(w, status, message)
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusNotFound, "subscription not found")
		return
	}
	tag, err := a.pool.Exec(r.Context(),
		`UPDATE tmf_event_subscriptions SET state = 'deleted', updated_at = now()
		 WHERE subscription_id = $1::uuid AND tenant_id = $2::uuid AND state = 'active'`, id, me.TenantID)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "delete subscription failed")
		return
	}
	if tag.RowsAffected() == 0 {
		writeTMFError(w, http.StatusNotFound, "subscription not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// enqueueTMFTicketEvent fans one ticket event out to every matching active
// subscription of the ticket's tenant. It runs inside the ticket transaction.
func enqueueTMFTicketEvent(ctx context.Context, tx pgx.Tx, ticketID, eventType, state, reason string) error {
	_, err := tx.Exec(ctx,
		`WITH ev AS (SELECT gen_random_uuid() AS event_id)
		 INSERT INTO tmf_event_outbox (subscription_id, event_id, payload)
		 SELECT s.subscription_id, ev.event_id,
		        jsonb_build_object(
		            'eventId', ev.event_id,
		            'eventTime', now(),
		            'eventType', $2::text,
		            'event', jsonb_build_object('troubleTicket', jsonb_build_object(
		                'id', ($1::uuid)::text, 'href', $4::text || '/' || ($1::uuid)::text,
		                'state', $3::text, 'reason', $5::text)))
		 FROM tmf_event_subscriptions s, ev
		 WHERE s.state = 'active' AND $2::text = ANY(s.event_types)
		   AND s.tenant_id = (SELECT ag.tenant_id FROM trouble_tickets t
		                      JOIN alarm_groups ag ON ag.alarm_group_id = t.alarm_group_id
		                      WHERE t.trouble_ticket_id = $1::uuid)`,
		ticketID, eventType, state, tmfTroubleTicketBase, reason)
	if err != nil {
		slog.ErrorContext(ctx, "enqueue tmf ticket event", "err", err)
	}
	return err
}

// eventTypeForTicketEvent classifies a trouble_ticket_events row.
func eventTypeForTicketEvent(fromState, toState string) string {
	switch {
	case fromState == "":
		return tmfEventTicketCreate
	case fromState != toState:
		return tmfEventTicketState
	default:
		return tmfEventTicketAttribute
	}
}

// EventDeliveryOptions comes from the environment. A zero interval disables
// delivery, leaving events queued.
type EventDeliveryOptions struct {
	Interval    time.Duration
	Batch       int
	MaxAttempts int
}

func eventDeliveryOptions(getenv func(string) string) (EventDeliveryOptions, error) {
	opts := EventDeliveryOptions{Batch: 20, MaxAttempts: 5}
	if raw := strings.TrimSpace(getenv("CATALOGUE_EVENT_DELIVERY_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval < 0 {
			return opts, fmt.Errorf("CATALOGUE_EVENT_DELIVERY_INTERVAL must be a non-negative duration, got %q", raw)
		}
		opts.Interval = interval
	}
	if raw := strings.TrimSpace(getenv("CATALOGUE_EVENT_DELIVERY_BATCH")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return opts, fmt.Errorf("CATALOGUE_EVENT_DELIVERY_BATCH must be a positive integer, got %q", raw)
		}
		opts.Batch = n
	}
	if raw := strings.TrimSpace(getenv("CATALOGUE_EVENT_MAX_ATTEMPTS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return opts, fmt.Errorf("CATALOGUE_EVENT_MAX_ATTEMPTS must be a positive integer, got %q", raw)
		}
		opts.MaxAttempts = n
	}
	return opts, nil
}

// RunEventDeliveryTick posts due outbox rows to their callbacks and records
// the outcome. Delivery is at-least-once: a crash between the POST and the
// update repeats the event, which TMF consumers key by eventId.
func RunEventDeliveryTick(ctx context.Context, pool *pgxpool.Pool, client *http.Client, opts EventDeliveryOptions) (delivered, failed int) {
	rows, err := pool.Query(ctx,
		`SELECT o.outbox_id, o.attempts, o.payload, s.callback
		 FROM tmf_event_outbox o JOIN tmf_event_subscriptions s ON s.subscription_id = o.subscription_id
		 WHERE o.state = 'pending' AND o.next_attempt_at <= now()
		 ORDER BY o.outbox_id LIMIT $1`, opts.Batch)
	if err != nil {
		slog.Error("event delivery", "err", err)
		return 0, 0
	}
	type due struct {
		id       int64
		attempts int
		payload  []byte
		callback string
	}
	var batch []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.attempts, &d.payload, &d.callback); err != nil {
			rows.Close()
			slog.Error("event delivery", "err", err)
			return 0, 0
		}
		batch = append(batch, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		slog.Error("event delivery", "err", err)
		return 0, 0
	}
	for _, d := range batch {
		err := postEvent(ctx, client, d.callback, d.payload)
		attempts := d.attempts + 1
		switch {
		case err == nil:
			delivered++
			_, _ = pool.Exec(ctx, `UPDATE tmf_event_outbox SET state='delivered', attempts=$2, last_error=NULL WHERE outbox_id=$1`, d.id, attempts)
		case attempts >= opts.MaxAttempts:
			failed++
			_, _ = pool.Exec(ctx, `UPDATE tmf_event_outbox SET state='failed', attempts=$2, last_error=$3 WHERE outbox_id=$1`, d.id, attempts, err.Error())
		default:
			backoff := time.Duration(1<<uint(attempts)) * time.Second
			if backoff > time.Hour {
				backoff = time.Hour
			}
			_, _ = pool.Exec(ctx,
				`UPDATE tmf_event_outbox SET attempts=$2, last_error=$3, next_attempt_at=now()+$4::interval WHERE outbox_id=$1`,
				d.id, attempts, err.Error(), backoff.String())
		}
	}
	return delivered, failed
}

func postEvent(ctx context.Context, client *http.Client, callback string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, callback, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("callback answered %d", resp.StatusCode)
	}
	return nil
}

// RunEventDelivery ticks RunEventDeliveryTick every opts.Interval.
func RunEventDelivery(ctx context.Context, pool *pgxpool.Pool, opts EventDeliveryOptions) {
	if opts.Interval <= 0 {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			delivered, failed := RunEventDeliveryTick(ctx, pool, client, opts)
			if delivered+failed > 0 {
				slog.Info("event delivery", "delivered", delivered, "failed", failed)
			}
		}
	}
}
