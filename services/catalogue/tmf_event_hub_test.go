package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

const tmfHubPath = tmfEventHubBase

func resetEventHub(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE tmf_event_outbox, tmf_event_subscriptions CASCADE`); err != nil {
		t.Fatal(err)
	}
}

func TestEventDeliveryOptions(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	opts, err := eventDeliveryOptions(get)
	if err != nil || opts.Interval != 0 || opts.Batch != 20 || opts.MaxAttempts != 5 {
		t.Fatalf("defaults = %+v, %v", opts, err)
	}
	env["CATALOGUE_EVENT_DELIVERY_INTERVAL"] = "30s"
	env["CATALOGUE_EVENT_DELIVERY_BATCH"] = "7"
	env["CATALOGUE_EVENT_MAX_ATTEMPTS"] = "3"
	opts, err = eventDeliveryOptions(get)
	if err != nil || opts.Interval != 30*time.Second || opts.Batch != 7 || opts.MaxAttempts != 3 {
		t.Fatalf("parsed = %+v, %v", opts, err)
	}
	for key, bad := range map[string]string{
		"CATALOGUE_EVENT_DELIVERY_INTERVAL": "-1s",
		"CATALOGUE_EVENT_DELIVERY_BATCH":    "0",
		"CATALOGUE_EVENT_MAX_ATTEMPTS":      "x",
	} {
		env["CATALOGUE_EVENT_DELIVERY_INTERVAL"] = "30s"
		env["CATALOGUE_EVENT_DELIVERY_BATCH"] = "7"
		env["CATALOGUE_EVENT_MAX_ATTEMPTS"] = "3"
		env[key] = bad
		if _, err := eventDeliveryOptions(get); err == nil {
			t.Fatalf("%s=%q accepted", key, bad)
		}
	}
}

func TestTMFEventSubscriptionLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	resetEventHub(t)
	body := `{"callback":"https://example.test/hook","eventTypes":["TroubleTicketCreateEvent"]}`

	assertTMFFailing(t, doTMF(t, h, "GET", tmfHubPath, "reseller", "", ""), http.StatusForbidden)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfHubPath, "admin", "", body), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfHubPath, "admin", "hub-bad-1",
		`{"callback":"not a url","eventTypes":["TroubleTicketCreateEvent"]}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfHubPath, "admin", "hub-bad-2",
		`{"callback":"https://example.test/hook","eventTypes":["NopeEvent"]}`), http.StatusBadRequest)

	w := doTMF(t, h, "POST", tmfHubPath, "admin", "hub-1", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	var sub tmfEventSubscription
	decodeTMF(t, w, &sub)
	if sub.Callback != "https://example.test/hook" || sub.State != "active" || sub.Type != "EventSubscription" {
		t.Fatalf("created = %+v", sub)
	}

	w = doTMF(t, h, "POST", tmfHubPath, "admin", "hub-1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d: %s", w.Code, w.Body.String())
	}
	var replayed tmfEventSubscription
	decodeTMF(t, w, &replayed)
	if replayed.ID != sub.ID {
		t.Fatalf("replay id = %s, want %s", replayed.ID, sub.ID)
	}
	assertTMFFailing(t, doTMF(t, h, "POST", tmfHubPath, "admin", "hub-1",
		`{"callback":"https://example.test/other","eventTypes":["TroubleTicketCreateEvent"]}`), http.StatusConflict)

	w = doTMF(t, h, "GET", tmfHubPath, "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "1" {
		t.Fatalf("list = %d count %q", w.Code, w.Header().Get("X-Total-Count"))
	}
	var listed []tmfEventSubscription
	decodeTMF(t, w, &listed)
	if len(listed) != 1 || listed[0].ID != sub.ID {
		t.Fatalf("listed = %+v", listed)
	}

	if w := doTMF(t, h, "GET", tmfHubPath+"/"+sub.ID, "admin", "", ""); w.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", w.Code, w.Body.String())
	}
	if w := doTMF(t, h, "DELETE", tmfHubPath+"/"+sub.ID, "admin", "", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", w.Code, w.Body.String())
	}
	w = doTMF(t, h, "GET", tmfHubPath+"/"+sub.ID, "admin", "", "")
	var deleted tmfEventSubscription
	decodeTMF(t, w, &deleted)
	if deleted.State != "deleted" {
		t.Fatalf("after delete = %+v", deleted)
	}
	assertTMFFailing(t, doTMF(t, h, "DELETE", tmfHubPath+"/"+sub.ID, "admin", "", ""), http.StatusNotFound)
}

