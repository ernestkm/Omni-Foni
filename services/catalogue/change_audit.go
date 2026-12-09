package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/changeaudit"
	"omnifoni/observability"
)

func systemChangeEvent(entityType, entityKey, requestID string) changeaudit.Event {
	return changeaudit.Event{
		RequestID: requestID, ActorType: "system", ActorID: "grpc",
		Source: "grpc", EntityType: entityType, EntityKey: entityKey,
	}
}

func userChangeEvent(me identityMe, entityType, entityKey, requestID string) changeaudit.Event {
	return changeaudit.Event{
		RequestID: requestID, ActorType: "user", ActorID: me.UserID, ActorEmail: me.Email,
		Source: "http", EntityType: entityType, EntityKey: entityKey,
	}
}

func mutateRate(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, rate *rateJSON) error {
	if rate == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var before rateJSON
		err := tx.QueryRow(ctx,
			`SELECT prefix, rate_per_sec::text FROM rates WHERE prefix = $1 FOR UPDATE`, event.EntityKey).
			Scan(&before.Prefix, &before.RatePerSec)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if rate == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM rates WHERE prefix = $1`, event.EntityKey); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO rates (prefix, rate_per_sec) VALUES ($1, $2::numeric)
			 ON CONFLICT (prefix) DO UPDATE SET rate_per_sec = $2::numeric`,
			rate.Prefix, rate.RatePerSec); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *rate, false, nil
		}
		return before, *rate, true, nil
	})
}

func (a *httpAPI) listChanges(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 {
			writeErr(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = value
	}
	events, total, err := changeaudit.List(r.Context(), a.pool, changeaudit.Filter{
		EntityType: r.URL.Query().Get("entity_type"),
		Action:     r.URL.Query().Get("action"),
		ActorID:    r.URL.Query().Get("actor_id"),
		Offset:     offset,
		Limit:      queryLimit(r.URL.Query().Get("limit"), 100, 1000),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list changes failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changes": events, "count": total})
}

func (a *httpAPI) authorizeActor(w http.ResponseWriter, r *http.Request) (identityMe, bool) {
	me, status, message := a.verifyAdmin(r)
	if status != 0 {
		writeErr(w, status, message)
		return identityMe{}, false
	}
	return me, true
}

func changeRequestID(r *http.Request) string {
	return observability.RequestIDFrom(r.Context())
}
