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
	if err != nil || opts.Interval != 0 || opts.Batch != 10 {
		t.Fatalf("defaults = %+v, %v; want disabled with batch 10", opts, err)
	}
	env["CATALOGUE_ORDER_WORKER_INTERVAL"] = "30s"
	env["CATALOGUE_ORDER_WORKER_BATCH"] = "5"
	opts, err = orderWorkerOptions(get)
	if err != nil || opts.Interval != 30*time.Second || opts.Batch != 5 {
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

	if n := RunOrderWorkerTick(context.Background(), pool, 10); n != 1 {
		t.Fatalf("tick attempted %d orders, want 1", n)
	}
	after := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID)
	if after.State != "completed" {
		t.Fatalf("worker order = %s, want completed", after.State)
	}
	if n := RunOrderWorkerTick(context.Background(), pool, 10); n != 0 {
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

	if n := RunOrderWorkerTick(context.Background(), pool, 1); n != 1 {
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

// TestOrderWorkerDoesNotRetryFailed: a failed order is not picked again; only
// an explicit retry moves it.
func TestOrderWorkerDoesNotRetryFailed(t *testing.T) {
	h := newOrderHandler(t)
	_, serviceSpecID, resourceSpecID := activeOfferingServiceAndResourceSpecs(t, h)
	resource := createInventoryRecord(t, h, "/resources",
		fmt.Sprintf(`{"name":"Reserved elsewhere","resource_specification_id":%q}`, resourceSpecID))
	resourceID := recordString(resource, "resource_id")
	patchInventoryRecord(t, h, "/resources/"+resourceID, `{"state":"reserved"}`, http.StatusOK)
	created := createTMFProductOrderForTest(t, h, "worker-fail",
		tmfProductOrderBody(t, testTenantA, "acc-a", serviceSpecID, "", resourceID), http.StatusCreated)

	if n := RunOrderWorkerTick(context.Background(), pool, 10); n != 1 {
		t.Fatalf("tick attempted %d orders, want 1", n)
	}
	if after := getTMFOrderForTest(t, h, testTMFProductOrderPath+"/"+created.ID); after.State != "failed" {
		t.Fatalf("worker order = %s, want failed", after.State)
	}
	var attempts int
	if err := pool.QueryRow(context.Background(),
		`SELECT attempt_count FROM service_orders WHERE customer_order_id = $1::uuid`, created.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if n := RunOrderWorkerTick(context.Background(), pool, 10); n != 0 {
		t.Fatalf("retry tick attempted %d orders, want 0", n)
	}
	var after int
	if err := pool.QueryRow(context.Background(),
		`SELECT attempt_count FROM service_orders WHERE customer_order_id = $1::uuid`, created.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != attempts {
		t.Fatalf("attempts moved from %d to %d on a failed order", attempts, after)
	}
}