type capturedEvent struct {
	EventType string `json:"eventType"`
	Event     struct {
		TroubleTicket struct {
			ID     string `json:"id"`
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"troubleTicket"`
	} `json:"event"`
}

// TestTMFEventDelivery: a ticket create and state change reach the callback
// once each and the outbox drains.
func TestTMFEventDelivery(t *testing.T) {
	h := newAssuranceHandler(t)
	resetEventHub(t)
	var mu sync.Mutex
	var got []capturedEvent
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev capturedEvent
		_ = json.NewDecoder(r.Body).Decode(&ev)
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer cb.Close()

	body := fmt.Sprintf(`{"callback":%q,"eventTypes":["TroubleTicketCreateEvent","TroubleTicketStateChangeEvent"]}`, cb.URL)
	if w := doTMF(t, h, "POST", tmfHubPath, "admin", "hub-deliver", body); w.Code != http.StatusCreated {
		t.Fatalf("subscribe = %d: %s", w.Code, w.Body.String())
	}
	groupID := newAlarmGroupForTicket(t, h, "hub-delivery")
	policy := createPolicyForTest(t, h, "Hub policy", 3600, 7200)
	ticket := createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Hub ticket", http.StatusCreated)

	opts := EventDeliveryOptions{Batch: 10, MaxAttempts: 3}
	if delivered, failed := RunEventDeliveryTick(context.Background(), pool, cb.Client(), opts); delivered != 1 || failed != 0 {
		t.Fatalf("first tick = %d delivered, %d failed", delivered, failed)
	}
	patchTicketForTest(t, h, ticket.TroubleTicketID, `{"state":"acknowledged"}`, http.StatusOK)
	if delivered, failed := RunEventDeliveryTick(context.Background(), pool, cb.Client(), opts); delivered != 1 || failed != 0 {
		t.Fatalf("second tick = %d delivered, %d failed", delivered, failed)
	}
	if delivered, failed := RunEventDeliveryTick(context.Background(), pool, cb.Client(), opts); delivered != 0 || failed != 0 {
		t.Fatalf("empty tick = %d delivered, %d failed", delivered, failed)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("callback received %d events, want 2", len(got))
	}
	if got[0].EventType != tmfEventTicketCreate || got[0].Event.TroubleTicket.ID != ticket.TroubleTicketID {
		t.Fatalf("first event = %+v", got[0])
	}
	if got[1].EventType != tmfEventTicketState || got[1].Event.TroubleTicket.State != "acknowledged" {
		t.Fatalf("second event = %+v", got[1])
	}
}

// TestTMFEventDeliveryRetriesThenFails: a failing callback is retried after its
// backoff and marked failed at the attempt limit.
func TestTMFEventDeliveryRetriesThenFails(t *testing.T) {
	h := newAssuranceHandler(t)
	resetEventHub(t)
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer cb.Close()

	body := fmt.Sprintf(`{"callback":%q,"eventTypes":["TroubleTicketCreateEvent"]}`, cb.URL)
	if w := doTMF(t, h, "POST", tmfHubPath, "admin", "hub-fail", body); w.Code != http.StatusCreated {
		t.Fatalf("subscribe = %d: %s", w.Code, w.Body.String())
	}
	groupID := newAlarmGroupForTicket(t, h, "hub-failure")
	policy := createPolicyForTest(t, h, "Hub failure policy", 3600, 7200)
	createTicketForTest(t, h, groupID, policy.SLAPolicyID, "Hub failure ticket", http.StatusCreated)

	opts := EventDeliveryOptions{Batch: 10, MaxAttempts: 2}
	if delivered, failed := RunEventDeliveryTick(context.Background(), pool, cb.Client(), opts); delivered != 0 || failed != 0 {
		t.Fatalf("first tick = %d delivered, %d failed; want a retry", delivered, failed)
	}
	var state string
	var attempts int
	if err := pool.QueryRow(context.Background(),
		`SELECT state, attempts FROM tmf_event_outbox`).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || attempts != 1 {
		t.Fatalf("after first tick = %s/%d, want pending/1", state, attempts)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE tmf_event_outbox SET next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	if delivered, failed := RunEventDeliveryTick(context.Background(), pool, cb.Client(), opts); delivered != 0 || failed != 1 {
		t.Fatalf("second tick = %d delivered, %d failed; want a failure", delivered, failed)
	}
	if err := pool.QueryRow(context.Background(),
		`SELECT state FROM tmf_event_outbox`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "failed" {
		t.Fatalf("final state = %s, want failed", state)
	}
}
