// Package changeaudit records configuration mutations and their audit event in
// one Postgres transaction.
package changeaudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("change target not found")

type Event struct {
	ChangeID   string          `json:"change_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	RequestID  string          `json:"request_id"`
	ActorType  string          `json:"actor_type"`
	ActorID    string          `json:"actor_id"`
	ActorEmail string          `json:"actor_email"`
	Source     string          `json:"source"`
	Action     string          `json:"action"`
	EntityType string          `json:"entity_type"`
	EntityKey  string          `json:"entity_key"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
}

type Operation func(pgx.Tx) (before, after any, existed bool, err error)

func Apply(ctx context.Context, pool *pgxpool.Pool, event Event, operation Operation) error {
	if operation == nil {
		return errors.New("change operation is required")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before, after, existed, err := operation(tx)
	if err != nil {
		return err
	}
	if event.Action != "" && event.Action != "delete" {
		return fmt.Errorf("invalid change action %q", event.Action)
	}
	if event.Action == "delete" && !existed {
		return ErrNotFound
	}
	if err := record(ctx, tx, event, before, after, existed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func record(ctx context.Context, tx pgx.Tx, event Event, before, after any, existed bool) error {
	action := event.Action
	if action == "" {
		if existed {
			action = "update"
		} else {
			action = "create"
		}
	}
	if (event.ActorType != "user" && event.ActorType != "system") ||
		(event.Source != "http" && event.Source != "grpc") ||
		(action != "create" && action != "update" && action != "delete") ||
		event.ActorID == "" || event.EntityType == "" || event.EntityKey == "" {
		return errors.New("invalid change event")
	}
	var beforeJSON, afterJSON any
	var err error
	if before != nil {
		beforeJSON, err = json.Marshal(before)
		if err != nil {
			return err
		}
	}
	if after != nil {
		afterJSON, err = json.Marshal(after)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO change_events
		 (request_id, actor_type, actor_id, actor_email, source, action, entity_type, entity_key, before_json, after_json)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.RequestID, event.ActorType, event.ActorID, event.ActorEmail,
		event.Source, action, event.EntityType, event.EntityKey, beforeJSON, afterJSON)
	return err
}

type Filter struct {
	EntityType string
	Action     string
	ActorID    string
	Offset     int
	Limit      int
}

func List(ctx context.Context, pool *pgxpool.Pool, filter Filter) ([]Event, int, error) {
	if filter.Limit <= 0 {
		filter.Limit = 100
	}
	if filter.Limit > 1000 {
		filter.Limit = 1000
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	clauses := []string{}
	args := []any{}
	for _, item := range []struct{ value, column string }{
		{filter.EntityType, "entity_type"}, {filter.Action, "action"}, {filter.ActorID, "actor_id"},
	} {
		if item.value == "" {
			continue
		}
		args = append(args, item.value)
		clauses = append(clauses, item.column+" = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT change_id::text, occurred_at, request_id, actor_type, actor_id, actor_email,
		 source, action, entity_type, entity_key, before_json, after_json, count(*) OVER()
		 FROM change_events`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY occurred_at DESC, change_id DESC OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, filter.Offset, filter.Limit)
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	events := []Event{}
	total := 0
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.ChangeID, &event.OccurredAt, &event.RequestID,
			&event.ActorType, &event.ActorID, &event.ActorEmail, &event.Source,
			&event.Action, &event.EntityType, &event.EntityKey, &event.Before, &event.After, &total); err != nil {
			return nil, 0, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return events, total, nil
}
