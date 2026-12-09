package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"omnifoni/changeaudit"
)

// The HTTP facade exists for the operator console, which cannot speak gRPC.
// Barring rules and trunk limits are global policy (not tenant scoped), so
// every route here is admin-only and the token is checked against identity.
// The call path itself stays on gRPC.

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

	mux.HandleFunc("GET /barring-rules", a.listBarringRules)
	mux.HandleFunc("POST /barring-rules", a.putBarringRule)
	mux.HandleFunc("DELETE /barring-rules", a.deleteBarringRule)

	mux.HandleFunc("GET /trunk-limits", a.listTrunkLimits)
	mux.HandleFunc("POST /trunk-limits", a.putTrunkLimit)
	mux.HandleFunc("DELETE /trunk-limits/{trunk_id}", a.deleteTrunkLimit)

	mux.HandleFunc("GET /changes", a.listChanges)
	return mux
}

func (a *httpAPI) authorizeActor(w http.ResponseWriter, r *http.Request) (identityMe, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return identityMe{}, false
	}
	token := strings.TrimSpace(strings.TrimPrefix(h, prefix))
	if token == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return identityMe{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return identityMe{}, false
	}
	req.Header.Set("Authorization", prefix+token)
	resp, err := a.client.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return identityMe{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return identityMe{}, false
	}
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return identityMe{}, false
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return identityMe{}, false
	}
	if me.Role != "admin" {
		writeErr(w, http.StatusForbidden, "admin role required")
		return identityMe{}, false
	}
	return me, true
}

func (a *httpAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	_, ok := a.authorizeActor(w, r)
	return ok
}

type barringRuleJSON struct {
	ID        int64     `json:"id"`
	MatchType string    `json:"match_type"`
	Prefix    string    `json:"prefix"`
	Action    string    `json:"action"`
	CreatedAt time.Time `json:"created_at"`
}

type trunkLimitJSON struct {
	TrunkID     string `json:"trunk_id"`
	MaxCalls    int    `json:"max_calls"`
	ActiveCalls int    `json:"active_calls"`
}

func (a *httpAPI) listBarringRules(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	limit := queryLimit(r.URL.Query().Get("limit"), 500, 2000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT id, match_type, prefix, action, created_at
		 FROM barring_rules ORDER BY match_type, prefix LIMIT $1`, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list barring rules failed")
		return
	}
	defer rows.Close()
	out := make([]barringRuleJSON, 0, limit)
	for rows.Next() {
		var v barringRuleJSON
		if err := rows.Scan(&v.ID, &v.MatchType, &v.Prefix, &v.Action, &v.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list barring rules failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list barring rules failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"barring_rules": out, "count": len(out)})
}

func (a *httpAPI) putBarringRule(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var body barringChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.MatchType = strings.TrimSpace(body.MatchType)
	body.Prefix = strings.TrimSpace(body.Prefix)
	body.Action = strings.TrimSpace(body.Action)
	if !validMatchType(body.MatchType) {
		writeErr(w, http.StatusBadRequest, "match_type must be destination or cli")
		return
	}
	if !validPrefix(body.Prefix) {
		writeErr(w, http.StatusBadRequest, "prefix must be 1-20 digits or +digits")
		return
	}
	if !validAction(body.Action) {
		writeErr(w, http.StatusBadRequest, "action must be allow or deny")
		return
	}
	event := userChangeEvent(me, "barring_rule", barringKey(body.MatchType, body.Prefix), changeRequestID(r))
	if err := mutateBarringRule(r.Context(), a.pool, event, &body); err != nil {
		writeErr(w, http.StatusInternalServerError, "save barring rule failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"match_type": body.MatchType, "prefix": body.Prefix, "action": body.Action})
}

func (a *httpAPI) deleteBarringRule(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	matchType := strings.TrimSpace(q.Get("match_type"))
	prefix := strings.TrimSpace(q.Get("prefix"))
	if !validMatchType(matchType) || !validPrefix(prefix) {
		writeErr(w, http.StatusBadRequest, "match_type and prefix required")
		return
	}
	event := userChangeEvent(me, "barring_rule", barringKey(matchType, prefix), changeRequestID(r))
	if err := mutateBarringRule(r.Context(), a.pool, event, nil); errors.Is(err, changeaudit.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "barring rule not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete barring rule failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *httpAPI) listTrunkLimits(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	limit := queryLimit(r.URL.Query().Get("limit"), 500, 2000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT l.trunk_id, l.max_calls, COALESCE(a.calls, 0)
		 FROM trunk_limits l
		 LEFT JOIN (SELECT trunk_id, count(*) AS calls FROM active_calls GROUP BY trunk_id) a USING (trunk_id)
		 ORDER BY l.trunk_id LIMIT $1`, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list trunk limits failed")
		return
	}
	defer rows.Close()
	out := make([]trunkLimitJSON, 0, limit)
	for rows.Next() {
		var v trunkLimitJSON
		if err := rows.Scan(&v.TrunkID, &v.MaxCalls, &v.ActiveCalls); err != nil {
			writeErr(w, http.StatusInternalServerError, "list trunk limits failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list trunk limits failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trunk_limits": out, "count": len(out)})
}

func (a *httpAPI) putTrunkLimit(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var body trunkLimitChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.TrunkID = strings.TrimSpace(body.TrunkID)
	if body.TrunkID == "" {
		writeErr(w, http.StatusBadRequest, "trunk_id required")
		return
	}
	if body.MaxCalls <= 0 {
		writeErr(w, http.StatusBadRequest, "max_calls must be positive")
		return
	}
	event := userChangeEvent(me, "trunk_limit", body.TrunkID, changeRequestID(r))
	if err := mutateTrunkLimit(r.Context(), a.pool, event, &body); err != nil {
		writeErr(w, http.StatusInternalServerError, "save trunk limit failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trunk_id": body.TrunkID, "max_calls": body.MaxCalls})
}

func (a *httpAPI) deleteTrunkLimit(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	trunkID := strings.TrimSpace(r.PathValue("trunk_id"))
	if trunkID == "" {
		writeErr(w, http.StatusBadRequest, "trunk_id required")
		return
	}
	event := userChangeEvent(me, "trunk_limit", trunkID, changeRequestID(r))
	if err := mutateTrunkLimit(r.Context(), a.pool, event, nil); errors.Is(err, changeaudit.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "trunk limit not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete trunk limit failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validPrefix keeps policy keys to dial-plan shape: an optional leading +
// followed by 1-20 digits, matching the documented contract.
func validPrefix(p string) bool {
	digits := p
	if strings.HasPrefix(p, "+") {
		digits = p[1:]
	}
	if len(digits) < 1 || len(digits) > 20 {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func validMatchType(s string) bool {
	return s == "destination" || s == "cli"
}

func validAction(s string) bool {
	return s == "allow" || s == "deny"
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
