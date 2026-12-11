package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Fixed-access (FNO) operations over the console HTTP facade. The worker in
// fno_worker.go executes them from the durable fno_requests outbox.

type fnoOperationJSON struct {
	RequestID       string `json:"request_id"`
	FNOCode         string `json:"fno_code"`
	Operation       string `json:"operation"`
	IdempotencyKey  string `json:"idempotency_key"`
	SubjectID       string `json:"subject_id"`
	State           string `json:"state"`
	AttemptCount    int32  `json:"attempt_count"`
	ExternalRef     string `json:"external_ref"`
	LastError       string `json:"last_error"`
	NextAttemptAtMs int64  `json:"next_attempt_at_ms"`
	CreatedAtMs     int64  `json:"created_at_ms"`
	UpdatedAtMs     int64  `json:"updated_at_ms"`
}

type fnoSubmitResponse struct {
	Operation fnoOperationJSON `json:"operation"`
	Replayed  bool             `json:"replayed"`
}

type fnoListResponse struct {
	Operations []fnoOperationJSON `json:"operations"`
	NextCursor string             `json:"next_cursor"`
}

type fnoAdapterJSON struct {
	FNOCode      string `json:"fno_code"`
	AdapterKind  string `json:"adapter_kind"`
	Enabled      bool   `json:"enabled"`
	CircuitState string `json:"circuit_state"`
}

type fnoAdaptersResponse struct {
	Adapters []fnoAdapterJSON `json:"adapters"`
}

const fnoOperationColumns = `request_id::text, fno_code, operation, idempotency_key, subject_id,
	state, attempt_count, COALESCE(external_ref, ''), COALESCE(last_error, ''),
	next_attempt_at, created_at, updated_at`

func scanFNOOperation(row pgx.Row) (fnoOperationJSON, error) {
	var op fnoOperationJSON
	var next, created, updated time.Time
	err := row.Scan(&op.RequestID, &op.FNOCode, &op.Operation, &op.IdempotencyKey,
		&op.SubjectID, &op.State, &op.AttemptCount, &op.ExternalRef, &op.LastError,
		&next, &created, &updated)
	op.NextAttemptAtMs, op.CreatedAtMs, op.UpdatedAtMs = next.UnixMilli(), created.UnixMilli(), updated.UnixMilli()
	return op, err
}

func writeJSONPB(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *httpAPI) fnoByID(ctx context.Context, id string) (fnoOperationJSON, error) {
	return scanFNOOperation(a.server.pool.QueryRow(ctx,
		`SELECT `+fnoOperationColumns+` FROM fno_requests WHERE request_id = $1::uuid`, id))
}

