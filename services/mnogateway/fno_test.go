package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func testFNORegistry(adapter FNOAdapter) *fnoRegistry {
	return &fnoRegistry{
		adapters: map[string]FNOAdapter{"openserve": adapter},
		kinds:    map[string]string{"openserve": "mock_sa_fno"},
		enabled:  map[string]bool{"openserve": true},
	}
}

func resetFNO(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE fno_request_events, fno_usage_records, fno_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE fno_adapters SET enabled = true, config = '{}'::jsonb`); err != nil {
		t.Fatal(err)
	}
}

func TestMockFNOAdapterBehaviour(t *testing.T) {
	ctx := context.Background()
	a := newMockFNOAdapter(mockConfig{FailAttempts: 1})
	req := FNOOperationRequest{FNO: "openserve", Operation: "provision_service", IdempotencyKey: "k"}
	if _, err := a.ProvisionService(ctx, req); err == nil {
		t.Fatal("first attempt should fail")
	}
	if res, err := a.ProvisionService(ctx, req); err != nil || res.Status != "completed" || res.ExternalRef == "" {
		t.Fatalf("second attempt = %+v, %v", res, err)
	}

	async := newMockFNOAdapter(mockConfig{CallbackDelayMS: 1})
	if res, _ := async.ReserveLine(ctx, req); res.Status != "accepted" {
		t.Fatalf("async status = %q", res.Status)
	}

	drops := newMockFNOAdapter(mockConfig{CDRBatchSize: 2, CDRDropEvery: 1})
	if recs, dropped, _ := drops.IngestUsageFeed(ctx, "openserve", 2); len(recs) != 0 || dropped != 1 {
		t.Fatalf("dropped batch = %d records, %d dropped", len(recs), dropped)
	}
	recs, dropped, _ := drops.IngestUsageFeed(ctx, "openserve", 2)
	if len(recs) != 2 || dropped != 0 || recs[0].RecordType != "ipdr" || recs[0].CircuitID == "" {
		t.Fatalf("recovered batch = %+v dropped=%d", recs, dropped)
	}
}

func TestFNOHTTPOperations(t *testing.T) {
	resetFNO(t)
	h := NewHTTPHandler(pool, testRegistry(newMockAdapter(mockConfig{})),
		testFNORegistry(newMockFNOAdapter(mockConfig{})), newBreakerSet(), fakeIdentity(t).URL)

	if rec := doHTTP(t, h, "GET", "/fno-operations", "", nil); rec.Code != 401 {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/fno-operations", "reseller", nil); rec.Code != 403 {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}
	body := map[string]any{
		"fno_code": "openserve", "operation": "reserve_line", "idempotency_key": "fno-http-1",
		"subject_id": "OS-12345", "payload_json": `{"premises":"1 Main Street"}`,
	}
	rec := doHTTP(t, h, "POST", "/fno-operations", "admin", body)
	if rec.Code != 201 {
		t.Fatalf("submit %d: %s", rec.Code, rec.Body)
	}
	var submitted fnoSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &submitted); err != nil || submitted.Operation.RequestID == "" {
		t.Fatalf("submit body = %s, %v", rec.Body, err)
	}
	if submitted.Replayed {
		t.Fatal("first submit must not replay")
	}
	rec = doHTTP(t, h, "POST", "/fno-operations", "admin", body)
	if rec.Code != 200 {
		t.Fatalf("replay %d: %s", rec.Code, rec.Body)
	}
	var replayed fnoSubmitResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &replayed)
	if !replayed.Replayed || replayed.Operation.RequestID != submitted.Operation.RequestID {
		t.Fatalf("replay = %+v", replayed)
	}
	if rec := doHTTP(t, h, "POST", "/fno-operations", "admin", map[string]any{
		"fno_code": "openserve", "operation": "reserve_line", "idempotency_key": "fno-http-1",
		"payload_json": `{"premises":"2 Main Street"}`}); rec.Code != 409 {
		t.Fatalf("changed payload %d, want 409", rec.Code)
	}
	if rec := doHTTP(t, h, "POST", "/fno-operations", "admin", map[string]any{
		"fno_code": "openserve", "operation": "teleport", "idempotency_key": "fno-http-2"}); rec.Code != 400 {
		t.Fatalf("bad operation %d, want 400", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/fno-operations?fno_code=openserve&limit=1", "admin", nil); rec.Code != 200 {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/fno-operations/"+submitted.Operation.RequestID, "admin", nil); rec.Code != 200 {
		t.Fatalf("get %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/fno-adapters", "admin", nil); rec.Code != 200 {
		t.Fatalf("adapters %d: %s", rec.Code, rec.Body)
	}
}

func TestFNOWorkerProvisionsAndIngests(t *testing.T) {
	resetFNO(t)
	reg := testFNORegistry(newMockFNOAdapter(mockConfig{CDRBatchSize: 2}))
	breakers := newBreakerSet()
	worker := newFNOWorker(pool, WorkerConfig{Interval: time.Hour, MaxAttempts: 3}, reg, breakers)
	h := NewHTTPHandler(pool, testRegistry(newMockAdapter(mockConfig{})), reg, breakers, fakeIdentity(t).URL)

	rec := doHTTP(t, h, "POST", "/fno-operations", "admin", map[string]any{
		"fno_code": "openserve", "operation": "provision_service", "idempotency_key": "fno-work-1",
		"subject_id": "OS-1"})
	if rec.Code != 201 {
		t.Fatalf("submit %d: %s", rec.Code, rec.Body)
	}
	rec = doHTTP(t, h, "POST", "/fno-operations", "admin", map[string]any{
		"fno_code": "openserve", "operation": "ingest_usage_feed", "idempotency_key": "fno-work-2",
		"payload_json": `{"limit":2}`})
	if rec.Code != 201 {
		t.Fatalf("usage submit %d: %s", rec.Code, rec.Body)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE fno_requests SET next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	worker.tick(context.Background())

	rows, err := pool.Query(context.Background(),
		`SELECT operation, state FROM fno_requests ORDER BY operation`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var op, state string
		if err := rows.Scan(&op, &state); err != nil {
			t.Fatal(err)
		}
		got[op] = state
	}
	if got["provision_service"] != "succeeded" || got["ingest_usage_feed"] != "succeeded" {
		t.Fatalf("states = %v", got)
	}
	var usage int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM fno_usage_records`).Scan(&usage); err != nil || usage != 2 {
		t.Fatalf("usage rows = %d, %v", usage, err)
	}
}
