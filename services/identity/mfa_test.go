package main

import (
	"net/http"
	"testing"
	"time"
)

// rfcSecret is the base32 form of RFC 6238's ASCII seed
// "12345678901234567890".
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// TestTOTPRFCVectors checks the 6-digit code against the RFC 6238 SHA1
// vectors (their 8-digit values truncated to 6, which is the same modulo).
func TestTOTPRFCVectors(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	} {
		got, err := totpCode(rfcSecret, time.Unix(tc.unix, 0))
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("T=%d = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

// TestVerifyTOTPAcceptsAdjacentSteps: the current step and one on either side
// pass; two steps away does not.
func TestVerifyTOTPAcceptsAdjacentSteps(t *testing.T) {
	now := time.Unix(1234567890, 0)
	for _, delta := range []time.Duration{-totpPeriod, 0, totpPeriod} {
		code, err := totpCode(rfcSecret, now.Add(delta))
		if err != nil {
			t.Fatal(err)
		}
		if !verifyTOTP(rfcSecret, code, now) {
			t.Fatalf("code for step %s rejected", delta)
		}
	}
	code, _ := totpCode(rfcSecret, now.Add(2*totpPeriod))
	if verifyTOTP(rfcSecret, code, now) {
		t.Fatal("code two steps away accepted")
	}
}

// TestMFAEnrollmentAndLogin: a confirmed factor is required at login, a wrong
// code fails, the right one opens a session, and the password disables it.
func TestMFAEnrollmentAndLogin(t *testing.T) {
	h, _ := newServer(t)
	rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "mfa", "email": "root@mfa.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	var boot struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)
	tok := boot.SessionToken

	if rec := call(t, h, "GET", "/me/mfa", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	} else {
		var status mfaStatusJSON
		decode(t, rec, &status)
		if status.Enabled {
			t.Fatal("MFA enabled before enrollment")
		}
	}

	rec = call(t, h, "POST", "/me/mfa", tok, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("enroll %d: %s", rec.Code, rec.Body)
	}
	var enrolled struct {
		Secret string `json:"secret"`
		URI    string `json:"otpauth_uri"`
	}
	decode(t, rec, &enrolled)
	if enrolled.Secret == "" || enrolled.URI == "" {
		t.Fatalf("enrolled = %+v", enrolled)
	}

	code, err := totpCode(enrolled.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(t, h, "POST", "/me/mfa/confirm", tok, map[string]any{"code": "000000"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong code = %d, want 400", rec.Code)
	}
	if rec := call(t, h, "POST", "/me/mfa/confirm", tok, map[string]any{"code": code}); rec.Code != http.StatusOK {
		t.Fatalf("confirm %d: %s", rec.Code, rec.Body)
	}

	// Login now needs the code.
	rec = call(t, h, "POST", "/sessions", "", map[string]any{
		"email": "root@mfa.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("X-MFA-Required") != "1" {
		t.Fatalf("login without code = %d, header %q", rec.Code, rec.Header().Get("X-MFA-Required"))
	}
	rec = call(t, h, "POST", "/sessions", "", map[string]any{
		"email": "root@mfa.example", "password": "hunter2hunter2", "totp_code": "000000"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong code = %d, want 401", rec.Code)
	}
	rec = call(t, h, "POST", "/sessions", "", map[string]any{
		"email": "root@mfa.example", "password": "hunter2hunter2", "totp_code": code})
	if rec.Code != http.StatusOK {
		t.Fatalf("login with code = %d: %s", rec.Code, rec.Body)
	}

	if rec := call(t, h, "POST", "/me/mfa", tok, nil); rec.Code != http.StatusConflict {
		t.Fatalf("re-enroll = %d, want 409", rec.Code)
	}
	if rec := call(t, h, "DELETE", "/me/mfa", tok, map[string]any{"password": "wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disable with wrong password = %d, want 401", rec.Code)
	}
	if rec := call(t, h, "DELETE", "/me/mfa", tok, map[string]any{"password": "hunter2hunter2"}); rec.Code != http.StatusNoContent {
		t.Fatalf("disable = %d: %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "POST", "/sessions", "", map[string]any{
		"email": "root@mfa.example", "password": "hunter2hunter2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login after disable = %d: %s", rec.Code, rec.Body)
	}
}
