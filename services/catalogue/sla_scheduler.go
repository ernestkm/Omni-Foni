package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	slaResponseBreach   = "response_breached"
	slaResolutionBreach = "resolution_breached"
)

// slaInterval reads CATALOGUE_SLA_INTERVAL. Empty or zero disables the
// scheduler, keeping the read-time evaluation as the only behaviour.
func slaInterval(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("CATALOGUE_SLA_INTERVAL"))
	if raw == "" {
		return 0, nil
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval < 0 {
		return 0, fmt.Errorf("CATALOGUE_SLA_INTERVAL must be a non-negative duration, got %q", raw)
	}
	return interval, nil
}

// RunSLATick appends one breach event per ticket and kind that has missed its
// SLA and has none yet, using the same predicates as the read-time evaluation.
// The partial unique index makes the write idempotent.
func RunSLATick(ctx context.Context, pool *pgxpool.Pool) (response, resolution int64, err error) {
	tag, err := pool.Exec(ctx,
		`INSERT INTO trouble_ticket_events (trouble_ticket_id, from_state, to_state, reason)
		 SELECT t.trouble_ticket_id, t.state, t.state, '`+slaResponseBreach+`'
		 FROM trouble_tickets t
		 WHERE (t.response_at IS NULL AND t.response_due_at < now())
		    OR (t.response_at IS NOT NULL AND t.response_at > t.response_due_at)
		 ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, 0, fmt.Errorf("record response breaches: %w", err)
	}
	response = tag.RowsAffected()
	tag, err = pool.Exec(ctx,
		`INSERT INTO trouble_ticket_events (trouble_ticket_id, from_state, to_state, reason)
		 SELECT t.trouble_ticket_id, t.state, t.state, '`+slaResolutionBreach+`'
		 FROM trouble_tickets t
		 WHERE (t.resolved_at IS NULL AND t.resolution_due_at < now())
		    OR (t.resolved_at IS NOT NULL AND t.resolved_at > t.resolution_due_at)
		 ON CONFLICT DO NOTHING`)
	if err != nil {
		return response, 0, fmt.Errorf("record resolution breaches: %w", err)
	}
	resolution = tag.RowsAffected()
	return response, resolution, nil
}

// RunSLAScheduler ticks RunSLATick every interval until ctx ends.
func RunSLAScheduler(ctx context.Context, pool *pgxpool.Pool, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			response, resolution, err := RunSLATick(ctx, pool)
			if err != nil {
				slog.Error("sla tick", "err", err)
				continue
			}
			if response+resolution > 0 {
				slog.Info("sla breaches recorded", "response", response, "resolution", resolution)
			}
		}
	}
}
