package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The HTTP facade exists for the operator console, which cannot speak gRPC.
// Dial plan, LCR candidates and trunks are global (not tenant scoped), so
// every route here is admin-only and the token is checked against identity.

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

type httpAPI struct {
	pool         *pgxpool.Pool
	identityBase string
	client       *http.Client
}

func NewHTTPHandler(pool *pgxpool.Pool, identityBase string) http.Handler {
	a := &httpAPI{
		pool:         pool,
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /routes", a.listRules)
	mux.HandleFunc("POST /routes", a.putRule)
	mux.HandleFunc("DELETE /routes/{prefix}", a.deleteRule)

	mux.HandleFunc("GET /lcr", a.listLCR)
	mux.HandleFunc("POST /lcr", a.putLCR)
	mux.HandleFunc("DELETE /lcr", a.deleteLCR)

	mux.HandleFunc("GET /trunks", a.listTrunks)
	mux.HandleFunc("POST /trunks", a.putTrunk)
	mux.HandleFunc("DELETE /trunks/{trunk_id}", a.deleteTrunk)
	return mux
}

func (a *httpAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	token := strings.TrimSpace(strings.TrimPrefix(h, prefix))
	if token == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	req.Header.Set("Authorization", prefix+token)
	resp, err := a.client.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	if me.Role != "admin" {
		writeErr(w, http.StatusForbidden, "admin role required")
		return false
	}
	return true
}

type ruleJSON struct {
	Prefix    string    `json:"prefix"`
	TrunkID   string    `json:"trunk_id"`
	CreatedAt time.Time `json:"created_at"`
}

type lcrJSON struct {
	Prefix     string `json:"prefix"`
	TrunkID    string `json:"trunk_id"`
	CostPerSec int64  `json:"cost_per_sec"`
	Enabled    bool   `json:"enabled"`
	TargetURI  string `json:"target_uri"`
}

type trunkJSON struct {
	TrunkID   string    `json:"trunk_id"`
	Enabled   bool      `json:"enabled"`
	TargetURI string    `json:"target_uri"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (a *httpAPI) listRules(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	limit := queryLimit(r.URL.Query().Get("limit"), 500, 2000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT prefix, trunk_id, created_at FROM rules ORDER BY prefix LIMIT $1`, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list routes failed")
		return
	}
	defer rows.Close()
	out := make([]ruleJSON, 0, limit)
	for rows.Next() {
		var v ruleJSON
		if err := rows.Scan(&v.Prefix, &v.TrunkID, &v.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list routes failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list routes failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"routes": out, "count": len(out)})
}

