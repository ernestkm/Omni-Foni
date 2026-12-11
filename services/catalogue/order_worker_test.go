package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestOrderWorkerOptions(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	opts, err := orderWorkerOptions(get)
	if err != nil || opts.Interval != 0 || opts.Batch != 10 ||
		opts.MaxAttempts != 3 || opts.RetryAfter != 5*time.Minute {
		t.Fatalf("defaults = %+v, %v; want disabled, batch 10, 3 attempts, 5m retry", opts, err)
	}
	env["CATALOGUE_ORDER_WORKER_INTERVAL"] = "30s"
	env["CATALOGUE_ORDER_WORKER_BATCH"] = "5"
	env["CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS"] = "7"
	env["CATALOGUE_ORDER_WORKER_RETRY_AFTER"] = "90s"
	opts, err = orderWorkerOptions(get)
	if err != nil || opts.Interval != 30*time.Second || opts.Batch != 5 ||
		opts.MaxAttempts != 7 || opts.RetryAfter != 90*time.Second {
		t.Fatalf("parsed = %+v, %v", opts, err)
	}
	for _, bad := range []string{"-1s", "abc"} {
		env["CATALOGUE_ORDER_WORKER_INTERVAL"] = bad
		if _, err := orderWorkerOptions(get); err == nil {
			t.Fatalf("interval %q accepted", bad)
		}
	}
	env["CATALOGUE_ORDER_WORKER_INTERVAL"] = "30s"
	env["CATALOGUE_ORDER_WORKER_BATCH"] = "0"
	if _, err := orderWorkerOptions(get); err == nil {
		t.Fatal("batch 0 accepted")
	}
	env["CATALOGUE_ORDER_WORKER_BATCH"] = "5"
	for _, bad := range []string{"0", "-2", "abc"} {
		env["CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS"] = bad
		if _, err := orderWorkerOptions(get); err == nil {
			t.Fatalf("max attempts %q accepted", bad)
		}
	}
	env["CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS"] = "3"
	for _, bad := range []string{"-1s", "abc"} {
		env["CATALOGUE_ORDER_WORKER_RETRY_AFTER"] = bad
		if _, err := orderWorkerOptions(get); err == nil {
			t.Fatalf("retry after %q accepted", bad)
		}
	}
	env["CATALOGUE_ORDER_WORKER_RETRY_AFTER"] = "0s"
	if _, err := orderWorkerOptions(get); err != nil {
		t.Fatalf("zero retry after rejected: %v", err)
	}
}

func workerOpts(batch, attempts int, retryAfter time.Duration) OrderWorkerOptions {
	return OrderWorkerOptions{Batch: batch, MaxAttempts: attempts, RetryAfter: retryAfter}
}

// TestOrderWorkerTickProvisionsAcknowledged: one tick provisions a pending
// order through the same path as the on-demand route, and the next tick finds
// nothing left.
func TestOrderWorkerTickProvisionsAcknowledged(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Worker resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	created := createTMFProductOrderForTest(t, h, "worker-1",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)
	if created.State != "acknowledged" {
		t.Fatalf("new order = %s, want acknowledged", created.State)
	}

	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 3, 0)); n != 1 {
		t.Fatalf("tick attempted %d orders, want 1", n)
	}
	after := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID)
	if after.State != "completed" {
		t.Fatalf("worker order = %s, want completed", after.State)
	}
	if attempts := orderAttempts(t, created.ID); attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 3, 0)); n != 0 {
		t.Fatalf("second tick attempted %d orders, want 0", n)
	}
}

// TestOrderWorkerTickHonoursBatch: one tick attempts at most batch orders.
func TestOrderWorkerTickHonoursBatch(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	first := createTMFProductOrderForTest(t, h, "worker-b1",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)
	second := createTMFProductOrderForTest(t, h, "worker-b2",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, ""), http.StatusCreated)

	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(1, 3, 0)); n != 1 {
		t.Fatalf("tick attempted %d orders, want 1", n)
	}
	states := []string{
		getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+first.ID).State,
		getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+second.ID).State,
	}
	completed, acknowledged := 0, 0
	for _, state := range states {
		switch state {
		case "completed":
			completed++
		case "acknowledged":
			acknowledged++
		}
	}
	if completed != 1 || acknowledged != 1 {
		t.Fatalf("states = %v, want one completed and one acknowledged", states)
	}
}

