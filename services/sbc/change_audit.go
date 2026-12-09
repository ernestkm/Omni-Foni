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

func userChangeEvent(me identityMe, entityType, entityKey, requestID string) changeaudit.Event {
	return changeaudit.Event{
		RequestID: requestID, ActorType: "user", ActorID: me.UserID, ActorEmail: me.Email,
		Source: "http", EntityType: entityType, EntityKey: entityKey,
	}
}

type barringChange struct {
	MatchType string `json:"match_type"`
	Prefix    string `json:"prefix"`
	Action    string `json:"action"`
}

type trunkLimitChange struct {
	TrunkID  string `json:"trunk_id"`
	MaxCalls int    `json:"max_calls"`
}

// barringKey is the policy primary key flattened into one audit key. Boundary
// policies are global, so the key is not tenant qualified.
func barringKey(matchType, prefix string) string {
	return matchType + ":" + prefix
}

func mutateBarringRule(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, rule *barringChange) error {
	if rule == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		matchType, prefix, _ := strings.Cut(event.EntityKey, ":")
		var before barringChange
		err := tx.QueryRow(ctx,
			`SELECT match_type, prefix, action FROM barring_rules
			 WHERE match_type = $1 AND prefix = $2 FOR UPDATE`, matchType, prefix).
			Scan(&before.MatchType, &before.Prefix, &before.Action)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if rule == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx,
				`DELETE FROM barring_rules WHERE match_type = $1 AND prefix = $2`,
				matchType, prefix); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO barring_rules (match_type, prefix, action) VALUES ($1, $2, $3)
			 ON CONFLICT (match_type, prefix) DO UPDATE SET action = EXCLUDED.action`,
			rule.MatchType, rule.Prefix, rule.Action); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *rule, false, nil
		}
		return before, *rule, true, nil
	})
}

func mutateTrunkLimit(ctx context.Context, pool *pgxpool.Pool, event changeaudit.Event, limit *trunkLimitChange) error {
	if limit == nil {
		event.Action = "delete"
	}
	return changeaudit.Apply(ctx, pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var before trunkLimitChange
		err := tx.QueryRow(ctx,
			`SELECT trunk_id, max_calls FROM trunk_limits WHERE trunk_id = $1 FOR UPDATE`, event.EntityKey).
			Scan(&before.TrunkID, &before.MaxCalls)
		existed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, false, err
		}
		if limit == nil {
			if !existed {
				return nil, nil, false, nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM trunk_limits WHERE trunk_id = $1`, event.EntityKey); err != nil {
				return nil, nil, false, err
			}
			return before, nil, true, nil
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO trunk_limits (trunk_id, max_calls) VALUES ($1, $2)
			 ON CONFLICT (trunk_id) DO UPDATE SET max_calls = EXCLUDED.max_calls`,
			limit.TrunkID, limit.MaxCalls); err != nil {
			return nil, nil, false, err
		}
		if !existed {
			return nil, *limit, false, nil
		}
		return before, *limit, true, nil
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
