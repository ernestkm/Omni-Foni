package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"omnifoni/changeaudit"
)

// FTTx tariff components: monthly line rental, capped/uncapped data quota, FUP
// throttle and one-off installation/activation, priced at both the wholesale
// (FNO) and retail rate.

type fttxRateJSON struct {
	RateID             string     `json:"rate_id"`
	FTTXType           string     `json:"fttx_type"`
	SpeedProfile       string     `json:"speed_profile"`
	MonthlyRentalMinor int64      `json:"monthly_rental_minor"`
	DataCapBytes       int64      `json:"data_cap_bytes"`
	FUPThrottleKbps    int32      `json:"fup_throttle_kbps"`
	InstallationMinor  int64      `json:"installation_minor"`
	ActivationMinor    int64      `json:"activation_minor"`
	WholesaleRateMinor string     `json:"wholesale_rate_minor"`
	RetailRateMinor    string     `json:"retail_rate_minor"`
	EffectiveFrom      time.Time  `json:"effective_from"`
	EffectiveTo        *time.Time `json:"effective_to"`
	CreatedAt          time.Time  `json:"created_at"`
}

type fttxRateRequest struct {
	FTTXType           string     `json:"fttx_type"`
	SpeedProfile       string     `json:"speed_profile"`
	MonthlyRentalMinor int64      `json:"monthly_rental_minor"`
	DataCapBytes       int64      `json:"data_cap_bytes"`
	FUPThrottleKbps    int32      `json:"fup_throttle_kbps"`
	InstallationMinor  int64      `json:"installation_minor"`
	ActivationMinor    int64      `json:"activation_minor"`
	WholesaleRateMinor string     `json:"wholesale_rate_minor"`
	RetailRateMinor    string     `json:"retail_rate_minor"`
	EffectiveTo        *time.Time `json:"effective_to"`
}

const fttxRateColumns = `rate_id::text, fttx_type, speed_profile, monthly_rental_minor,
	data_cap_bytes, fup_throttle_kbps, installation_minor, activation_minor,
	wholesale_rate_minor::text, retail_rate_minor::text, effective_from, effective_to, created_at`

func scanFTTXRate(row pgx.Row) (fttxRateJSON, error) {
	var f fttxRateJSON
	err := row.Scan(&f.RateID, &f.FTTXType, &f.SpeedProfile, &f.MonthlyRentalMinor,
		&f.DataCapBytes, &f.FUPThrottleKbps, &f.InstallationMinor, &f.ActivationMinor,
		&f.WholesaleRateMinor, &f.RetailRateMinor, &f.EffectiveFrom, &f.EffectiveTo, &f.CreatedAt)
	return f, err
}

func (a *httpAPI) listFTTXRates(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	query := `SELECT ` + fttxRateColumns + ` FROM fttx_rate_cards`
	clauses := []string{}
	args := []any{}
	q := r.URL.Query()
	if v := strings.ToLower(strings.TrimSpace(q.Get("fttx_type"))); v != "" {
		if !fttxTypes[v] {
			writeErr(w, http.StatusBadRequest, "invalid fttx_type")
			return
		}
		args = append(args, v)
		clauses = append(clauses, "fttx_type = $"+strconv.Itoa(len(args)))
	}
	if v := strings.TrimSpace(q.Get("speed_profile")); v != "" {
		args = append(args, v)
		clauses = append(clauses, "speed_profile = $"+strconv.Itoa(len(args)))
	}
	if q.Get("active") == "true" {
		clauses = append(clauses, "effective_from <= now() AND (effective_to IS NULL OR effective_to > now())")
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY effective_from DESC, fttx_type, speed_profile LIMIT 500`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list fttx rates failed")
		return
	}
	defer rows.Close()
	out := []fttxRateJSON{}
	for rows.Next() {
		rate, err := scanFTTXRate(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "list fttx rates failed")
			return
		}
		out = append(out, rate)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list fttx rates failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) createFTTXRate(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var req fttxRateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.FTTXType = strings.ToLower(strings.TrimSpace(req.FTTXType))
	req.SpeedProfile = strings.TrimSpace(req.SpeedProfile)
	if req.SpeedProfile == "" {
		req.SpeedProfile = "standard"
	}
	switch {
	case !fttxTypes[req.FTTXType]:
		writeErr(w, http.StatusBadRequest, "invalid fttx_type")
		return
	case len(req.SpeedProfile) > 64:
		writeErr(w, http.StatusBadRequest, "speed_profile must be at most 64 chars")
		return
	case req.MonthlyRentalMinor < 0 || req.DataCapBytes < 0 || req.FUPThrottleKbps < 0 ||
		req.InstallationMinor < 0 || req.ActivationMinor < 0:
		writeErr(w, http.StatusBadRequest, "money and quota fields must be non-negative")
		return
	case req.WholesaleRateMinor == "" || req.RetailRateMinor == "":
		writeErr(w, http.StatusBadRequest, "wholesale_rate_minor and retail_rate_minor are required")
		return
	}
	key := req.FTTXType + "/" + req.SpeedProfile
	event := userChangeEvent(me, "fttx_rate_card", key, changeRequestID(r))
	var created fttxRateJSON
	err := changeaudit.Apply(r.Context(), a.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		var err error
		created, err = scanFTTXRate(tx.QueryRow(r.Context(),
			`INSERT INTO fttx_rate_cards
			     (fttx_type, speed_profile, monthly_rental_minor, data_cap_bytes, fup_throttle_kbps,
			      installation_minor, activation_minor, wholesale_rate_minor, retail_rate_minor, effective_to)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8::numeric, $9::numeric, $10)
			 RETURNING `+fttxRateColumns,
			req.FTTXType, req.SpeedProfile, req.MonthlyRentalMinor, req.DataCapBytes,
			req.FUPThrottleKbps, req.InstallationMinor, req.ActivationMinor,
			req.WholesaleRateMinor, req.RetailRateMinor, req.EffectiveTo))
		if err != nil {
			return nil, nil, false, err
		}
		return nil, created, false, nil
	})
	if err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" {
			writeErr(w, http.StatusConflict, "a rate card for this type/profile and effective time exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, "create fttx rate failed")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}
