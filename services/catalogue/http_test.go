package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeIdentity serves GET /me for the HTTP facade tests. Tokens encode the
// role: "admin" and "reseller" are known, anything else is unauthorized.
func fakeIdentity(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts" && r.Header.Get("Authorization") == "Bearer admin" {
			tenantID := r.URL.Query().Get("tenant_id")
			accounts := []map[string]string{}
			for _, account := range []struct{ id, tenant string }{
				{"acc-a", testTenantA}, {"acc-b", testTenantB},
			} {
				if account.tenant == tenantID {
					accounts = append(accounts, map[string]string{"account_id": account.id, "tenant_id": tenantID})
				}
			}
			writeJSON(w, http.StatusOK, accounts)
			return
		}
		if r.URL.Path == "/rica-verifications" {
			// Only the admin token reaches identity in these tests.
			if r.Header.Get("Authorization") != "Bearer admin" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			party := r.URL.Query().Get("party_id")
			status := r.URL.Query().Get("status")
			out := []map[string]any{}
			if status == "" || status == "verified" {
				switch party {
				case testPartyID:
					out = append(out, map[string]any{
						"rica_verification_id": "00000000-0000-4000-8000-0000000000c1",
						"status":               "verified",
						"expires_at":           time.Now().Add(24 * time.Hour).Format(time.RFC3339),
					})
				case testExpiredPartyID:
					out = append(out, map[string]any{
						"rica_verification_id": "00000000-0000-4000-8000-0000000000c2",
						"status":               "verified",
						"expires_at":           time.Now().Add(-time.Hour).Format(time.RFC3339),
					})
				}
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		if r.URL.Path != "/me" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer admin":
			writeJSON(w, http.StatusOK, identityMe{UserID: "u-admin", Email: "a@x", Role: "admin", TenantID: testTenantA})
		case "Bearer reseller":
			writeJSON(w, http.StatusOK, identityMe{UserID: "u-res", Email: "r@x", Role: "reseller", TenantID: testTenantB})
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

func TestHTTPRatesAuthAndCRUD(t *testing.T) {
	ids := fakeIdentity(t)
	h := NewHTTPHandler(pool, ids.URL)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `TRUNCATE rates`); err != nil {
		t.Fatal(err)
	}

	if got := doJSON(t, h, "GET", "/rates", "", "").Code; got != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", got)
	}
	if got := doJSON(t, h, "GET", "/rates", "reseller", "").Code; got != http.StatusForbidden {
		t.Fatalf("reseller = %d, want 403", got)
	}

	if w := doJSON(t, h, "POST", "/rates", "admin", `{"prefix":"2782","rate_per_sec":"0.010000"}`); w.Code != http.StatusOK {
		t.Fatalf("put = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/rates", "admin", `{"prefix":"27","rate_per_sec":"0.020000"}`); w.Code != http.StatusOK {
		t.Fatalf("put = %d: %s", w.Code, w.Body.String())
	}

	w := doJSON(t, h, "GET", "/rates?prefix=278", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Rates []rateJSON `json:"rates"`
		Count int        `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Rates[0].Prefix != "2782" || out.Rates[0].RatePerSec != "0.010000" {
		t.Fatalf("list = %+v", out)
	}

	if w := doJSON(t, h, "POST", "/rates", "admin", `{"prefix":"bad","rate_per_sec":"1"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid prefix = %d, want 400", w.Code)
	}
	if w := doJSON(t, h, "POST", "/rates", "admin", `{"prefix":"1","rate_per_sec":"0"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid rate = %d, want 400", w.Code)
	}

	if w := doJSON(t, h, "DELETE", "/rates/2782", "admin", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "DELETE", "/rates/2782", "admin", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing = %d, want 404", w.Code)
	}
}
