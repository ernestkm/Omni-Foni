package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type fnoDueRequest struct {
	RequestID      string
	FNO            string
	Operation      string
	IdempotencyKey string
	SubjectID      string
	Payload        string
	Attempt        int32
}

// fnoWorker is the fixed-access counterpart of worker: same claim/backoff/
// breaker/dead-letter semantics over the fno_* tables.
type fnoWorker struct {
	pool     *pgxpool.Pool
	cfg      WorkerConfig
	registry *fnoRegistry
	breakers *breakerSet
}

func newFNOWorker(pool *pgxpool.Pool, cfg WorkerConfig, registry *fnoRegistry, breakers *breakerSet) *fnoWorker {
	return &fnoWorker{pool: pool, cfg: cfg.withDefaults(), registry: registry, breakers: breakers}
}

func (w *fnoWorker) run(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.tick(ctx)
		}
	}
}

func (w *fnoWorker) claim(ctx context.Context) ([]fnoDueRequest, error) {
	rows, err := w.pool.Query(ctx, `
		WITH due AS (
		    SELECT request_id FROM fno_requests
		    WHERE state IN ('queued', 'in_flight') AND next_attempt_at <= now()
		    ORDER BY next_attempt_at, request_id
		    LIMIT $1
		    FOR UPDATE SKIP LOCKED
		)
		UPDATE fno_requests r
		SET state = 'in_flight', attempt_count = r.attempt_count + 1, updated_at = now()
		FROM due WHERE r.request_id = due.request_id
		RETURNING r.request_id::text, r.fno_code, r.operation, r.idempotency_key,
		          r.subject_id, r.payload::text, r.attempt_count`, w.cfg.Batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []fnoDueRequest{}
	for rows.Next() {
		var d fnoDueRequest
		if err := rows.Scan(&d.RequestID, &d.FNO, &d.Operation, &d.IdempotencyKey,
			&d.SubjectID, &d.Payload, &d.Attempt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (w *fnoWorker) tick(ctx context.Context) {
	due, err := w.claim(ctx)
	if err != nil {
		slog.Error("fno worker claim", "err", err)
		return
	}
	for _, req := range due {
		w.process(ctx, req)
	}
}

func (w *fnoWorker) backoff(attempt int32) time.Duration {
	d := w.cfg.BackoffBase
	for i := int32(1); i < attempt && d < w.cfg.BackoffMax; i++ {
		d *= 2
	}
	if d > w.cfg.BackoffMax {
		d = w.cfg.BackoffMax
	}
	return d
}

func (w *fnoWorker) settle(ctx context.Context, req fnoDueRequest, state, reason, externalRef string, next time.Time, giveAttemptBack bool) {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		slog.Error("fno worker settle", "err", err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx,
		`UPDATE fno_requests SET state = $2, last_error = NULLIF($3, ''), external_ref = COALESCE($4, external_ref),
		     next_attempt_at = $5, updated_at = now(),
		     attempt_count = attempt_count - CASE WHEN $6 THEN 1 ELSE 0 END
		 WHERE request_id = $1::uuid`,
		req.RequestID, state, reason, externalRef, next, giveAttemptBack); err != nil {
		slog.Error("fno worker settle", "err", err)
		return
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO fno_request_events (request_id, from_state, to_state, reason, actor)
		 VALUES ($1::uuid, 'in_flight', $2, $3, 'worker')`,
		req.RequestID, state, reason); err != nil {
		slog.Error("fno worker event", "err", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Error("fno worker settle", "err", err)
	}
}

func (w *fnoWorker) process(ctx context.Context, req fnoDueRequest) {
	adapter, ok := w.registry.get(req.FNO)
	if !ok {
		w.settle(ctx, req, "failed", "no enabled adapter for "+req.FNO, "", time.Now(), false)
		return
	}
	breaker := w.breakers.get(req.FNO)
	now := time.Now()
	if !breaker.allow(now) {
		w.settle(ctx, req, "queued", "circuit_open", "", breaker.openUntil, true)
		return
	}
	var payload map[string]any
	if req.Payload != "" {
		_ = json.Unmarshal([]byte(req.Payload), &payload)
	}
	if req.Operation == "ingest_usage_feed" {
		w.ingest(ctx, req, adapter, breaker, payload)
		return
	}
	result, err := invokeFNO(ctx, adapter, FNOOperationRequest{
		FNO: req.FNO, Operation: req.Operation, IdempotencyKey: req.IdempotencyKey,
		SubjectID: req.SubjectID, Payload: payload,
	})
	if err != nil {
		var adapterErr *AdapterError
		retryable := errors.As(err, &adapterErr) && adapterErr.Retryable
		breaker.failure(now, w.cfg.BreakerThreshold, w.cfg.BreakerOpen)
		switch {
		case retryable && int(req.Attempt) < w.cfg.MaxAttempts:
			w.settle(ctx, req, "queued", err.Error(), "", time.Now().Add(w.backoff(req.Attempt)), false)
		case retryable:
			w.settle(ctx, req, "dead", err.Error(), "", time.Now(), false)
		default:
			w.settle(ctx, req, "failed", err.Error(), "", time.Now(), false)
		}
		return
	}
	breaker.success()
	switch result.Status {
	case "accepted":
		w.settle(ctx, req, "awaiting_callback", "", result.ExternalRef, time.Now(), false)
	case "rejected":
		w.settle(ctx, req, "failed", result.Detail, result.ExternalRef, time.Now(), false)
	default:
		w.settle(ctx, req, "succeeded", "", result.ExternalRef, time.Now(), false)
	}
}

func (w *fnoWorker) ingest(ctx context.Context, req fnoDueRequest, adapter FNOAdapter, breaker *circuitBreaker, payload map[string]any) {
	limit := 100
	if raw, ok := payload["limit"].(float64); ok && raw > 0 {
		limit = int(raw)
	}
	records, dropped, err := adapter.IngestUsageFeed(ctx, req.FNO, limit)
	if err != nil {
		var adapterErr *AdapterError
		retryable := errors.As(err, &adapterErr) && adapterErr.Retryable
		breaker.failure(time.Now(), w.cfg.BreakerThreshold, w.cfg.BreakerOpen)
		if retryable && int(req.Attempt) < w.cfg.MaxAttempts {
			w.settle(ctx, req, "queued", err.Error(), "", time.Now().Add(w.backoff(req.Attempt)), false)
			return
		}
		w.settle(ctx, req, "failed", err.Error(), "", time.Now(), false)
		return
	}
	breaker.success()
	stored := 0
	for _, record := range records {
		tag, err := w.pool.Exec(ctx,
			`INSERT INTO fno_usage_records
			     (carrier_event_id, fno_code, circuit_id, record_type, bytes_up, bytes_down,
			      duration_seconds, session_id, started_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			 ON CONFLICT (carrier_event_id) DO NOTHING`,
			record.CarrierEventID, record.FNO, record.CircuitID, record.RecordType,
			record.BytesUp, record.BytesDown, record.DurationSeconds, record.SessionID,
			record.StartedAt)
		if err != nil {
			w.settle(ctx, req, "queued", "store usage failed", "", time.Now().Add(w.backoff(req.Attempt)), false)
			return
		}
		stored += int(tag.RowsAffected())
	}
	detail := ""
	if dropped > 0 {
		detail = "dropped_batches"
	}
	w.settle(ctx, req, "succeeded", detail, "", time.Now(), false)
}
