package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pb "omnifoni/catalogue/gen/cataloguepb"
	"omnifoni/changeaudit"
	"omnifoni/observability"
)

func newChangeAuditHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE change_events, rates`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func doChangeAuditRequest(t *testing.T, h http.Handler, method, path, body, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer admin")
	req = req.WithContext(observability.WithRequestID(req.Context(), requestID))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func listCatalogueChanges(t *testing.T, h http.Handler, path string) ([]changeaudit.Event, int) {
	t.Helper()
	w := doJSON(t, h, "GET", path, "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list changes = %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Changes []changeaudit.Event `json:"changes"`
		Count   int                 `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Changes, body.Count
}

func TestCatalogueHTTPChangeAuditLifecycle(t *testing.T) {
	h := newChangeAuditHandler(t)
	for _, step := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/rates", `{"prefix":"2782","rate_per_sec":"0.010000"}`, http.StatusOK},
		{"POST", "/rates", `{"prefix":"2782","rate_per_sec":"0.020000"}`, http.StatusOK},
		{"DELETE", "/rates/2782", "", http.StatusNoContent},
		{"DELETE", "/rates/2782", "", http.StatusNotFound},
	} {
		if w := doChangeAuditRequest(t, h, step.method, step.path, step.body, "req-rate-http"); w.Code != step.want {
			t.Fatalf("%s %s = %d, want %d: %s", step.method, step.path, w.Code, step.want, w.Body.String())
		}
	}

	events, total := listCatalogueChanges(t, h, "/changes")
	if total != 3 || len(events) != 3 {
		t.Fatalf("events total=%d len=%d: %+v", total, len(events), events)
	}
	for i, action := range []string{"delete", "update", "create"} {
		event := events[i]
		if event.Action != action || event.EntityType != "rate" || event.EntityKey != "2782" ||
			event.ActorType != "user" || event.ActorID != "u-admin" || event.ActorEmail != "a@x" ||
			event.Source != "http" || event.RequestID != "req-rate-http" {
			t.Fatalf("event %d = %+v", i, event)
		}
	}
	if !strings.Contains(string(events[0].Before), "0.020000") || string(events[0].After) != "null" ||
		!strings.Contains(string(events[1].Before), "0.010000") || !strings.Contains(string(events[1].After), "0.020000") ||
		string(events[2].Before) != "null" || !strings.Contains(string(events[2].After), "0.010000") {
		t.Fatalf("payloads = %+v", events)
	}

	events, total = listCatalogueChanges(t, h, "/changes?entity_type=rate&action=update&actor_id=u-admin")
	if total != 1 || len(events) != 1 || events[0].Action != "update" {
		t.Fatalf("filtered = total %d %+v", total, events)
	}
	events, total = listCatalogueChanges(t, h, "/changes?offset=1&limit=1")
	if total != 3 || len(events) != 1 || events[0].Action != "update" {
		t.Fatalf("page = total %d %+v", total, events)
	}
	if w := doJSON(t, h, "GET", "/changes", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller changes = %d, want 403", w.Code)
	}
	if w := doJSON(t, h, "GET", "/changes?offset=-1", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("negative offset = %d, want 400", w.Code)
	}
}

func TestCatalogueGRPCChangeAudit(t *testing.T) {
	h := newChangeAuditHandler(t)
	server := NewServer(pool)
	ctx := observability.WithRequestID(context.Background(), "req-rate-grpc")
	for _, rate := range []string{"0.010000", "0.020000"} {
		if _, err := server.PutRate(ctx, &pb.PutRateRequest{Prefix: "2782", RatePerSec: rate}); err != nil {
			t.Fatal(err)
		}
	}
	events, total := listCatalogueChanges(t, h, "/changes?actor_id=grpc")
	if total != 2 || len(events) != 2 {
		t.Fatalf("events total=%d len=%d: %+v", total, len(events), events)
	}
	for i, action := range []string{"update", "create"} {
		if events[i].Action != action || events[i].ActorType != "system" ||
			events[i].ActorID != "grpc" || events[i].ActorEmail != "" ||
			events[i].Source != "grpc" || events[i].RequestID != "req-rate-grpc" {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
}

func TestCatalogueChangeAuditFailureRollsBackRate(t *testing.T) {
	newChangeAuditHandler(t)
	if _, err := pool.Exec(context.Background(), `CREATE OR REPLACE FUNCTION reject_change_event() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit rejected'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `CREATE TRIGGER reject_change_event
		BEFORE INSERT ON change_events FOR EACH ROW EXECUTE FUNCTION reject_change_event()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS reject_change_event ON change_events`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS reject_change_event()`)
	})
	if _, err := NewServer(pool).PutRate(context.Background(), &pb.PutRateRequest{Prefix: "2782", RatePerSec: "0.010000"}); err == nil {
		t.Fatal("PutRate succeeded with rejected audit")
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rates`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rate committed without audit: %d", count)
	}
}
