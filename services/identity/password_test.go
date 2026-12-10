package main

import (
	"net/http"
	"testing"
)

// login posts /sessions and returns the status and session token.
func login(t *testing.T, h http.Handler, email, password string) (int, string) {
	t.Helper()
	rec := call(t, h, "POST", "/sessions", "", map[string]any{"email": email, "password": password})
	var out struct {
		SessionToken string `json:"session_token"`
	}
	if rec.Code == http.StatusOK {
		decode(t, rec, &out)
	}
	return rec.Code, out.SessionToken
}

// TestChangePasswordRotatesHashAndRevokesOtherSessions: the current password is
// required, the new one must be valid, the other sessions die and the caller's
// own session survives.
func TestChangePasswordRotatesHashAndRevokesOtherSessions(t *testing.T) {
	h, _ := newServer(t)
	adminTok, _, _ := bootstrapPair(t, h, "pw")

	code, secondTok := login(t, h, "root@pw.example", "hunter2hunter2")
	if code != http.StatusOK || secondTok == "" {
		t.Fatalf("second login = %d, want a token", code)
	}

	if rec := call(t, h, "POST", "/me/password", "", map[string]any{
		"current_password": "hunter2hunter2", "new_password": "newpassword1"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", rec.Code)
	}
	if rec := call(t, h, "POST", "/me/password", adminTok, map[string]any{
		"current_password": "wrong", "new_password": "newpassword1"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current = %d, want 401", rec.Code)
	}
	if rec := call(t, h, "POST", "/me/password", adminTok, map[string]any{
		"current_password": "hunter2hunter2", "new_password": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("short new = %d, want 400", rec.Code)
	}
	if rec := call(t, h, "POST", "/me/password", adminTok, map[string]any{
		"current_password": "hunter2hunter2", "new_password": "newpassword1"}); rec.Code != http.StatusNoContent {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}

	if code, _ := login(t, h, "root@pw.example", "hunter2hunter2"); code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d, want 401", code)
	}
	if code, _ := login(t, h, "root@pw.example", "newpassword1"); code != http.StatusOK {
		t.Fatalf("new password login = %d, want 200", code)
	}
	if rec := call(t, h, "GET", "/me", secondTok, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other session = %d, want revoked 401", rec.Code)
	}
	if rec := call(t, h, "GET", "/me", adminTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("caller session = %d, want kept 200", rec.Code)
	}
}

// TestResetUserPasswordAdminOnly: only an admin resets, the target's sessions
// are revoked, unknown ids are 404 and short passwords are 400.
func TestResetUserPasswordAdminOnly(t *testing.T) {
	h, _ := newServer(t)
	adminTok, resTok, tenantID := bootstrapPair(t, h, "rp")
	rec := call(t, h, "POST", "/users", adminTok, map[string]any{
		"tenant_id": tenantID, "email": "target@rp.example", "password": "password123", "role": "user"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create target %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		UserID       string `json:"user_id"`
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &created)
	path := "/users/" + created.UserID + "/password"

	if rec := call(t, h, "POST", path, resTok, map[string]any{"new_password": "resetpass1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller reset = %d, want 403", rec.Code)
	}
	if rec := call(t, h, "POST", path, created.SessionToken, map[string]any{"new_password": "resetpass1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("user reset = %d, want 403", rec.Code)
	}
	if rec := call(t, h, "POST", path, adminTok, map[string]any{"new_password": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("short = %d, want 400", rec.Code)
	}
	if rec := call(t, h, "POST", "/users/00000000-0000-0000-0000-000000000000/password", adminTok,
		map[string]any{"new_password": "resetpass1"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown target = %d, want 404", rec.Code)
	}
	if rec := call(t, h, "POST", path, adminTok, map[string]any{"new_password": "resetpass1"}); rec.Code != http.StatusNoContent {
		t.Fatalf("admin reset = %d: %s", rec.Code, rec.Body)
	}

	if rec := call(t, h, "GET", "/me", created.SessionToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("target session = %d, want revoked 401", rec.Code)
	}
	if code, _ := login(t, h, "target@rp.example", "password123"); code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d, want 401", code)
	}
	if code, _ := login(t, h, "target@rp.example", "resetpass1"); code != http.StatusOK {
		t.Fatalf("new password login = %d, want 200", code)
	}
}