func (a *httpAPI) putRule(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var body struct {
		Prefix  string `json:"prefix"`
		TrunkID string `json:"trunk_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Prefix = strings.TrimSpace(body.Prefix)
	body.TrunkID = strings.TrimSpace(body.TrunkID)
	if !validPrefix(body.Prefix) {
		writeErr(w, http.StatusBadRequest, "prefix must be 1-20 digits or +digits")
		return
	}
	if body.TrunkID == "" {
		writeErr(w, http.StatusBadRequest, "trunk_id required")
		return
	}
	if _, err := a.pool.Exec(r.Context(),
		`INSERT INTO rules (prefix, trunk_id) VALUES ($1, $2)
		 ON CONFLICT (prefix) DO UPDATE SET trunk_id = EXCLUDED.trunk_id`,
		body.Prefix, body.TrunkID); err != nil {
		writeErr(w, http.StatusInternalServerError, "save route failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"prefix": body.Prefix, "trunk_id": body.TrunkID})
}

func (a *httpAPI) deleteRule(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	prefix := strings.TrimSpace(r.PathValue("prefix"))
	tag, err := a.pool.Exec(r.Context(), `DELETE FROM rules WHERE prefix = $1`, prefix)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete route failed")
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "route not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *httpAPI) listLCR(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	limit := queryLimit(r.URL.Query().Get("limit"), 500, 2000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT r.prefix, r.trunk_id, r.cost_per_sec,
		        COALESCE(t.enabled, false), COALESCE(t.target_uri, '')
		 FROM lcr_routes r LEFT JOIN trunks t USING (trunk_id)
		 ORDER BY r.prefix, r.cost_per_sec, r.trunk_id LIMIT $1`, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list lcr failed")
		return
	}
	defer rows.Close()
	out := make([]lcrJSON, 0, limit)
	for rows.Next() {
		var v lcrJSON
		if err := rows.Scan(&v.Prefix, &v.TrunkID, &v.CostPerSec, &v.Enabled, &v.TargetURI); err != nil {
			writeErr(w, http.StatusInternalServerError, "list lcr failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list lcr failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lcr_routes": out, "count": len(out)})
}

func (a *httpAPI) putLCR(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var body struct {
		Prefix     string `json:"prefix"`
		TrunkID    string `json:"trunk_id"`
		CostPerSec int64  `json:"cost_per_sec"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Prefix = strings.TrimSpace(body.Prefix)
	body.TrunkID = strings.TrimSpace(body.TrunkID)
	if !validPrefix(body.Prefix) {
		writeErr(w, http.StatusBadRequest, "prefix must be 1-20 digits or +digits")
		return
	}
	if body.TrunkID == "" {
		writeErr(w, http.StatusBadRequest, "trunk_id required")
		return
	}
	if body.CostPerSec <= 0 {
		writeErr(w, http.StatusBadRequest, "cost_per_sec must be positive")
		return
	}
	if _, err := a.pool.Exec(r.Context(),
		`INSERT INTO lcr_routes (prefix, trunk_id, cost_per_sec) VALUES ($1, $2, $3)
		 ON CONFLICT (prefix, trunk_id) DO UPDATE SET cost_per_sec = EXCLUDED.cost_per_sec`,
		body.Prefix, body.TrunkID, body.CostPerSec); err != nil {
		writeErr(w, http.StatusInternalServerError, "save lcr failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"prefix": body.Prefix, "trunk_id": body.TrunkID, "cost_per_sec": body.CostPerSec})
}

func (a *httpAPI) deleteLCR(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	q := r.URL.Query()
	prefix := strings.TrimSpace(q.Get("prefix"))
	trunkID := strings.TrimSpace(q.Get("trunk_id"))
	if prefix == "" || trunkID == "" {
		writeErr(w, http.StatusBadRequest, "prefix and trunk_id required")
		return
	}
	tag, err := a.pool.Exec(r.Context(),
		`DELETE FROM lcr_routes WHERE prefix = $1 AND trunk_id = $2`, prefix, trunkID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete lcr failed")
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "lcr route not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *httpAPI) listTrunks(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	limit := queryLimit(r.URL.Query().Get("limit"), 500, 2000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT trunk_id, enabled, target_uri, updated_at FROM trunks ORDER BY trunk_id LIMIT $1`, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list trunks failed")
		return
	}
	defer rows.Close()
	out := make([]trunkJSON, 0, limit)
	for rows.Next() {
		var v trunkJSON
		if err := rows.Scan(&v.TrunkID, &v.Enabled, &v.TargetURI, &v.UpdatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list trunks failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list trunks failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trunks": out, "count": len(out)})
}

func (a *httpAPI) putTrunk(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var body struct {
		TrunkID   string `json:"trunk_id"`
		Enabled   *bool  `json:"enabled"`
		TargetURI string `json:"target_uri"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.TrunkID = strings.TrimSpace(body.TrunkID)
	body.TargetURI = strings.TrimSpace(body.TargetURI)
	if body.TrunkID == "" {
		writeErr(w, http.StatusBadRequest, "trunk_id required")
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	if _, err := a.pool.Exec(r.Context(),
		`INSERT INTO trunks (trunk_id, enabled, target_uri) VALUES ($1, $2, $3)
		 ON CONFLICT (trunk_id) DO UPDATE SET enabled = $2, target_uri = $3, updated_at = now()`,
		body.TrunkID, enabled, body.TargetURI); err != nil {
		writeErr(w, http.StatusInternalServerError, "save trunk failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trunk_id": body.TrunkID, "enabled": enabled, "target_uri": body.TargetURI})
}

func (a *httpAPI) deleteTrunk(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	trunkID := strings.TrimSpace(r.PathValue("trunk_id"))
	tag, err := a.pool.Exec(r.Context(), `DELETE FROM trunks WHERE trunk_id = $1`, trunkID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete trunk failed")
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, http.StatusNotFound, "trunk not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validPrefix keeps routing keys to dial-plan shape: digits with an optional
// leading +, 1-20 characters.
func validPrefix(p string) bool {
	if p == "" || len(p) > 20 {
		return false
	}
	for i, c := range p {
		if c == '+' && i == 0 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func queryLimit(raw string, def, max int) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
