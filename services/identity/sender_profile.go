package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// SenderProfile is the internal, token-guarded read of a tenant's notification
// sender profile. Notifications is a separate bounded context, so it asks
// identity over HTTP instead of reading the identity database.
type SenderProfile struct {
	TenantID    string `json:"tenant_id"`
	FromAddress string `json:"from_address"`
	ReplyTo     string `json:"reply_to"`
}

func (s *IdentityServer) GetSenderProfile(w http.ResponseWriter, r *http.Request) {
	if s.internalToken == "" || subtle.ConstantTimeCompare(
		[]byte(r.Header.Get("X-Internal-Token")), []byte(s.internalToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	tenantID := r.URL.Query().Get("tenant_id")
	if !validUUID(tenantID) {
		http.Error(w, "tenant_id must be a UUID", http.StatusBadRequest)
		return
	}
	var profile SenderProfile
	err := s.pool.QueryRow(r.Context(),
		`SELECT tenant_id::text, from_address, reply_to
		 FROM notification_sender_profiles WHERE tenant_id = $1::uuid`, tenantID).
		Scan(&profile.TenantID, &profile.FromAddress, &profile.ReplyTo)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "no sender profile", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "read sender profile failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(profile)
}
