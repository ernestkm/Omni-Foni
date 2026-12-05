package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func fakeIdentity(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer admin":
			writeJSON(w, http.StatusOK, identityMe{UserID: "u-admin", Email: "a@x", Role: "admin"})
		case "Bearer reseller":
			writeJSON(w, http.StatusOK, identityMe{UserID: "u-res", Email: "r@x", Role: "reseller"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func doJSON(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHTTPRoutingAuthAndCRUD(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), dsn())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE rules, lcr_routes, trunks`); err != nil {
		t.Fatal(err)
	}

	ids := fakeIdentity(t)
	h := NewHTTPHandler(pool, ids.URL)

	if got := doJSON(t, h, "GET", "/routes", "", "").Code; got != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", got)
	}
	if got := doJSON(t, h, "GET", "/routes", "reseller", "").Code; got != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", got)
	}

	// Dial plan rule.
	if w := doJSON(t, h, "POST", "/routes", "admin", `{"prefix":"2782","trunk_id":"trunk-a"}`); w.Code != http.StatusOK {
		t.Fatalf("put rule = %d: %s", w.Code, w.Body.String())
	}
	w := doJSON(t, h, "GET", "/routes", "admin", "")
	var rules struct {
		Routes []ruleJSON `json:"routes"`
		Count  int        `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rules); err != nil {
		t.Fatal(err)
	}
	if rules.Count != 1 || rules.Routes[0].Prefix != "2782" || rules.Routes[0].TrunkID != "trunk-a" {
		t.Fatalf("routes = %+v", rules)
	}

	// Trunk then LCR candidate; the list must join the trunk state.
	if w := doJSON(t, h, "POST", "/trunks", "admin", `{"trunk_id":"trunk-a","enabled":true,"target_uri":"sip:gw-a:5060"}`); w.Code != http.StatusOK {
		t.Fatalf("put trunk = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/lcr", "admin", `{"prefix":"2782","trunk_id":"trunk-a","cost_per_sec":10}`); w.Code != http.StatusOK {
		t.Fatalf("put lcr = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/lcr", "admin", `{"prefix":"2782","trunk_id":"trunk-a","cost_per_sec":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero cost = %d, want 400", w.Code)
	}
	w = doJSON(t, h, "GET", "/lcr", "admin", "")
	var lcr struct {
		Routes []lcrJSON `json:"lcr_routes"`
		Count  int       `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &lcr); err != nil {
		t.Fatal(err)
	}
	if lcr.Count != 1 || !lcr.Routes[0].Enabled || lcr.Routes[0].TargetURI != "sip:gw-a:5060" || lcr.Routes[0].CostPerSec != 10 {
		t.Fatalf("lcr = %+v", lcr)
	}

	// Deletes.
	if w := doJSON(t, h, "DELETE", "/lcr?prefix=2782&trunk_id=trunk-a", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete lcr = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/routes/2782", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete rule = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/trunks/trunk-a", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete trunk = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/trunks/trunk-a", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing trunk = %d, want 404", w.Code)
	}
}
