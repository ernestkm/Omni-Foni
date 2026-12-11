package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
)

func md5hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sipSetup bootstraps an admin and one account to attach subscribers to.
func sipSetup(t *testing.T) (h http.Handler, adminToken, tenantID string) {
	t.Helper()
	h, _ = newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "sip", "email": "sip@tt.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		TenantID     string `json:"tenant_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	if rec := call(t, h, "POST", "/accounts", boot.SessionToken, map[string]any{
		"account_id": "acc-sip", "tenant_id": boot.TenantID}); rec.Code != http.StatusCreated {
		t.Fatalf("account %d: %s", rec.Code, rec.Body)
	}
	return h, boot.SessionToken, boot.TenantID
}

func TestSIPSubscriberLifecycle(t *testing.T) {
	h, token, _ := sipSetup(t)

	create := map[string]any{
		"account_id": "acc-sip", "username": "1001", "domain": "sip.example", "password": "secret123",
	}
	rec := call(t, h, "POST", "/sip-subscribers", token, create)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", rec.Code, rec.Body)
	}
	var sub sipSubscriberJSON
	decode(t, rec, &sub)
	if sub.Username != "1001" || sub.Domain != "sip.example" || !sub.Enabled || sub.AccountID != "acc-sip" {
		t.Fatalf("created: %+v", sub)
	}

	var ha1, ha1b string
	if err := pool.QueryRow(context.Background(),
		`SELECT ha1, ha1b FROM sip_subscribers WHERE subscriber_id = $1`, sub.SubscriberID).Scan(&ha1, &ha1b); err != nil {
		t.Fatal(err)
	}
	if want := md5hex("1001:sip.example:secret123"); ha1 != want {
		t.Fatalf("ha1 = %s, want %s", ha1, want)
	}
	if want := md5hex("1001@sip.example:sip.example:secret123"); ha1b != want {
		t.Fatalf("ha1b = %s, want %s", ha1b, want)
	}

	if rec := call(t, h, "POST", "/sip-subscribers", token, create); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate %d, want 409", rec.Code)
	}
	if rec := call(t, h, "POST", "/sip-subscribers", token, map[string]any{
		"account_id": "missing", "username": "1002", "domain": "sip.example", "password": "secret123"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown account %d, want 404", rec.Code)
	}
	if rec := call(t, h, "POST", "/sip-subscribers", token, map[string]any{
		"account_id": "acc-sip", "username": "1003", "domain": "sip.example", "password": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("short password %d, want 400", rec.Code)
	}

	rec = call(t, h, "GET", "/sip-subscribers?account_id=acc-sip", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	var list []sipSubscriberJSON
	decode(t, rec, &list)
	if len(list) != 1 || list[0].SubscriberID != sub.SubscriberID {
		t.Fatalf("list: %+v", list)
	}

	rec = call(t, h, "PATCH", "/sip-subscribers/"+strconv.FormatInt(sub.SubscriberID, 10), token, map[string]any{
		"password": "rotated123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch password %d: %s", rec.Code, rec.Body)
	}
	if err := pool.QueryRow(context.Background(),
		`SELECT ha1 FROM sip_subscribers WHERE subscriber_id = $1`, sub.SubscriberID).Scan(&ha1); err != nil {
		t.Fatal(err)
	}
	if want := md5hex("1001:sip.example:rotated123"); ha1 != want {
		t.Fatalf("rotated ha1 = %s, want %s", ha1, want)
	}

	if rec := call(t, h, "PATCH", "/sip-subscribers/"+strconv.FormatInt(sub.SubscriberID, 10), token, map[string]any{
		"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable %d: %s", rec.Code, rec.Body)
	}
	var visible int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM sip_subscribers_auth WHERE username = '1001'`).Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible != 0 {
		t.Fatalf("disabled subscriber is still in the auth view")
	}
	if rec := call(t, h, "PATCH", "/sip-subscribers/999999", token, map[string]any{
		"enabled": true}); rec.Code != http.StatusNotFound {
		t.Fatalf("patch unknown %d, want 404", rec.Code)
	}

	if rec := call(t, h, "DELETE", "/sip-subscribers/"+strconv.FormatInt(sub.SubscriberID, 10), token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d: %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "DELETE", "/sip-subscribers/"+strconv.FormatInt(sub.SubscriberID, 10), token, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete %d, want 404", rec.Code)
	}
}

func TestSIPSubscriberRequiresAdmin(t *testing.T) {
	h, admin, tenantID := sipSetup(t)
	rec := call(t, h, "POST", "/users", admin, map[string]any{
		"tenant_id": tenantID, "email": "plain@tt.example", "password": "password123", "role": "user"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &created)

	if rec := call(t, h, "GET", "/sip-subscribers", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := call(t, h, "GET", "/sip-subscribers", created.SessionToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user %d, want 403", rec.Code)
	}
}
