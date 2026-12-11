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
// behaviour unless an operator turns it on. Failed orders are retried
// automatically, but only up to MaxAttempts attempts in total and only after
// they have been failed for RetryAfter, so a deterministic failure stops
// instead of spinning on every tick.
type OrderWorkerOptions struct {
	Interval    time.Duration
	Batch       int
	MaxAttempts int
	RetryAfter  time.Duration
}

func orderWorkerOptions(getenv func(string) string) (OrderWorkerOptions, error) {
	opts := OrderWorkerOptions{Batch: 10, MaxAttempts: 3, RetryAfter: 5 * time.Minute}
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
	if raw := strings.TrimSpace(getenv("CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS")); raw != "" {
		attempts, err := strconv.Atoi(raw)
		if err != nil || attempts <= 0 {
			return opts, fmt.Errorf("CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS must be a positive integer, got %q", raw)
		}
		opts.MaxAttempts = attempts
	}
	if raw := strings.TrimSpace(getenv("CATALOGUE_ORDER_WORKER_RETRY_AFTER")); raw != "" {
		after, err := time.ParseDuration(raw)
		if err != nil || after < 0 {
			return opts, fmt.Errorf("CATALOGUE_ORDER_WORKER_RETRY_AFTER must be a non-negative duration, got %q", raw)
		}
		opts.RetryAfter = after
	}
	return opts, nil
}

// RunOrderWorkerTick provisions up to batch orders, oldest first, and returns
// how many were attempted. Acknowledged orders always come first; a failed
// order is eligible again once it has sat for RetryAfter and is under the
// attempt cap. The per-order row lock keeps a concurrent on-demand provision
// from racing the worker.
func RunOrderWorkerTick(ctx context.Context, pool *pgxpool.Pool, opts OrderWorkerOptions) int {
	api := &httpAPI{pool: pool}
	rows, err := pool.Query(ctx,
		`SELECT customer_order_id::text FROM customer_orders
		 WHERE state = 'acknowledged'
		    OR (state = 'failed'
		        AND attempt_count < $2
		        AND updated_at <= now() - make_interval(secs => $3))
		 ORDER BY CASE WHEN state = 'acknowledged' THEN 0 ELSE 1 END, updated_at, customer_order_id
		 LIMIT $1`, opts.Batch, opts.MaxAttempts, opts.RetryAfter.Seconds())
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
			RunOrderWorkerTick(ctx, pool, opts)
		}
	}
}
