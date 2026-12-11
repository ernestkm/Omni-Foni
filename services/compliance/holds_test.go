package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// testStores opens the dev server's databases and clears this test's holds.
func testStores(t *testing.T) map[string]*pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("COMPLIANCE_TEST_DSN")
	if dsn == "" {
		dsn = "postgres://postgres:dev-only@localhost:5432/postgres"
	}
	ctx := context.Background()
	stores := map[string]*pgxpool.Pool{}
	for _, name := range strings.Split(DefaultDatabases, ",") {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.Database = name
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		stores[name] = pool
		if _, err := pool.Exec(ctx, `DELETE FROM legal_holds WHERE reference LIKE 'test-%'`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	t.Cleanup(func() {
		for _, pool := range stores {
			_, _ = pool.Exec(ctx, `DELETE FROM legal_holds WHERE reference LIKE 'test-%'`)
			pool.Close()
		}
	})
	return stores
}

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

func doHold(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

type holdList struct {
	Holds []holdGroup `json:"holds"`
	Count int         `json:"count"`
}

func TestHoldsAuthAndValidation(t *testing.T) {
	stores := testStores(t)
	h := NewHoldsHandler(stores, fakeIdentity(t).URL)

	if rec := doHold(t, h, "GET", "/legal-holds", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", rec.Code)
	}
	if rec := doHold(t, h, "GET", "/legal-holds", "reseller", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", rec.Code)
	}
	for _, body := range []string{
		`not json`,
		`{"class_id":"identity","reference":"test-x"}`,
		`{"class_id":"","reference":"test-x","reason":"r"}`,
	} {
		if rec := doHold(t, h, "POST", "/legal-holds", "admin", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", body, rec.Code)
		}
	}
}

func TestHoldsLifecycleAcrossDatabases(t *testing.T) {
	stores := testStores(t)
	h := NewHoldsHandler(stores, fakeIdentity(t).URL)

	rec := doHold(t, h, "POST", "/legal-holds", "admin",
		`{"class_id":"identity","reference":"test-case-1","reason":"litigation"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		Databases []databaseResult `json:"databases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.Databases) != len(stores) {
		t.Fatalf("created in %d databases, want %d", len(created.Databases), len(stores))
	}
	for _, result := range created.Databases {
		if result.Error != "" || result.Affected != 1 {
			t.Fatalf("%s = %+v, want one inserted row", result.Database, result)
		}
	}

	// Replay: an active hold with that reference already exists everywhere.
	rec = doHold(t, h, "POST", "/legal-holds", "admin",
		`{"class_id":"identity","reference":"test-case-1","reason":"litigation"}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	for _, result := range created.Databases {
		if result.Affected != 0 {
			t.Fatalf("%s replayed %d rows", result.Database, result.Affected)
		}
	}

	rec = doHold(t, h, "GET", "/legal-holds?reference=test-case-1&active=true", "admin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var listed holdList
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 1 || listed.Holds[0].Reference != "test-case-1" || listed.Holds[0].ReleasedAt != nil ||
		len(listed.Holds[0].Databases) != len(stores) {
		t.Fatalf("listed = %+v", listed)
	}

	rec = doHold(t, h, "POST", "/legal-holds/test-case-1/release", "admin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d: %s", rec.Code, rec.Body)
	}
	var released struct {
		Databases []databaseResult `json:"databases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &released); err != nil {
		t.Fatal(err)
	}
	for _, result := range released.Databases {
		if result.Error != "" || result.Affected != 1 {
			t.Fatalf("%s = %+v, want one released row", result.Database, result)
		}
	}

	rec = doHold(t, h, "GET", "/legal-holds?reference=test-case-1&active=true", "admin", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 0 {
		t.Fatalf("active after release = %+v", listed)
	}
	// A released reference can be held again.
	rec = doHold(t, h, "POST", "/legal-holds", "admin",
		`{"class_id":"identity","reference":"test-case-1","reason":"second case"}`)
	if !strings.Contains(rec.Body.String(), `"affected":1`) {
		t.Fatalf("re-hold = %d: %s", rec.Code, rec.Body)
	}
}
