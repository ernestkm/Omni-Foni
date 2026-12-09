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

func newSBCHTTPHandler(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE change_events, barring_rules, trunk_limits, active_calls, auth_failures`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL), pool
}

func TestHTTPPolicyAuthAndCRUD(t *testing.T) {
	h, _ := newSBCHTTPHandler(t)

	if got := doJSON(t, h, "GET", "/barring-rules", "", "").Code; got != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", got)
	}
	if got := doJSON(t, h, "GET", "/trunk-limits", "reseller", "").Code; got != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", got)
	}

	// Barring rule create, then upsert onto the same (match_type, prefix).
	if w := doJSON(t, h, "POST", "/barring-rules", "admin",
		`{"match_type":"destination","prefix":"900","action":"deny"}`); w.Code != http.StatusOK {
		t.Fatalf("create barring = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/barring-rules", "admin",
		`{"match_type":"destination","prefix":"900","action":"allow"}`); w.Code != http.StatusOK {
		t.Fatalf("upsert barring = %d: %s", w.Code, w.Body.String())
	}
	w := doJSON(t, h, "GET", "/barring-rules", "admin", "")
	var rules struct {
		Rules []barringRuleJSON `json:"barring_rules"`
		Count int               `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rules); err != nil {
		t.Fatal(err)
	}
	if rules.Count != 1 || rules.Rules[0].MatchType != "destination" ||
		rules.Rules[0].Prefix != "900" || rules.Rules[0].Action != "allow" {
		t.Fatalf("rules = %+v", rules)
	}

	for _, body := range []string{
		`{"match_type":"domain","prefix":"900","action":"deny"}`,
		`{"match_type":"destination","prefix":"","action":"deny"}`,
		`{"match_type":"destination","prefix":"90a","action":"deny"}`,
		`{"match_type":"destination","prefix":"+","action":"deny"}`,
		`{"match_type":"destination","prefix":"+123456789012345678901","action":"deny"}`,
		`{"match_type":"destination","prefix":"900","action":"block"}`,
	} {
		if w := doJSON(t, h, "POST", "/barring-rules", "admin", body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid barring %s = %d, want 400", body, w.Code)
		}
	}

	// Trunk limit create and validation.
	if w := doJSON(t, h, "POST", "/trunk-limits", "admin",
		`{"trunk_id":"t1","max_calls":2}`); w.Code != http.StatusOK {
		t.Fatalf("create limit = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/trunk-limits", "admin",
		`{"trunk_id":"t1","max_calls":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero limit = %d, want 400", w.Code)
	}
	w = doJSON(t, h, "GET", "/trunk-limits", "admin", "")
	var limits struct {
		Limits []trunkLimitJSON `json:"trunk_limits"`
		Count  int              `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &limits); err != nil {
		t.Fatal(err)
	}
	if limits.Count != 1 || limits.Limits[0].TrunkID != "t1" ||
		limits.Limits[0].MaxCalls != 2 || limits.Limits[0].ActiveCalls != 0 {
		t.Fatalf("limits = %+v", limits)
	}

	// Deletes (and missing targets).
	if w := doJSON(t, h, "DELETE", "/barring-rules?match_type=destination&prefix=900", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete barring = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/barring-rules?match_type=destination&prefix=900", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing barring = %d, want 404", w.Code)
	}
	if w := doJSON(t, h, "DELETE", "/barring-rules?match_type=bogus&prefix=900", "admin", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("delete invalid barring = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "DELETE", "/trunk-limits/t1", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete limit = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/trunk-limits/t1", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing limit = %d, want 404", w.Code)
	}
}

// TestHTTPPolicyDrivesCallPath proves the facade writes the rows the playbook
// reads, including longest-prefix precedence.
func TestHTTPPolicyDrivesCallPath(t *testing.T) {
	s := startServer(t)
	h := NewHTTPHandler(s.pool, fakeIdentity(t).URL)

	steps := []string{
		`{"match_type":"destination","prefix":"900","action":"deny"}`,
		`{"match_type":"destination","prefix":"9001","action":"allow"}`,
	}
	for _, body := range steps {
		if w := doJSON(t, h, "POST", "/barring-rules", "admin", body); w.Code != http.StatusOK {
			t.Fatalf("put rule %s = %d: %s", body, w.Code, w.Body.String())
		}
	}
	if res := s.check("call-900", "cli", "900555", "t1", ""); res.Allowed || res.Reason != "barring_destination" {
		t.Fatalf("900555 = %+v, want barring_destination", res)
	}
	if res := s.check("call-9001", "cli", "9001234", "t1", ""); !res.Allowed {
		t.Fatalf("longest-prefix allow lost: %+v", res)
	}

	if w := doJSON(t, h, "POST", "/trunk-limits", "admin",
		`{"trunk_id":"t1","max_calls":1}`); w.Code != http.StatusOK {
		t.Fatalf("put limit = %d: %s", w.Code, w.Body.String())
	}
	if res := s.check("call-limit-2", "cli", "555", "t1", ""); res.Allowed || res.Reason != "trunk_limit_exceeded" {
		t.Fatalf("limit not enforced: %+v", res)
	}
}
