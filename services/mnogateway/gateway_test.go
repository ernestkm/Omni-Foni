package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	pb "omnifoni/mnogateway/gen/mnogatewaypb"
)

func dsn() string {
	if s := os.Getenv("MNOGATEWAY_DSN"); s != "" {
		return s
	}
	return "postgres://postgres:dev-only@localhost:5432/mnogateway"
}

var pool *pgxpool.Pool

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	pool, err = pgxpool.New(ctx, dsn())
	if err != nil {
		panic(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func reset(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE mno_request_events, mno_callbacks, mno_usage_records, mno_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE mno_adapters SET enabled = true, config = '{}'::jsonb`); err != nil {
		t.Fatal(err)
	}
}

func testRegistry(adapter MNOAdapter) *adapterRegistry {
	return &adapterRegistry{
		adapters: map[string]MNOAdapter{"mtn": adapter},
		kinds:    map[string]string{"mtn": "mock_sa_mno"},
		enabled:  map[string]bool{"mtn": true},
	}
}

func submit(t *testing.T, srv *gatewayServer, key, payload string) *pb.SubmitOperationResponse {
	t.Helper()
	resp, err := srv.SubmitOperation(context.Background(), &pb.SubmitOperationRequest{
		MnoCode: "mtn", Operation: "activate_subscriber", IdempotencyKey: key,
		SubjectId: "27821110000", PayloadJson: payload})
	if err != nil {
		t.Fatalf("submit %s: %v", key, err)
	}
	return resp
}

func requestState(t *testing.T, id string) (state string, attempts int, lastError string) {
	t.Helper()
	var last *string
	if err := pool.QueryRow(context.Background(),
		`SELECT state, attempt_count, last_error FROM mno_requests WHERE request_id = $1::uuid`, id).
		Scan(&state, &attempts, &last); err != nil {
		t.Fatal(err)
	}
	if last != nil {
		lastError = *last
	}
	return
}

func dueNow(t *testing.T, id string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE mno_requests SET next_attempt_at = now() WHERE request_id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
}

func fastWorker(adapter MNOAdapter, cfg WorkerConfig) (*worker, *breakerSet, *gatewayServer) {
	if cfg.Interval == 0 {
		cfg.Interval = time.Hour
	}
	cfg.Batch = 10
	reg := testRegistry(adapter)
	breakers := newBreakerSet()
	return newWorker(pool, cfg, reg, breakers), breakers, &gatewayServer{pool: pool, registry: reg, breakers: breakers}
}

func TestMockAdapterBehaviour(t *testing.T) {
	ctx := context.Background()
	a := newMockAdapter(mockConfig{FailAttempts: 1, RateLimitPerSecond: 2})
	req := OperationRequest{MNO: "mtn", Operation: "activate_subscriber", IdempotencyKey: "k"}
	if _, err := a.ActivateSubscriber(ctx, req); err == nil {
		t.Fatal("first attempt should fail")
	}
	if res, err := a.ActivateSubscriber(ctx, req); err != nil || res.Status != "completed" || res.ExternalRef == "" {
		t.Fatalf("second attempt = %+v, %v", res, err)
	}
	// Rate limit (two hits already used inside one second).
	if _, err := a.ActivateSubscriber(ctx, OperationRequest{MNO: "mtn", IdempotencyKey: "other"}); err == nil {
		t.Fatal("want rate limited")
	}

	async := newMockAdapter(mockConfig{CallbackDelayMS: 1})
	if res, _ := async.ActivateSubscriber(ctx, req); res.Status != "accepted" {
		t.Fatalf("async status = %q", res.Status)
	}

	drops := newMockAdapter(mockConfig{CDRBatchSize: 2, CDRDropEvery: 1})
	if recs, dropped, _ := drops.FetchUsageFeed(ctx, "mtn", 2); len(recs) != 0 || dropped != 1 {
		t.Fatalf("dropped batch = %d records, %d dropped", len(recs), dropped)
	}
	recs, dropped, _ := drops.FetchUsageFeed(ctx, "mtn", 2)
	if len(recs) != 2 || dropped != 0 || recs[0].CarrierEventID != "mtn-0" {
		t.Fatalf("recovered batch = %+v dropped=%d", recs, dropped)
	}

	raw, _ := json.Marshal(carrierCDRWire{CarrierEventID: "evt-1", MNO: "mtn", RecordType: "data",
		BytesDown: 42, StartedAtMS: 1700000000000})
	cdr, err := drops.ParseCarrierCdr(ctx, raw)
	if err != nil || cdr.CarrierEventID != "evt-1" || cdr.BytesDown != 42 {
		t.Fatalf("parse = %+v, %v", cdr, err)
	}
	if _, err := drops.ParseCarrierCdr(ctx, []byte("not json")); err == nil {
		t.Fatal("invalid cdr should fail")
	}
}

func TestSubmitDedupAndList(t *testing.T) {
	reset(t)
	_, _, srv := fastWorker(newMockAdapter(mockConfig{}), WorkerConfig{})
	first := submit(t, srv, "k1", `{"a":1}`)
	if first.Replayed {
		t.Fatal("first submit must not replay")
	}
	again := submit(t, srv, "k1", `{"a":1}`)
	if !again.Replayed || again.Operation.RequestId != first.Operation.RequestId {
		t.Fatalf("replay = %+v", again)
	}
	if _, err := srv.SubmitOperation(context.Background(), &pb.SubmitOperationRequest{
		MnoCode: "mtn", Operation: "activate_subscriber", IdempotencyKey: "k1", PayloadJson: `{"a":2}`}); err == nil {
		t.Fatal("changed payload should conflict")
	}
	if _, err := srv.SubmitOperation(context.Background(), &pb.SubmitOperationRequest{
		MnoCode: "unknown", Operation: "activate_subscriber", IdempotencyKey: "k2"}); err == nil {
		t.Fatal("unknown mno should fail")
	}
	if _, err := srv.SubmitOperation(context.Background(), &pb.SubmitOperationRequest{
		MnoCode: "mtn", Operation: "teleport", IdempotencyKey: "k3"}); err == nil {
		t.Fatal("unknown operation should fail")
	}

	submit(t, srv, "k1b", `{"a":3}`)
	list, err := srv.ListOperations(context.Background(), &pb.ListOperationsRequest{MnoCode: "mtn", Limit: 1})
	if err != nil || len(list.Operations) != 1 || list.NextCursor == "" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	page2, err := srv.ListOperations(context.Background(), &pb.ListOperationsRequest{MnoCode: "mtn", Limit: 1, Cursor: list.NextCursor})
	if err != nil || len(page2.Operations) != 1 || page2.Operations[0].RequestId == list.Operations[0].RequestId {
		t.Fatalf("page2 = %+v, %v", page2, err)
	}
}

func TestWorkerRetriesThenSucceeds(t *testing.T) {
	reset(t)
	w, _, srv := fastWorker(newMockAdapter(mockConfig{FailAttempts: 1}),
		WorkerConfig{MaxAttempts: 3, BackoffBase: time.Millisecond, BreakerThreshold: 5})
	op := submit(t, srv, "retry", `{}`).Operation
	w.tick(context.Background())
	state, attempts, last := requestState(t, op.RequestId)
	if state != "queued" || attempts != 1 || last == "" {
		t.Fatalf("after first tick: %s attempts=%d last=%q", state, attempts, last)
	}
	dueNow(t, op.RequestId)
	w.tick(context.Background())
	state, attempts, _ = requestState(t, op.RequestId)
	if state != "succeeded" || attempts != 2 {
		t.Fatalf("after retry: %s attempts=%d", state, attempts)
	}
	var events int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM mno_request_events WHERE request_id = $1::uuid`, op.RequestId).Scan(&events); err != nil || events < 3 {
		t.Fatalf("events = %d, %v", events, err)
	}
}

func TestWorkerDeadLettersAndBreaker(t *testing.T) {
	reset(t)
	w, _, srv := fastWorker(newMockAdapter(mockConfig{FailAttempts: 99}),
		WorkerConfig{MaxAttempts: 2, BackoffBase: time.Millisecond, BreakerThreshold: 1, BreakerOpen: time.Hour})
	one := submit(t, srv, "dead-1", `{}`).Operation
	dueNow(t, one.RequestId)
	w.tick(context.Background())
	if state, _, _ := requestState(t, one.RequestId); state != "queued" {
		t.Fatalf("first attempt state = %s", state)
	}
	// The breaker is open now; the next request is requeued without burning an
	// attempt.
	two := submit(t, srv, "dead-2", `{}`).Operation
	dueNow(t, two.RequestId)
	w.tick(context.Background())
	state, attempts, last := requestState(t, two.RequestId)
	if state != "queued" || attempts != 0 || last != "circuit_open" {
		t.Fatalf("breaker requeue: %s attempts=%d last=%q", state, attempts, last)
	}
}

func TestWorkerDeadLetter(t *testing.T) {
	reset(t)
	w, _, srv := fastWorker(newMockAdapter(mockConfig{FailAttempts: 99}),
		WorkerConfig{MaxAttempts: 2, BackoffBase: time.Millisecond, BreakerThreshold: 99})
	op := submit(t, srv, "dead", `{}`).Operation
	for i := 0; i < 2; i++ {
		dueNow(t, op.RequestId)
		w.tick(context.Background())
	}
	if state, _, _ := requestState(t, op.RequestId); state != "dead" {
		t.Fatalf("state = %s, want dead", state)
	}
}

func TestCallbackCompletesAsyncOperation(t *testing.T) {
	reset(t)
	w, _, srv := fastWorker(newMockAdapter(mockConfig{CallbackDelayMS: 1}), WorkerConfig{})
	op := submit(t, srv, "async", `{}`).Operation
	w.tick(context.Background())
	state, _, _ := requestState(t, op.RequestId)
	if state != "awaiting_callback" {
		t.Fatalf("state = %s, want awaiting_callback", state)
	}
	op, _ = srv.GetOperation(context.Background(), &pb.GetOperationRequest{RequestId: op.RequestId})
	callback := func() *pb.IngestCallbackResponse {
		resp, err := srv.IngestCallback(context.Background(), &pb.IngestCallbackRequest{
			MnoCode: "mtn", ExternalRef: op.ExternalRef, Status: "completed"})
		if err != nil {
			t.Fatalf("callback: %v", err)
		}
		return resp
	}
	if resp := callback(); resp.Duplicate || resp.Operation.State != "succeeded" {
		t.Fatalf("callback = %+v", resp)
	}
	if resp := callback(); !resp.Duplicate || resp.Operation.State != "succeeded" {
		t.Fatalf("duplicate callback = %+v", resp)
	}
}

func TestFetchUsageDedups(t *testing.T) {
	reset(t)
	adapter := newMockAdapter(mockConfig{CDRBatchSize: 5, CDRDropEvery: 1})
	_, _, srv := fastWorker(adapter, WorkerConfig{})
	ctx := context.Background()
	first, err := srv.FetchUsage(ctx, &pb.FetchUsageRequest{MnoCode: "mtn", Limit: 5})
	if err != nil || len(first.Records) != 0 || first.DroppedBatches != 1 {
		t.Fatalf("dropped fetch = %+v, %v", first, err)
	}
	if second, err := srv.FetchUsage(ctx, &pb.FetchUsageRequest{MnoCode: "mtn", Limit: 5}); err != nil || len(second.Records) != 5 {
		t.Fatalf("recovered fetch = %+v, %v", second, err)
	}
	// The carrier re-delivers the same batch: ingestion must dedup by event id.
	adapter.mu.Lock()
	adapter.cursor["mtn"] = 0
	adapter.dropped[0] = true
	adapter.mu.Unlock()
	if replay, err := srv.FetchUsage(ctx, &pb.FetchUsageRequest{MnoCode: "mtn", Limit: 5}); err != nil || len(replay.Records) != 5 {
		t.Fatalf("replayed fetch = %+v, %v", replay, err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mno_usage_records`).Scan(&count); err != nil || count != 5 {
		t.Fatalf("deduped rows = %d, %v", count, err)
	}
}
