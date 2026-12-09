package main

import "context"

// QualityRow is one QoS group row (or the whole-set totals). Counts are always
// present; ratio/average/quantile metrics are nil when the answered (or known)
// denominator is empty, never NaN or a misleading zero.
type QualityRow struct {
	Key             string
	Attempts        int64
	AnsweredCalls   int64
	UnansweredCalls int64
	UnknownCalls    int64
	KnownAttempts   int64
	ASR             *float64
	ACDSeconds      *float64
	PDDAvgMS        *float64
	PDDP95MS        *int64
}

// qualityAggregates is shared by the grouped and whole-set queries so the
// totals are computed over the same filtered data, independently of the rows.
// Every average/quantile is guarded by the answered count: with no answered
// calls ClickHouse would otherwise return NaN and the API would show a number.
const qualityAggregates = `count() AS attempts,
	countIf(answer_state = 'answered') AS answered_calls,
	countIf(answer_state = 'unanswered') AS unanswered_calls,
	countIf(answer_state = 'unknown') AS unknown_calls,
	countIf(answer_state IN ('answered', 'unanswered')) AS known_attempts,
	if(countIf(answer_state IN ('answered', 'unanswered')) > 0,
		countIf(answer_state = 'answered') / countIf(answer_state IN ('answered', 'unanswered')), NULL) AS asr,
	if(countIf(answer_state = 'answered') > 0,
		avgIf((toUnixTimestamp64Milli(ended_at) - toUnixTimestamp64Milli(answered_at)) / 1000.0,
			answer_state = 'answered'), NULL) AS acd_seconds,
	if(countIf(answer_state = 'answered') > 0,
		avgIf(toUnixTimestamp64Milli(answered_at) - toUnixTimestamp64Milli(started_at),
			answer_state = 'answered'), NULL) AS pdd_avg_ms,
	if(countIf(answer_state = 'answered') > 0,
		toInt64(round(quantileExactIf(0.95)(
			toUnixTimestamp64Milli(answered_at) - toUnixTimestamp64Milli(started_at),
			answer_state = 'answered'))), NULL) AS pdd_p95_ms`

// CallQuality aggregates ASR/ACD/PDD per group and over the whole filtered set.
// Rows sort by attempts descending then key ascending.
func (s *Store) CallQuality(ctx context.Context, f Filter, g GroupBy, prefixLen int) (rows []QualityRow, totals QualityRow, err error) {
	key, err := keyExpr(g)
	if err != nil {
		return nil, QualityRow{}, err
	}
	where, whereArgs := f.where()

	var keyArgs []any
	if g == GroupPrefix {
		keyArgs = append(keyArgs, uint8(prefixLen))
	}
	groupQuery := `SELECT ` + key + ` AS k, ` + qualityAggregates + `
		FROM reports.cdrs FINAL
		WHERE ` + where + `
		GROUP BY k
		ORDER BY attempts DESC, k ASC`
	rows, err = s.queryQuality(ctx, groupQuery, append(keyArgs, whereArgs...))
	if err != nil {
		return nil, QualityRow{}, err
	}

	totalQuery := `SELECT '' AS k, ` + qualityAggregates + `
		FROM reports.cdrs FINAL
		WHERE ` + where
	found, err := s.queryQuality(ctx, totalQuery, whereArgs)
	if err != nil {
		return nil, QualityRow{}, err
	}
	if len(found) == 1 {
		totals = found[0]
	}
	return rows, totals, nil
}

func (s *Store) queryQuality(ctx context.Context, q string, args []any) ([]QualityRow, error) {
	rs, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	var out []QualityRow
	for rs.Next() {
		var row QualityRow
		var attempts, answered, unanswered, unknown, known uint64
		if err := rs.Scan(&row.Key, &attempts, &answered, &unanswered, &unknown, &known,
			&row.ASR, &row.ACDSeconds, &row.PDDAvgMS, &row.PDDP95MS); err != nil {
			return nil, err
		}
		row.Attempts = int64(attempts)
		row.AnsweredCalls = int64(answered)
		row.UnansweredCalls = int64(unanswered)
		row.UnknownCalls = int64(unknown)
		row.KnownAttempts = int64(known)
		out = append(out, row)
	}
	return out, rs.Err()
}
