package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// TOTP parameters (RFC 6238 defaults every authenticator app expects).
const (
	totpDigits = 6
	totpPeriod = 30 * time.Second
	totpSkew   = 1 // accept the previous and next step for clock drift
	mfaIssuer  = "Omni-Foni"
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newTOTPSecret returns 160 random bits, base32-encoded as RFC 4226 requires.
func newTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return totpEncoding.EncodeToString(b), nil
}

// totpCode computes the RFC 6238 code (HMAC-SHA1, 6 digits, 30 s) at t.
func totpCode(secret string, t time.Time) (string, error) {
	key, err := totpEncoding.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", err
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(t.Unix()/int64(totpPeriod/time.Second)))
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[offset])&0x7f)<<24 | uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 | uint32(sum[offset+3])
	return fmt.Sprintf("%06d", value%1000000), nil
}

// verifyTOTP accepts the code for the current step or one adjacent step.
func verifyTOTP(secret, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	for step := -totpSkew; step <= totpSkew; step++ {
		want, err := totpCode(secret, now.Add(time.Duration(step)*totpPeriod))
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

// otpauthURI is the enrollment URI authenticator apps scan.
func otpauthURI(email, secret string) string {
	label := url.PathEscape(mfaIssuer) + ":" + url.PathEscape(email)
	return fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=%d&period=%d",
		label, secret, url.QueryEscape(mfaIssuer), totpDigits, int(totpPeriod/time.Second))
}

// confirmedMFASecret returns the user's confirmed secret and whether MFA is
// enabled (an abandoned, unconfirmed enrollment is not).
func (s *IdentityServer) confirmedMFASecret(ctx context.Context, userID string) (string, bool, error) {
	var secret string
	err := s.pool.QueryRow(ctx,
		`SELECT secret FROM user_mfa WHERE user_id = $1 AND confirmed_at IS NOT NULL`, userID).Scan(&secret)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return secret, true, nil
}

type mfaStatusJSON struct {
	Enabled     bool       `json:"enabled"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
}

// GetMFA is GET /me/mfa: reports whether the caller has a confirmed factor.
func (s *IdentityServer) GetMFA(w http.ResponseWriter, r *http.Request) {
	userID, _, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var confirmed *time.Time
	err = s.pool.QueryRow(r.Context(),
		`SELECT confirmed_at FROM user_mfa WHERE user_id = $1`, userID).Scan(&confirmed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, mfaStatusJSON{Enabled: confirmed != nil, ConfirmedAt: confirmed})
}

// EnrollMFA is POST /me/mfa: creates or replaces an unconfirmed secret and
// returns it with the otpauth URI. A confirmed factor must be disabled first.
func (s *IdentityServer) EnrollMFA(w http.ResponseWriter, r *http.Request) {
	userID, _, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var confirmed *time.Time
	err = s.pool.QueryRow(r.Context(),
		`SELECT confirmed_at FROM user_mfa WHERE user_id = $1`, userID).Scan(&confirmed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.err500(r.Context(), w, err)
		return
	}
	if confirmed != nil {
		http.Error(w, "mfa already enabled", http.StatusConflict)
		return
	}
	secret, err := newTOTPSecret()
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := s.pool.Exec(r.Context(),
		`INSERT INTO user_mfa (user_id, secret) VALUES ($1, $2)
		 ON CONFLICT (user_id) DO UPDATE SET secret = EXCLUDED.secret, confirmed_at = NULL, updated_at = now()`,
		userID, secret); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	var email string
	if err := s.pool.QueryRow(r.Context(), `SELECT email FROM users WHERE user_id = $1`, userID).Scan(&email); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"secret": secret, "otpauth_uri": otpauthURI(email, secret)})
}

// ConfirmMFA is POST /me/mfa/confirm: proves the pending secret with one code.
func (s *IdentityServer) ConfirmMFA(w http.ResponseWriter, r *http.Request) {
	userID, _, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		http.Error(w, "code required", http.StatusBadRequest)
		return
	}
	var secret string
	var confirmed *time.Time
	err = s.pool.QueryRow(r.Context(),
		`SELECT secret, confirmed_at FROM user_mfa WHERE user_id = $1`, userID).Scan(&secret, &confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "no pending enrollment", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if !verifyTOTP(secret, req.Code, time.Now()) {
		http.Error(w, "invalid code", http.StatusBadRequest)
		return
	}
	if confirmed == nil {
		if _, err := s.pool.Exec(r.Context(),
			`UPDATE user_mfa SET confirmed_at = now(), updated_at = now() WHERE user_id = $1`, userID); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, mfaStatusJSON{Enabled: true})
}

// DisableMFA is DELETE /me/mfa: requires the account password, so a stolen
// session alone cannot remove the second factor.
func (s *IdentityServer) DisableMFA(w http.ResponseWriter, r *http.Request) {
	userID, _, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Password == "" {
		http.Error(w, "password required", http.StatusBadRequest)
		return
	}
	var hash string
	if err := s.pool.QueryRow(r.Context(),
		`SELECT password_hash FROM users WHERE user_id = $1`, userID).Scan(&hash); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if _, err := s.pool.Exec(r.Context(), `DELETE FROM user_mfa WHERE user_id = $1`, userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
