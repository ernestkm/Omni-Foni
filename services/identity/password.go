package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// minPasswordLen matches the bootstrap and user-creation rules; the upper
// bound is bcrypt's 72-byte input limit.
const (
	minPasswordLen = 8
	maxPasswordLen = 72
)

func validPassword(p string) bool {
	return len(p) >= minPasswordLen && len(p) <= maxPasswordLen
}

// bearerToken returns the session token of an authenticated request.
func bearerToken(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// ChangePassword is POST /me/password: the signed-in user proves the current
// password and sets a new one. Every other session of that user is revoked so
// a stolen token cannot outlive the change; the caller's own session stays.
func (s *IdentityServer) ChangePassword(w http.ResponseWriter, r *http.Request) {
	userID, _, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CurrentPassword == "" || !validPassword(req.NewPassword) {
		http.Error(w, "current_password and new_password(8..72) required", http.StatusBadRequest)
		return
	}
	var hash string
	if err := s.pool.QueryRow(r.Context(),
		`SELECT password_hash FROM users WHERE user_id = $1`, userID).Scan(&hash); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)) != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE user_id = $2`, string(newHash), userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`DELETE FROM sessions WHERE user_id = $1 AND token <> $2`, userID, bearerToken(r)); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ResetUserPassword is POST /users/{user_id}/password: an admin sets another
// user's password (the recovery path when nobody can sign in). All of the
// target's sessions are revoked. Unknown ids are 404, never 500.
func (s *IdentityServer) ResetUserPassword(w http.ResponseWriter, r *http.Request) {
	_, role, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !validPassword(req.NewPassword) {
		http.Error(w, "new_password(8..72) required", http.StatusBadRequest)
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer tx.Rollback(r.Context())
	tag, err := tx.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE user_id = $2`, string(newHash), r.PathValue("user_id"))
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`DELETE FROM sessions WHERE user_id = $1`, r.PathValue("user_id")); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