// TestOrderWorkerRetriesFailedUpToCap: a failed order is picked again until
// the attempt cap is reached, and a successful retry completes it.
func TestOrderWorkerRetriesFailedUpToCap(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Retry resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	created := createTMFProductOrderForTest(t, h, "worker-retry",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)

	// First attempt fails on the reserved resource.
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 2, 0)); n != 1 {
		t.Fatalf("first tick attempted %d orders, want 1", n)
	}
	if got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID).State; got != "failed" {
		t.Fatalf("order = %s, want failed", got)
	}
	if attempts := orderAttempts(t, created.ID); attempts != 1 {
		t.Fatalf("attempts after first failure = %d, want 1", attempts)
	}

	// Free the resource, as an operator would after fixing the inventory.
	if _, err := pool.Exec(context.Background(),
		`UPDATE resources SET state = 'available' WHERE resource_id = $1::uuid`, resourceID); err != nil {
		t.Fatal(err)
	}
	// Second tick retries and completes the order.
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 2, 0)); n != 1 {
		t.Fatalf("retry tick attempted %d orders, want 1", n)
	}
	if got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID).State; got != "completed" {
		t.Fatalf("order = %s, want completed", got)
	}
	if attempts := orderAttempts(t, created.ID); attempts != 2 {
		t.Fatalf("attempts after retry = %d, want 2", attempts)
	}
}

// TestOrderWorkerStopsAtAttemptCap: a deterministic failure stops after
// MaxAttempts instead of being retried on every tick.
func TestOrderWorkerStopsAtAttemptCap(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Capped resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	created := createTMFProductOrderForTest(t, h, "worker-cap",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)

	for attempt := 1; attempt <= 2; attempt++ {
		if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 2, 0)); n != 1 {
			t.Fatalf("attempt %d: tick attempted %d orders, want 1", attempt, n)
		}
		if got := orderAttempts(t, created.ID); got != attempt {
			t.Fatalf("attempts = %d, want %d", got, attempt)
		}
	}
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 2, 0)); n != 0 {
		t.Fatalf("tick past the cap attempted %d orders, want 0", n)
	}
	if got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID).State; got != "failed" {
		t.Fatalf("order = %s, want failed", got)
	}

	// An explicit retry is still allowed past the cap once the cause is fixed.
	if _, err := pool.Exec(context.Background(),
		`UPDATE resources SET state = 'available' WHERE resource_id = $1::uuid`, resourceID); err != nil {
		t.Fatal(err)
	}
	api := &httpAPI{pool: pool}
	if code, message := api.provisionOrderState(context.Background(), created.ID); code != http.StatusOK {
		t.Fatalf("manual retry = %d %q, want 200", code, message)
	}
	if got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID).State; got != "completed" {
		t.Fatalf("order after manual retry = %s, want completed", got)
	}
	if got := orderAttempts(t, created.ID); got != 3 {
		t.Fatalf("attempts after manual retry = %d, want 3", got)
	}
}

// TestOrderWorkerHonoursRetryAfter: a failed order is not retried until it has
// been failed for RetryAfter.
func TestOrderWorkerHonoursRetryAfter(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Backoff resource","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	created := createTMFProductOrderForTest(t, h, "worker-backoff",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)

	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 3, time.Hour)); n != 1 {
		t.Fatalf("first tick attempted %d orders, want 1", n)
	}
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 3, time.Hour)); n != 0 {
		t.Fatalf("early retry attempted %d orders, want 0", n)
	}
	// Age the order past the backoff window.
	if _, err := pool.Exec(context.Background(),
		`UPDATE customer_orders SET updated_at = now() - interval '2 hours'
		 WHERE customer_order_id = $1::uuid`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE resources SET state = 'available' WHERE resource_id = $1::uuid`, resourceID); err != nil {
		t.Fatal(err)
	}
	if n := RunOrderWorkerTick(context.Background(), pool, workerOpts(10, 3, time.Hour)); n != 1 {
		t.Fatalf("due retry attempted %d orders, want 1", n)
	}
	if got := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID).State; got != "completed" {
		t.Fatalf("order = %s, want completed", got)
	}
}

func orderAttempts(t *testing.T, orderID string) int {
	t.Helper()
	var attempts int
	if err := pool.QueryRow(context.Background(),
		`SELECT attempt_count FROM customer_orders WHERE customer_order_id = $1::uuid`, orderID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	return attempts
}
