package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInternalSenderProfile(t *testing.T) {
	_, _ = newServer(t) // truncates the identity tables
	id := NewIdentityServer(pool)
	id.internalToken = "internal-secret"
	mux := http.NewServeMux()
	registerIdentityRoutes(mux, id)

	var tenantID string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tenants(name) VALUES ('sender-profile-test') RETURNING tenant_id::text`).
		Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO notification_sender_profiles(tenant_id, from_address, reply_to)
		 VALUES ($1::uuid, 'noreply@tenant.test', 'reply@tenant.test')`, tenantID); err != nil {
		t.Fatal(err)
	}

	get := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/internal/sender-profile?tenant_id="+tenantID, nil)
		if token != "" {
			req.Header.Set("X-Internal-Token", token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token %d, want 401", rec.Code)
	}
	if rec := get("wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token %d, want 401", rec.Code)
	}
	rec := get("internal-secret")
	if rec.Code != http.StatusOK {
		t.Fatalf("profile %d: %s", rec.Code, rec.Body)
	}
	var profile SenderProfile
	if err := json.Unmarshal(rec.Body.Bytes(), &profile); err != nil {
		t.Fatal(err)
	}
	if profile.FromAddress != "noreply@tenant.test" || profile.ReplyTo != "reply@tenant.test" {
		t.Fatalf("profile = %+v", profile)
	}

	var otherTenant string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tenants(name) VALUES ('sender-profile-empty') RETURNING tenant_id::text`).
		Scan(&otherTenant); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/internal/sender-profile?tenant_id="+otherTenant, nil)
	req.Header.Set("X-Internal-Token", "internal-secret")
	empty := httptest.NewRecorder()
	mux.ServeHTTP(empty, req)
	if empty.Code != http.StatusNotFound {
		t.Fatalf("no profile %d, want 404", empty.Code)
	}
}
