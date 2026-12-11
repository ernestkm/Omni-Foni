package main

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SIP subscriber credentials live here so the Kamailio edge can authenticate
// REGISTER/INVITE through auth_db. Only HA1 digests are stored.

type sipSubscriberJSON struct {
	SubscriberID int64     `json:"subscriber_id"`
	TenantID     string    `json:"tenant_id"`
	AccountID    string    `json:"account_id"`
	Username     string    `json:"username"`
	Domain       string    `json:"domain"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// sipHA1 computes the RFC 2617 digests Kamailio's auth_db consumes.
func sipHA1(username, domain, password string) (ha1, ha1b string) {
	a := md5.Sum([]byte(username + ":" + domain + ":" + password))
	b := md5.Sum([]byte(username + "@" + domain + ":" + domain + ":" + password))
	return hex.EncodeToString(a[:]), hex.EncodeToString(b[:])
}

func validSIPUserPart(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	return !strings.ContainsAny(v, " \t\r\n@:|/;\"<>")
}

func validSIPDomain(v string) bool {
	if v == "" || len(v) > 255 {
		return false
	}
	return !strings.ContainsAny(v, " \t\r\n@|/;\"<>")
}

func (s *IdentityServer) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	_, role, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

// CreateSIPSubscriber provisions one SIP endpoint credential for an account.
func (s *IdentityServer) CreateSIPSubscriber(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var req struct {
		AccountID string `json:"account_id"`
		Username  string `json:"username"`
		Domain    string `json:"domain"`
		Password  string `json:"password"`
		Enabled   *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if !validSIPUserPart(req.Username) || !validSIPDomain(req.Domain) {
		http.Error(w, "valid username and domain required", http.StatusBadRequest)
		return
	}
	if len(req.Password) < 8 || len(req.Password) > 72 {
		http.Error(w, "password must be 8-72 characters", http.StatusBadRequest)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	var tenantID string
	err := s.pool.QueryRow(r.Context(),
		`SELECT tenant_id::text FROM accounts WHERE account_id = $1`, req.AccountID).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	ha1, ha1b := sipHA1(req.Username, req.Domain, req.Password)
	var out sipSubscriberJSON
	err = s.pool.QueryRow(r.Context(),
		`INSERT INTO sip_subscribers (tenant_id, account_id, username, domain, ha1, ha1b, enabled)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7)
		 RETURNING subscriber_id, tenant_id::text, account_id, username, domain, enabled, created_at, updated_at`,
		tenantID, req.AccountID, req.Username, req.Domain, ha1, ha1b, enabled).
		Scan(&out.SubscriberID, &out.TenantID, &out.AccountID, &out.Username, &out.Domain,
			&out.Enabled, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			http.Error(w, "username already exists for that domain", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// ListSIPSubscribers lists credentials (never the digests), newest first.
func (s *IdentityServer) ListSIPSubscribers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	q := r.URL.Query()
	rows, err := s.pool.Query(r.Context(),
		`SELECT subscriber_id, tenant_id::text, account_id, username, domain, enabled, created_at, updated_at
		 FROM sip_subscribers
		 WHERE ($1 = '' OR account_id = $1)
		   AND ($2 = '' OR username = $2)
		   AND ($3 = '' OR domain = $3)
		 ORDER BY subscriber_id DESC`,
		q.Get("account_id"), q.Get("username"), q.Get("domain"))
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []sipSubscriberJSON{}
	for rows.Next() {
		var v sipSubscriberJSON
		if err := rows.Scan(&v.SubscriberID, &v.TenantID, &v.AccountID, &v.Username, &v.Domain,
			&v.Enabled, &v.CreatedAt, &v.UpdatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PatchSIPSubscriber changes the enabled flag and/or rotates the password.
func (s *IdentityServer) PatchSIPSubscriber(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("subscriber_id"), 10, 64)
	if err != nil {
		http.Error(w, "bad subscriber id", http.StatusBadRequest)
		return
	}
	var req struct {
		Enabled  *bool  `json:"enabled"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Enabled == nil && req.Password == "" {
		http.Error(w, "enabled or password required", http.StatusBadRequest)
		return
	}
	var username, domain string
	err = s.pool.QueryRow(r.Context(),
		`SELECT username, domain FROM sip_subscribers WHERE subscriber_id = $1`, id).
		Scan(&username, &domain)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	var ha1, ha1b any
	if req.Password != "" {
		if len(req.Password) < 8 || len(req.Password) > 72 {
			http.Error(w, "password must be 8-72 characters", http.StatusBadRequest)
			return
		}
		a, b := sipHA1(username, domain, req.Password)
		ha1, ha1b = a, b
	}
	var enabled any
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	var out sipSubscriberJSON
	err = s.pool.QueryRow(r.Context(),
		`UPDATE sip_subscribers
		 SET enabled = COALESCE($2::boolean, enabled),
		     ha1 = COALESCE($3::text, ha1),
		     ha1b = COALESCE($4::text, ha1b),
		     updated_at = now()
		 WHERE subscriber_id = $1
		 RETURNING subscriber_id, tenant_id::text, account_id, username, domain, enabled, created_at, updated_at`,
		id, enabled, ha1, ha1b).
		Scan(&out.SubscriberID, &out.TenantID, &out.AccountID, &out.Username, &out.Domain,
			&out.Enabled, &out.CreatedAt, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DeleteSIPSubscriber removes a credential; the edge rejects its next request.
func (s *IdentityServer) DeleteSIPSubscriber(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("subscriber_id"), 10, 64)
	if err != nil {
		http.Error(w, "bad subscriber id", http.StatusBadRequest)
		return
	}
	tag, err := s.pool.Exec(r.Context(), `DELETE FROM sip_subscribers WHERE subscriber_id = $1`, id)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
