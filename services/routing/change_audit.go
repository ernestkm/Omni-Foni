package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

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

type ruleChange struct {
	Prefix  string `json:"prefix"`
	TrunkID string `json:"trunk_id"`
}

type lcrChange struct {
	Prefix     string `json:"prefix"`
	TrunkID    string `json:"trunk_id"`
	CostPerSec int64  `json:"cost_per_sec"`
}

type trunkChange struct {
	TrunkID   string `json:"trunk_id"`
	Enabled   bool   `json:"enabled"`
	TargetURI string `json:"target_uri"`
}

func mutateRule(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, rule *ruleChange) error {
	if rule == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var before ruleChange
		err := tx.QueryRow(ctx, `SELECT prefix, trunk_id FROM rules WHERE prefix = $1 FOR UPDATE`, event.EntityKey).
			Scan(&before.Prefix, &before.TrunkID)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if rule == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM rules WHERE prefix = $1`, event.EntityKey); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO rules (prefix, trunk_id) VALUES ($1, $2)
			 ON CONFLICT (prefix) DO UPDATE SET trunk_id = EXCLUDED.trunk_id`, rule.Prefix, rule.TrunkID); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *rule, false, nil
		}
		return before, *rule, true, nil
	})
}

func mutateLCR(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, route *lcrChange) error {
	if route == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var before lcrChange
		prefix, trunkID, _ := strings.Cut(event.EntityKey, "|")
		err := tx.QueryRow(ctx,
			`SELECT prefix, trunk_id, cost_per_sec FROM lcr_routes WHERE prefix = $1 AND trunk_id = $2 FOR UPDATE`,
			prefix, trunkID).
			Scan(&before.Prefix, &before.TrunkID, &before.CostPerSec)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if route == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM lcr_routes WHERE prefix = $1 AND trunk_id = $2`,
				prefix, trunkID); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO lcr_routes (prefix, trunk_id, cost_per_sec) VALUES ($1, $2, $3)
			 ON CONFLICT (prefix, trunk_id) DO UPDATE SET cost_per_sec = EXCLUDED.cost_per_sec`,
			route.Prefix, route.TrunkID, route.CostPerSec); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *route, false, nil
		}
		return before, *route, true, nil
	})
}

func mutateTrunk(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, trunk *trunkChange) error {
	if trunk == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var before trunkChange
		err := tx.QueryRow(ctx,
			`SELECT trunk_id, enabled, target_uri FROM trunks WHERE trunk_id = $1 FOR UPDATE`, event.EntityKey).
			Scan(&before.TrunkID, &before.Enabled, &before.TargetURI)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if trunk == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM trunks WHERE trunk_id = $1`, event.EntityKey); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO trunks (trunk_id, enabled, target_uri) VALUES ($1, $2, $3)
			 ON CONFLICT (trunk_id) DO UPDATE SET enabled = $2, target_uri = $3, updated_at = now()`,
			trunk.TrunkID, trunk.Enabled, trunk.TargetURI); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *trunk, false, nil
		}
		return before, *trunk, true, nil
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

func changeRequestID(r *http.Request) string {
	return observability.RequestIDFrom(r.Context())
}
