package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"omnifoni/changeaudit"
	"omnifoni/observability"
	routingpb "omnifoni/routing/gen/routingpb"
)

func newRoutingChangeHandler(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE change_events, rules, lcr_routes, trunks`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL), pool
}

func doRoutingChangeRequest(t *testing.T, h http.Handler, method, path, body, requestID string) *httptest.ResponseRecorder {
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

func listRoutingChanges(t *testing.T, h http.Handler, path string) ([]changeaudit.Event, int) {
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

func TestRoutingHTTPChangeAuditLifecycle(t *testing.T) {
	h, _ := newRoutingChangeHandler(t)
	steps := []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/routes", `{"prefix":"2782","trunk_id":"trunk-a"}`, http.StatusOK},
		{"POST", "/routes", `{"prefix":"2782","trunk_id":"trunk-b"}`, http.StatusOK},
		{"DELETE", "/routes/2782", "", http.StatusNoContent},
		{"POST", "/lcr", `{"prefix":"2782","trunk_id":"trunk-a","cost_per_sec":10}`, http.StatusOK},
		{"POST", "/lcr", `{"prefix":"2782","trunk_id":"trunk-a","cost_per_sec":20}`, http.StatusOK},
		{"DELETE", "/lcr?prefix=2782&trunk_id=trunk-a", "", http.StatusNoContent},
		{"POST", "/trunks", `{"trunk_id":"trunk-a","enabled":true,"target_uri":"sip:gw-a:5060"}`, http.StatusOK},
		{"POST", "/trunks", `{"trunk_id":"trunk-a","enabled":false,"target_uri":"sip:gw-b:5060"}`, http.StatusOK},
		{"DELETE", "/trunks/trunk-a", "", http.StatusNoContent},
		{"DELETE", "/trunks/trunk-a", "", http.StatusNotFound},
	}
	for _, step := range steps {
		if w := doRoutingChangeRequest(t, h, step.method, step.path, step.body, "req-routing-http"); w.Code != step.want {
			t.Fatalf("%s %s = %d, want %d: %s", step.method, step.path, w.Code, step.want, w.Body.String())
		}
	}

	events, total := listRoutingChanges(t, h, "/changes")
	if total != 9 || len(events) != 9 {
		t.Fatalf("events total=%d len=%d: %+v", total, len(events), events)
	}
	for i, step := range []struct{ action, entity string }{
		{"delete", "trunk"}, {"update", "trunk"}, {"create", "trunk"},
		{"delete", "lcr_route"}, {"update", "lcr_route"}, {"create", "lcr_route"},
		{"delete", "route"}, {"update", "route"}, {"create", "route"},
	} {
		event := events[i]
		if event.Action != step.action || event.EntityType != step.entity ||
			event.ActorType != "user" || event.ActorID != "u-admin" || event.ActorEmail != "a@x" ||
			event.Source != "http" || event.RequestID != "req-routing-http" {
			t.Fatalf("event %d = %+v", i, event)
		}
	}
	if events[7].EntityKey != "2782" || !strings.Contains(string(events[7].Before), "trunk-a") ||
		!strings.Contains(string(events[7].After), "trunk-b") || events[4].EntityKey != "2782|trunk-a" ||
		!strings.Contains(string(events[4].After), "20") || events[1].EntityKey != "trunk-a" ||
		!strings.Contains(string(events[1].After), "false") {
		t.Fatalf("payloads = %+v", events)
	}

	events, total = listRoutingChanges(t, h, "/changes?entity_type=trunk&action=update&actor_id=u-admin")
	if total != 1 || len(events) != 1 || events[0].Action != "update" {
		t.Fatalf("filtered = total %d %+v", total, events)
	}
	events, total = listRoutingChanges(t, h, "/changes?offset=1&limit=1")
	if total != 9 || len(events) != 1 || events[0].Action != "update" || events[0].EntityType != "trunk" {
		t.Fatalf("page = total %d %+v", total, events)
	}
	if w := doJSON(t, h, "GET", "/changes", "reseller", ""); w.Code != http.StatusForbidden {
		t.Fatalf("reseller changes = %d, want 403", w.Code)
	}
}

func TestRoutingGRPCChangeAudit(t *testing.T) {
	_, pool := newRoutingChangeHandler(t)
	client := startServer(t)
	ctx := observability.WithRequestID(context.Background(), "req-routing-grpc")
	for _, trunkID := range []string{"trunk-a", "trunk-b"} {
		if _, err := client.PutRule(ctx, &routingpb.PutRuleRequest{Prefix: "2782", TrunkId: trunkID}); err != nil {
			t.Fatal(err)
		}
	}
	for _, cost := range []int64{10, 20} {
		if _, err := client.PutLcrRoute(ctx, &routingpb.PutLcrRouteRequest{Prefix: "2782", TrunkId: "trunk-a", CostPerSec: cost}); err != nil {
			t.Fatal(err)
		}
	}
	for _, enabled := range []bool{true, false} {
		if _, err := client.PutTrunk(ctx, &routingpb.PutTrunkRequest{TrunkId: "trunk-a", Enabled: enabled, TargetUri: "sip:gw-a:5060"}); err != nil {
			t.Fatal(err)
		}
	}

	// startServer uses its own pool; use the handler's pool only for this read.
	h := NewHTTPHandler(pool, fakeIdentity(t).URL)
	events, total := listRoutingChanges(t, h, "/changes?actor_id=grpc")
	if total != 6 || len(events) != 6 {
		t.Fatalf("events total=%d len=%d: %+v", total, len(events), events)
	}
	for i, action := range []string{"update", "create", "update", "create", "update", "create"} {
		if events[i].Action != action || events[i].ActorType != "system" ||
			events[i].ActorID != "grpc" || events[i].ActorEmail != "" ||
			events[i].Source != "grpc" || events[i].RequestID != "req-routing-grpc" {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
}

func TestRoutingChangeAuditFailureRollsBackRule(t *testing.T) {
	_, pool := newRoutingChangeHandler(t)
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
	if _, err := NewRoutingServer(pool).PutRule(context.Background(), &routingpb.PutRuleRequest{Prefix: "2782", TrunkId: "trunk-a"}); err == nil {
		t.Fatal("PutRule succeeded with rejected audit")
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rules`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rule committed without audit: %d", count)
	}
}
