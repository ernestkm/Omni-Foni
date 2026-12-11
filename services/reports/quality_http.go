package main

import (
	"encoding/csv"
	"net/http"
	"strconv"

	pb "omnifoni/reports/gen/reportspb"
)

type qualityRowJSON struct {
	Key             string        `json:"key"`
	Attempts        int64         `json:"attempts"`
	AnsweredCalls   int64         `json:"answered_calls"`
	UnansweredCalls int64         `json:"unanswered_calls"`
	UnknownCalls    int64         `json:"unknown_calls"`
	KnownAttempts   int64         `json:"known_attempts"`
	ASR             *float64      `json:"asr"`
	ACDSeconds      *float64      `json:"acd_seconds"`
	PDDAvgMS        *float64      `json:"pdd_avg_ms"`
	PDDP95MS        *int64        `json:"pdd_p95_ms"`
	SLO             SloEvaluation `json:"slo"`
}

type qualityJSON struct {
	Rows   []qualityRowJSON `json:"rows"`
	Totals qualityRowJSON   `json:"totals"`
}

func qualityRowJSONFrom(r QualityRow, cfg SLOConfig) qualityRowJSON {
	return qualityRowJSON{
		Key:             r.Key,
		Attempts:        r.Attempts,
		AnsweredCalls:   r.AnsweredCalls,
		UnansweredCalls: r.UnansweredCalls,
		UnknownCalls:    r.UnknownCalls,
		KnownAttempts:   r.KnownAttempts,
		ASR:             r.ASR,
		ACDSeconds:      r.ACDSeconds,
		PDDAvgMS:        r.PDDAvgMS,
		PDDP95MS:        r.PDDP95MS,
		SLO:             evaluateSLO(cfg, r),
	}
}

// CallQuality serves GET /reports/qos with the same auth, tenant scoping,
// account intersection and CSV conventions as Summarize.
func (h *httpServer) CallQuality(w http.ResponseWriter, r *http.Request) {
	token, ok := bearer(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	q := r.URL.Query()
	tenant, ids, code, err := h.auth.Scope(r.Context(), token, q.Get("tenant_id"))
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	csvOut, ok := csvRequested(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid format")
		return
	}
	cfg := h.effectiveSLO(r.Context(), tenant)
	if len(ids) == 0 {
		if csvOut {
			writeCSVHeaderOnly(w, "qos", qualityCSVHeader)
			return
		}
		writeJSON(w, http.StatusOK, qualityJSON{
			Rows:   []qualityRowJSON{},
			Totals: qualityRowJSONFrom(QualityRow{}, cfg),
		})
		return
	}
	group, ok := groupFromString(q.Get("group_by"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid group_by")
		return
	}
	req := &pb.GetCallQualityRequest{
		Filter: &pb.CdrFilter{
			AccountIds:        ids,
			From:              q.Get("from"),
			To:                q.Get("to"),
			DestinationPrefix: q.Get("destination_prefix"),
			TrunkId:           q.Get("trunk_id"),
			EndReason:         q.Get("end_reason"),
		},
		GroupBy: group,
	}
	if v := q.Get("prefix_len"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid prefix_len")
			return
		}
		req.PrefixLen = int32(n)
	}
	if requested := q["account_id"]; len(requested) > 0 {
		req.Filter.AccountIds = intersect(ids, requested)
		if len(req.Filter.AccountIds) == 0 {
			if csvOut {
				writeCSVHeaderOnly(w, "qos", qualityCSVHeader)
				return
			}
			writeJSON(w, http.StatusOK, qualityJSON{
				Rows:   []qualityRowJSON{},
				Totals: qualityRowJSONFrom(QualityRow{}, cfg),
			})
			return
		}
	}

	resp, err := h.api.GetCallQuality(r.Context(), req)
	if err != nil {
		writeErr(w, grpcStatus(err), err.Error())
		return
	}
	if csvOut {
		csvHeaders(w, "qos")
		cw := csv.NewWriter(w)
		_ = cw.Write(qualityCSVHeader)
		rows := resp.GetRows()
		written := 0
		for _, row := range rows {
			if written >= csvMaxRows {
				break
			}
			qr := qualityRowFromProto(row)
			_ = cw.Write(qualityCSVRow(qr, evaluateSLO(cfg, qr)))
			written++
		}
		if len(rows) > 0 {
			tr := qualityRowFromProto(resp.GetTotals())
			_ = cw.Write(qualityTotalCSVRow(tr, evaluateSLO(cfg, tr)))
		}
		cw.Flush()
		return
	}

	out := qualityJSON{Rows: []qualityRowJSON{}, Totals: qualityRowJSONFrom(qualityRowFromProto(resp.GetTotals()), cfg)}
	for _, row := range resp.GetRows() {
		out.Rows = append(out.Rows, qualityRowJSONFrom(qualityRowFromProto(row), cfg))
	}
	writeJSON(w, http.StatusOK, out)
}

func qualityRowFromProto(r *pb.CallQualityRow) QualityRow {
	if r == nil {
		return QualityRow{}
	}
	return QualityRow{
		Key:             r.GetKey(),
		Attempts:        r.GetAttempts(),
		AnsweredCalls:   r.GetAnsweredCalls(),
		UnansweredCalls: r.GetUnansweredCalls(),
		UnknownCalls:    r.GetUnknownCalls(),
		KnownAttempts:   r.GetKnownAttempts(),
		ASR:             r.Asr,
		ACDSeconds:      r.AcdSeconds,
		PDDAvgMS:        r.PddAvgMs,
		PDDP95MS:        r.PddP95Ms,
	}
}