func (a *httpAPI) submitFNOOperation(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		FNOCode        string `json:"fno_code"`
		Operation      string `json:"operation"`
		IdempotencyKey string `json:"idempotency_key"`
		SubjectID      string `json:"subject_id"`
		PayloadJSON    string `json:"payload_json"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	fno := strings.ToLower(strings.TrimSpace(req.FNOCode))
	if _, ok := a.fno.get(fno); !ok {
		http.Error(w, "unknown or disabled fno_code", http.StatusBadRequest)
		return
	}
	if !fnoOperations[req.Operation] {
		http.Error(w, "unknown operation", http.StatusBadRequest)
		return
	}
	key := strings.TrimSpace(req.IdempotencyKey)
	if key == "" || len(key) > 200 {
		http.Error(w, "idempotency_key is required (max 200 chars)", http.StatusBadRequest)
		return
	}
	payload := strings.TrimSpace(req.PayloadJSON)
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		http.Error(w, "payload_json must be valid JSON", http.StatusBadRequest)
		return
	}
	subject := strings.TrimSpace(req.SubjectID)
	sum := sha256.Sum256([]byte(strings.Join([]string{fno, req.Operation, subject, payload}, "|")))
	hash := hex.EncodeToString(sum[:])

	var existingID, existingHash string
	err := a.server.pool.QueryRow(r.Context(),
		`SELECT request_id::text, request_hash FROM fno_requests WHERE fno_code = $1 AND idempotency_key = $2`,
		fno, key).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != hash {
			http.Error(w, "idempotency key already used with a different payload", http.StatusConflict)
			return
		}
		op, err := a.fnoByID(r.Context(), existingID)
		if err != nil {
			http.Error(w, "read operation failed", http.StatusInternalServerError)
			return
		}
		writeJSONPB(w, http.StatusOK, fnoSubmitResponse{Operation: op, Replayed: true})
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "read idempotency record failed", http.StatusInternalServerError)
		return
	}

	tx, err := a.server.pool.Begin(r.Context())
	if err != nil {
		http.Error(w, "enqueue operation failed", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO fno_requests (fno_code, operation, idempotency_key, request_hash, subject_id, payload)
		 VALUES ($1, $2, $3, $4, $5, $6::jsonb) RETURNING request_id::text`,
		fno, req.Operation, key, hash, subject, payload).Scan(&id)
	if err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" {
			http.Error(w, "concurrent submission, retry", http.StatusConflict)
			return
		}
		http.Error(w, "enqueue operation failed", http.StatusInternalServerError)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO fno_request_events (request_id, from_state, to_state, actor)
		 VALUES ($1::uuid, NULL, 'queued', 'api')`, id); err != nil {
		http.Error(w, "enqueue operation failed", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		http.Error(w, "enqueue operation failed", http.StatusInternalServerError)
		return
	}
	op, err := a.fnoByID(r.Context(), id)
	if err != nil {
		http.Error(w, "read operation failed", http.StatusInternalServerError)
		return
	}
	writeJSONPB(w, http.StatusCreated, fnoSubmitResponse{Operation: op})
}

func (a *httpAPI) listFNOOperations(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = n
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + fnoOperationColumns + ` FROM fno_requests`
	clauses := []string{}
	args := []any{}
	if v := strings.ToLower(strings.TrimSpace(q.Get("fno_code"))); v != "" {
		args = append(args, v)
		clauses = append(clauses, "fno_code = $"+strconv.Itoa(len(args)))
	}
	if v := strings.TrimSpace(q.Get("state")); v != "" {
		switch v {
		case "queued", "in_flight", "awaiting_callback", "succeeded", "failed", "dead":
		default:
			http.Error(w, "invalid state", http.StatusBadRequest)
			return
		}
		args = append(args, v)
		clauses = append(clauses, "state = $"+strconv.Itoa(len(args)))
	}
	if cursor := q.Get("cursor"); cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			http.Error(w, "invalid cursor", http.StatusBadRequest)
			return
		}
		parts := strings.SplitN(string(raw), "|", 2)
		ms, convErr := strconv.ParseInt(parts[0], 10, 64)
		if len(parts) != 2 || convErr != nil {
			http.Error(w, "invalid cursor", http.StatusBadRequest)
			return
		}
		args = append(args, ms, parts[1])
		clauses = append(clauses, "(created_at, request_id) < (to_timestamp($"+strconv.Itoa(len(args)-1)+` / 1000.0), $`+strconv.Itoa(len(args))+`::uuid)`)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	args = append(args, limit+1)
	query += ` ORDER BY created_at DESC, request_id DESC LIMIT $` + strconv.Itoa(len(args))
	rows, err := a.server.pool.Query(r.Context(), query, args...)
	if err != nil {
		http.Error(w, "list operations failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := fnoListResponse{Operations: []fnoOperationJSON{}}
	for rows.Next() {
		op, err := scanFNOOperation(rows)
		if err != nil {
			http.Error(w, "list operations failed", http.StatusInternalServerError)
			return
		}
		out.Operations = append(out.Operations, op)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "list operations failed", http.StatusInternalServerError)
		return
	}
	if len(out.Operations) > limit {
		last := out.Operations[limit-1]
		out.Operations = out.Operations[:limit]
		out.NextCursor = base64.RawURLEncoding.EncodeToString(
			[]byte(strconv.FormatInt(last.CreatedAtMs, 10) + "|" + last.RequestID))
	}
	writeJSONPB(w, http.StatusOK, out)
}

func (a *httpAPI) getFNOOperation(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	op, err := a.fnoByID(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "operation not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "invalid request_id", http.StatusBadRequest)
		return
	}
	writeJSONPB(w, http.StatusOK, op)
}

func (a *httpAPI) listFNOAdapters(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	kinds, enabled := a.fno.info()
	states := a.breakers.states()
	out := fnoAdaptersResponse{Adapters: []fnoAdapterJSON{}}
	for code, kind := range kinds {
		state := states[code]
		if state == "" {
			state = "closed"
		}
		out.Adapters = append(out.Adapters, fnoAdapterJSON{
			FNOCode: code, AdapterKind: kind, Enabled: enabled[code], CircuitState: state,
		})
	}
	writeJSONPB(w, http.StatusOK, out)
}
