package main

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OrderWorkerOptions comes from the environment. The worker is opt-in: a zero
// interval (the default) disables it, so on-demand provisioning stays the
// behaviour unless an operator turns it on.
type OrderWorkerOptions struct {
	Interval time.Duration
	Batch    int
}

func orderWorkerOptions(getenv func(string) string) (OrderWorkerOptions, error) {
	opts := OrderWorkerOptions{Batch: 10}
	if raw := strings.TrimSpace(getenv("CATALOGUE_ORDER_WORKER_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval < 0 {
			return opts, fmt.Errorf("CATALOGUE_ORDER_WORKER_INTERVAL must be a non-negative duration, got %q", raw)
		}
		opts.Interval = interval
	}
	if raw := strings.TrimSpace(getenv("CATALOGUE_ORDER_WORKER_BATCH")); raw != "" {
		batch, err := strconv.Atoi(raw)
		if err != nil || batch <= 0 {
			return opts, fmt.Errorf("CATALOGUE_ORDER_WORKER_BATCH must be a positive integer, got %q", raw)
		}
		opts.Batch = batch
	}
	return opts, nil
}

// RunOrderWorkerTick provisions up to batch acknowledged orders, oldest first,
// and returns how many were attempted. Only acknowledged orders are picked: a
// failed order waits for an explicit retry, and the per-order row lock keeps a
// concurrent on-demand provision from racing the worker.
func RunOrderWorkerTick(ctx context.Context, pool *pgxpool.Pool, batch int) int {
	api := &httpAPI{pool: pool}
	rows, err := pool.Query(ctx,
		`SELECT customer_order_id::text FROM customer_orders
		 WHERE state = 'acknowledged'
		 ORDER BY created_at, customer_order_id
		 LIMIT $1`, batch)
	if err != nil {
		slog.Error("order worker", "err", err)
		return 0
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			slog.Error("order worker", "err", err)
			return 0
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		slog.Error("order worker", "err", err)
		return 0
	}
	for _, id := range ids {
		code, message := api.provisionOrderState(ctx, id)
		slog.Info("order worker", "customer_order_id", id, "status", code, "reason", message)
	}
	return len(ids)
}

// RunOrderWorker ticks RunOrderWorkerTick every opts.Interval until ctx ends.
func RunOrderWorker(ctx context.Context, pool *pgxpool.Pool, opts OrderWorkerOptions) {
	if opts.Interval <= 0 {
		return
	}
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RunOrderWorkerTick(ctx, pool, opts.Batch)
		}
	}
}
