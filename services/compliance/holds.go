package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// holdJSON is one legal_holds row together with the database that owns it.
type holdJSON struct {
	Database      string     `json:"database"`
	HoldID        int64      `json:"hold_id"`
	ClassID       string     `json:"class_id"`
	StorageTarget *string    `json:"storage_target"`
	Reference     string     `json:"reference"`
	Reason        string     `json:"reason"`
	StartedAt     time.Time  `json:"started_at"`
	ReleasedAt    *time.Time `json:"released_at"`
	CreatedBy     string     `json:"created_by"`
}

// holdGroup folds the same hold across every database into one view.
type holdGroup struct {
	Reference  string     `json:"reference"`
	ClassID    string     `json:"class_id"`
	Reason     string     `json:"reason"`
	CreatedBy  string     `json:"created_by"`
	StartedAt  time.Time  `json:"started_at"`
	ReleasedAt *time.Time `json:"released_at"`
	Databases  []string   `json:"databases"`
}

// databaseResult is the per-database outcome of a write.
type databaseResult struct {
	Database string `json:"database"`
	Affected int64  `json:"affected"`
	Error    string `json:"error,omitempty"`
}

type holdsAPI struct {
	stores       map[string]*pgxpool.Pool
	names        []string
	identityBase string
	client       *http.Client
}

// NewHoldsHandler serves the legal-hold admin API over every hold database.
func NewHoldsHandler(stores map[string]*pgxpool.Pool, identityBase string) http.Handler {
	names := make([]string, 0, len(stores))
	for name := range stores {
		names = append(names, name)
	}
	sort.Strings(names)
	a := &holdsAPI{
		stores: stores, names: names,
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /legal-holds", a.listHolds)
	mux.HandleFunc("POST /legal-holds", a.createHold)
	mux.HandleFunc("POST /legal-holds/{reference}/release", a.releaseHold)
	return mux
}

type identityMe struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Role   string `json:"role"`
}

// authorize admits admins only: a hold is global policy, not tenant data.
func (a *holdsAPI) authorize(w http.ResponseWriter, r *http.Request) (identityMe, bool) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return identityMe{}, false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return identityMe{}, false
	}
	req.Header.Set("Authorization", header)
	resp, err := a.client.Do(req)
	if err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return identityMe{}, false
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	if me.Role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return identityMe{}, false
	}
	return me, true
}

// listHolds reads every database and groups rows by reference. Filters are
// class_id, reference and active=true.
func (a *holdsAPI) listHolds(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r); !ok {
		return
	}
	query := r.URL.Query()
	classID := strings.TrimSpace(query.Get("class_id"))
	reference := strings.TrimSpace(query.Get("reference"))
	activeOnly := query.Get("active") == "true"

	groups := map[string]*holdGroup{}
	var readErrors []databaseResult
	for _, name := range a.names {
		rows, err := a.stores[name].Query(r.Context(),
			`SELECT hold_id, class_id, storage_target, reference, reason, started_at, released_at, created_by
			 FROM legal_holds
			 WHERE ($1 = '' OR class_id = $1) AND ($2 = '' OR reference = $2)
			 ORDER BY hold_id`, classID, reference)
		if err != nil {
			readErrors = append(readErrors, databaseResult{Database: name, Error: err.Error()})
			continue
		}
		for rows.Next() {
			var hold holdJSON
			if err := rows.Scan(&hold.HoldID, &hold.ClassID, &hold.StorageTarget, &hold.Reference,
				&hold.Reason, &hold.StartedAt, &hold.ReleasedAt, &hold.CreatedBy); err != nil {
				readErrors = append(readErrors, databaseResult{Database: name, Error: err.Error()})
				break
			}
			if activeOnly && hold.ReleasedAt != nil {
				continue
			}
			group := groups[hold.Reference]
			if group == nil {
				group = &holdGroup{Reference: hold.Reference, ClassID: hold.ClassID,
					Reason: hold.Reason, CreatedBy: hold.CreatedBy, StartedAt: hold.StartedAt}
				groups[hold.Reference] = group
			}
			if hold.StartedAt.Before(group.StartedAt) {
				group.StartedAt = hold.StartedAt
			}
			if hold.ReleasedAt == nil {
				group.ReleasedAt = nil
			} else if group.ReleasedAt == nil {
				group.ReleasedAt = hold.ReleasedAt
			}
			group.Databases = append(group.Databases, name)
		}
		if err := rows.Err(); err != nil {
			readErrors = append(readErrors, databaseResult{Database: name, Error: err.Error()})
		}
		rows.Close()
	}
	out := make([]holdGroup, 0, len(groups))
	for _, group := range groups {
		sort.Strings(group.Databases)
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Reference != out[j].Reference {
			return out[i].Reference < out[j].Reference
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	body := map[string]any{"holds": out, "count": len(out)}
	if len(readErrors) > 0 {
		body["errors"] = readErrors
	}
	writeJSON(w, http.StatusOK, body)
}

// createHold inserts the same hold into every database unless an active hold
// with that reference already exists there, so a replay is a no-op. A class
// only pauses the pruner that owns it; the other rows are inert.
func (a *holdsAPI) createHold(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorize(w, r)
	if !ok {
		return
	}
	var req struct {
		ClassID   string `json:"class_id"`
		Reference string `json:"reference"`
		Reason    string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	req.ClassID = strings.TrimSpace(req.ClassID)
	req.Reference = strings.TrimSpace(req.Reference)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.ClassID == "" || req.Reference == "" || req.Reason == "" {
		http.Error(w, "class_id, reference and reason are required", http.StatusBadRequest)
		return
	}
	actor := me.Email
	if actor == "" {
		actor = me.UserID
	}
	results := make([]databaseResult, 0, len(a.names))
	failed := false
	for _, name := range a.names {
		tag, err := a.stores[name].Exec(r.Context(),
			`INSERT INTO legal_holds (class_id, reference, reason, created_by)
			 SELECT $1, $2, $3, $4
			 WHERE NOT EXISTS (
			     SELECT 1 FROM legal_holds WHERE reference = $2 AND released_at IS NULL)`,
			req.ClassID, req.Reference, req.Reason, actor)
		result := databaseResult{Database: name}
		if err != nil {
			result.Error = err.Error()
			failed = true
		} else {
			result.Affected = tag.RowsAffected()
		}
		results = append(results, result)
	}
	code := http.StatusCreated
	if failed {
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, map[string]any{"reference": req.Reference, "databases": results})
}

// releaseHold marks every active row of a reference released in every
// database.
func (a *holdsAPI) releaseHold(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r); !ok {
		return
	}
	reference := strings.TrimSpace(r.PathValue("reference"))
	if reference == "" {
		http.Error(w, "reference required", http.StatusBadRequest)
		return
	}
	results := make([]databaseResult, 0, len(a.names))
	failed := false
	for _, name := range a.names {
		tag, err := a.stores[name].Exec(r.Context(),
			`UPDATE legal_holds SET released_at = now()
			 WHERE reference = $1 AND released_at IS NULL`, reference)
		result := databaseResult{Database: name}
		if err != nil {
			result.Error = err.Error()
			failed = true
		} else {
			result.Affected = tag.RowsAffected()
		}
		results = append(results, result)
	}
	code := http.StatusOK
	if failed {
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, map[string]any{"reference": reference, "databases": results})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
