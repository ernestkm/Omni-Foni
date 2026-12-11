package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
			writeJSONTest(w, map[string]string{"user_id": "u-1", "email": "a@x", "role": "admin", "tenant_id": "00000000-0000-4000-8000-00000000000a"})
		case "Bearer reseller":
			writeJSONTest(w, map[string]string{"user_id": "u-2", "email": "r@x", "role": "reseller", "tenant_id": "00000000-0000-4000-8000-00000000000b"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func doHTTP(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestChargingHTTPAllowances(t *testing.T) {
	truncate(t)
	acc := seed(t, 1000)
	h := NewHTTPHandler(pool, catClient, fakeIdentity(t).URL)

	if rec := doHTTP(t, h, "GET", "/allowances?account_id="+acc, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/allowances?account_id="+acc, "reseller", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}
	rec := doHTTP(t, h, "POST", "/allowances", "admin", map[string]any{
		"account_id": acc, "bucket_type": "data_bytes", "granted_units": 500, "priority": 5})
	if rec.Code != http.StatusCreated {
		t.Fatalf("grant %d: %s", rec.Code, rec.Body)
	}
	rec = doHTTP(t, h, "GET", "/allowances?account_id="+acc, "admin", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"data_bytes"`)) {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "POST", "/oob-cap", "admin", map[string]any{
		"account_id": acc, "cap_minor": 250}); rec.Code != http.StatusOK {
		t.Fatalf("oob cap %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "POST", "/allowances", "admin", map[string]any{
		"account_id": acc, "bucket_type": "bogus", "granted_units": 1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad bucket %d, want 400", rec.Code)
	}
}
