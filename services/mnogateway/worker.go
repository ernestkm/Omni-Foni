package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type WorkerConfig struct {
	Interval         time.Duration
	Batch            int
	MaxAttempts      int
	BackoffBase      time.Duration
	BackoffMax       time.Duration
	BreakerThreshold int
	BreakerOpen      time.Duration
}

func (c WorkerConfig) withDefaults() WorkerConfig {
	if c.Interval <= 0 {
		c.Interval = time.Second
	}
	if c.Batch <= 0 {
		c.Batch = 20
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 5
	}
	if c.BackoffBase <= 0 {
		c.BackoffBase = 2 * time.Second
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = 5 * time.Minute
	}
	if c.BreakerThreshold <= 0 {
		c.BreakerThreshold = 5
	}
	if c.BreakerOpen <= 0 {
		c.BreakerOpen = 30 * time.Second
	}
	return c
}

// circuitBreaker is process-local: it protects the carrier from a burst of
// requests while an adapter is failing, and lets a half-open probe through
// after the open window.
type circuitBreaker struct {
	failures  int
	openUntil time.Time
}

func (b *circuitBreaker) state(now time.Time) string {
	switch {
	case b.openUntil.IsZero():
		return "closed"
	case now.Before(b.openUntil):
		return "open"
	}
	return "half_open"
}

func (b *circuitBreaker) allow(now time.Time) bool { return !now.Before(b.openUntil) }

func (b *circuitBreaker) success() { b.failures, b.openUntil = 0, time.Time{} }

func (b *circuitBreaker) failure(now time.Time, threshold int, openFor time.Duration) {
	b.failures++
	if b.failures >= threshold {
		b.openUntil = now.Add(openFor)
		b.failures = 0
	}
}

type breakerSet struct {
	mu sync.Mutex
	m  map[string]*circuitBreaker
}

func newBreakerSet() *breakerSet { return &breakerSet{m: map[string]*circuitBreaker{}} }

func (s *breakerSet) get(mno string) *circuitBreaker {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.m[mno]
	if !ok {
		b = &circuitBreaker{}
		s.m[mno] = b
	}
	return b
}

func (s *breakerSet) states() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := map[string]string{}
	for mno, b := range s.m {
		out[mno] = b.state(now)
	}
	return out
}

type dueRequest struct {
	RequestID      string
	MNO            string
	Operation      string
	IdempotencyKey string
	SubjectID      string
	Payload        string
	Attempt        int32
}

type worker struct {
	pool     *pgxpool.Pool
	cfg      WorkerConfig
	registry *adapterRegistry
	breakers *breakerSet
}

func newWorker(pool *pgxpool.Pool, cfg WorkerConfig, registry *adapterRegistry, breakers *breakerSet) *worker {
	return &worker{pool: pool, cfg: cfg.withDefaults(), registry: registry, breakers: breakers}
}

func (w *worker) run(ctx context.Context) {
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

// claim marks due requests in flight. A crash after the claim leaves the row
// in_flight with an old next_attempt_at, so the same query picks it up again;
// the adapter call is idempotent by key.
func (w *worker) claim(ctx context.Context) ([]dueRequest, error) {
	rows, err := w.pool.Query(ctx, `
		WITH due AS (
		    SELECT request_id FROM mno_requests
		    WHERE state IN ('queued', 'in_flight') AND next_attempt_at <= now()
		    ORDER BY next_attempt_at, request_id
		    LIMIT $1
		    FOR UPDATE SKIP LOCKED
		)
		UPDATE mno_requests r
		SET state = 'in_flight', attempt_count = r.attempt_count + 1, updated_at = now()
		FROM due WHERE r.request_id = due.request_id
		RETURNING r.request_id::text, r.mno_code, r.operation, r.idempotency_key,
		          r.subject_id, r.payload::text, r.attempt_count`, w.cfg.Batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []dueRequest{}
	for rows.Next() {
		var d dueRequest
		if err := rows.Scan(&d.RequestID, &d.MNO, &d.Operation, &d.IdempotencyKey,
			&d.SubjectID, &d.Payload, &d.Attempt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (w *worker) tick(ctx context.Context) {
	due, err := w.claim(ctx)
	if err != nil {
		slog.Error("mno worker claim", "err", err)
		return
	}
	for _, req := range due {
		w.process(ctx, req)
	}
}

func (w *worker) backoff(attempt int32) time.Duration {
	d := w.cfg.BackoffBase
	for i := int32(1); i < attempt && d < w.cfg.BackoffMax; i++ {
		d *= 2
	}
	if d > w.cfg.BackoffMax {
		d = w.cfg.BackoffMax
	}
	return d
}

// settle writes the new state and its event in one transaction.
func (w *worker) settle(ctx context.Context, req dueRequest, state, reason, externalRef string, next time.Time, giveAttemptBack bool) {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		slog.Error("mno worker settle", "err", err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx,
		`UPDATE mno_requests SET state = $2, last_error = NULLIF($3, ''), external_ref = COALESCE($4, external_ref),
		     next_attempt_at = $5, updated_at = now(),
		     attempt_count = attempt_count - CASE WHEN $6 THEN 1 ELSE 0 END
		 WHERE request_id = $1::uuid`,
		req.RequestID, state, reason, externalRef, next, giveAttemptBack); err != nil {
		slog.Error("mno worker settle", "err", err)
		return
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO mno_request_events (request_id, from_state, to_state, reason, actor)
		 VALUES ($1::uuid, 'in_flight', $2, $3, 'worker')`,
		req.RequestID, state, reason); err != nil {
		slog.Error("mno worker event", "err", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Error("mno worker settle", "err", err)
	}
}

func (w *worker) process(ctx context.Context, req dueRequest) {
	adapter, ok := w.registry.get(req.MNO)
	if !ok {
		w.settle(ctx, req, "failed", "no enabled adapter for "+req.MNO, "", time.Now(), false)
		return
	}
	breaker := w.breakers.get(req.MNO)
	now := time.Now()
	if !breaker.allow(now) {
		// Leave it queued until the breaker half-opens; do not burn an attempt.
		w.settle(ctx, req, "queued", "circuit_open", "", breaker.openUntil, true)
		return
	}
	var payload map[string]any
	if req.Payload != "" {
		_ = json.Unmarshal([]byte(req.Payload), &payload)
	}
	result, err := invoke(ctx, adapter, OperationRequest{
		MNO: req.MNO, Operation: req.Operation, IdempotencyKey: req.IdempotencyKey,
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
