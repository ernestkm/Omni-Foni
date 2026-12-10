package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

type CdrRow struct {
	CallID, AccountID, Destination, CLI string
	StartedAt, EndedAt                  time.Time
	ChargedSeconds                      int64
	EndReason, TrunkID                  string
	RatePerSec                          string
	AmountMinor                         int64
	RateMissing                         bool
	AnswerState                         string
	AnsweredAt                          time.Time
}

const (
	answerUnknown    = "unknown"
	answerAnswered   = "answered"
	answerUnanswered = "unanswered"
)

// answeredAtMS is 0 for the zero time so proto/JSON stay "unavailable".
func (r CdrRow) answeredAtMS() int64 {
	if r.AnsweredAt.IsZero() {
		return 0
	}
	return r.AnsweredAt.UnixMilli()
}

// answerTimings derives PDD/ACD only for answered rows; unknown and unanswered
// rows return nil so JSON is null and CSV is empty rather than a fake zero.
func answerTimings(r CdrRow) (pddMS, acdSeconds *int64) {
	if r.AnswerState != answerAnswered {
		return nil, nil
	}
	pdd := r.AnsweredAt.UnixMilli() - r.StartedAt.UnixMilli()
	acd := (r.EndedAt.UnixMilli() - r.AnsweredAt.UnixMilli()) / 1000
	return &pdd, &acd
}

type Filter struct {
	AccountIDs         []string
	From, To           time.Time
	DestinationPrefix  string
	TrunkID, EndReason string
}

type Cursor struct {
	StartedAt time.Time
	CallID    string
}

type GroupBy string

const (
	GroupDay         GroupBy = "day"
	GroupDestination GroupBy = "destination"
	GroupAccount     GroupBy = "account"
	GroupTrunk       GroupBy = "trunk"
	GroupPrefix      GroupBy = "prefix"
)

type SummaryRow struct {
	Key         string
	Calls       int64
	Seconds     int64
	AmountMinor int64
}

type Store struct {
	db clickhouse.Conn
}

const schemaDDL = `CREATE DATABASE IF NOT EXISTS reports`

const tableDDL = `
CREATE TABLE IF NOT EXISTS reports.cdrs (
  call_id         String,
  account_id      String,
  destination     String,
  cli             String,
  started_at      DateTime64(3, 'UTC'),
  ended_at        DateTime64(3, 'UTC'),
  charged_seconds Int64,
  end_reason      LowCardinality(String),
  trunk_id        LowCardinality(String),
  rate_per_sec    Decimal(14, 6),
  amount_minor    Int64,
  rate_missing    Bool,
  answer_state    LowCardinality(String) DEFAULT 'unknown',
  answered_at     DateTime64(3, 'UTC') DEFAULT toDateTime64(0, 3, 'UTC'),
  ingested_at     DateTime64(3, 'UTC') DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(ingested_at)
PARTITION BY toYYYYMM(started_at)
ORDER BY (account_id, started_at, call_id)`

// answerColumnDDL is idempotent so existing volumes gain the additive columns
// without touching 0001_init.sql (which is Postgres-only anyway).
var answerColumnDDL = []string{
	`ALTER TABLE reports.cdrs ADD COLUMN IF NOT EXISTS answer_state LowCardinality(String) DEFAULT 'unknown'`,
	`ALTER TABLE reports.cdrs ADD COLUMN IF NOT EXISTS answered_at DateTime64(3, 'UTC') DEFAULT toDateTime64(0, 3, 'UTC')`,
}

// cdrTTLDDL is the cdr data class retention (90 days) enforced by ClickHouse
// instead of a Go pruner. MODIFY TTL is idempotent. ClickHouse 24.10 rejects
// DateTime64 in a TTL expression, so started_at is cast to DateTime; second
// precision is irrelevant for a 90-day delete.
const cdrTTLDDL = `ALTER TABLE reports.cdrs MODIFY TTL toDateTime(started_at, 'UTC') + INTERVAL 90 DAY DELETE`

func Open(ctx context.Context, dsn string) (*Store, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	db, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Migrate(ctx context.Context) error {
	if err := s.db.Exec(ctx, schemaDDL); err != nil {
		return err
	}
	if err := s.db.Exec(ctx, tableDDL); err != nil {
		return err
	}
	for _, ddl := range answerColumnDDL {
		if err := s.db.Exec(ctx, ddl); err != nil {
			return err
		}
	}
	if err := s.db.Exec(ctx, cdrTTLDDL); err != nil {
		return err
	}
	return nil
}

func (s *Store) Insert(ctx context.Context, rows []CdrRow) error {
	if len(rows) == 0 {
		return nil
	}
	b, err := s.db.PrepareBatch(ctx, `INSERT INTO reports.cdrs
		(call_id, account_id, destination, cli, started_at, ended_at, charged_seconds,
		 end_reason, trunk_id, rate_per_sec, amount_minor, rate_missing, answer_state, answered_at)`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		state := r.AnswerState
		if state == "" {
			state = answerUnknown
		}
		answeredAt := r.AnsweredAt
		if answeredAt.IsZero() {
			answeredAt = time.UnixMilli(0).UTC()
		}
		if err := b.Append(r.CallID, r.AccountID, r.Destination, r.CLI, r.StartedAt, r.EndedAt,
			r.ChargedSeconds, r.EndReason, r.TrunkID, r.RatePerSec, r.AmountMinor, r.RateMissing,
			state, answeredAt); err != nil {
			_ = b.Abort()
			return err
		}
	}
	return b.Send()
}

func (f Filter) where() (string, []any) {
	clauses := []string{
		"started_at >= toDateTime64(?, 3, 'UTC')",
		"started_at < toDateTime64(?, 3, 'UTC')",
	}
	args := []any{f.From.UTC(), f.To.UTC()}
	if len(f.AccountIDs) > 0 {
		clauses = append(clauses, "account_id IN (?)")
		args = append(args, f.AccountIDs)
	}
	if f.DestinationPrefix != "" {
		clauses = append(clauses, "startsWith(destination, ?)")
		args = append(args, f.DestinationPrefix)
	}
	if f.TrunkID != "" {
		clauses = append(clauses, "trunk_id = ?")
		args = append(args, f.TrunkID)
	}
	if f.EndReason != "" {
		clauses = append(clauses, "end_reason = ?")
		args = append(args, f.EndReason)
	}
	return strings.Join(clauses, " AND "), args
}

func (s *Store) ListCdrs(ctx context.Context, f Filter, limit int, cur *Cursor) ([]CdrRow, error) {
	where, args := f.where()
	if cur != nil {
		where += " AND (started_at, call_id) < (toDateTime64(?, 3, 'UTC'), ?)"
		args = append(args, cur.StartedAt.UTC(), cur.CallID)
	}
	q := `SELECT call_id, account_id, destination, cli,
			toUnixTimestamp64Milli(started_at), toUnixTimestamp64Milli(ended_at),
			charged_seconds, end_reason, trunk_id, toString(rate_per_sec),
			amount_minor, rate_missing, answer_state, toUnixTimestamp64Milli(answered_at)
		FROM reports.cdrs FINAL
		WHERE ` + where + `
		ORDER BY started_at DESC, call_id DESC
		LIMIT ?`
	args = append(args, limit)

	rs, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	var out []CdrRow
	for rs.Next() {
		var r CdrRow
		var startMS, endMS, answeredMS int64
		if err := rs.Scan(&r.CallID, &r.AccountID, &r.Destination, &r.CLI,
			&startMS, &endMS, &r.ChargedSeconds, &r.EndReason, &r.TrunkID,
			&r.RatePerSec, &r.AmountMinor, &r.RateMissing, &r.AnswerState, &answeredMS); err != nil {
			return nil, err
		}
		r.StartedAt = time.UnixMilli(startMS).UTC()
		r.EndedAt = time.UnixMilli(endMS).UTC()
		r.AnsweredAt = time.UnixMilli(answeredMS).UTC()
		out = append(out, r)
	}
	return out, rs.Err()
}

func keyExpr(g GroupBy) (string, error) {
	switch g {
	case GroupDay:
		return "toString(toDate(started_at))", nil
	case GroupDestination:
		return "destination", nil
	case GroupAccount:
		return "account_id", nil
	case GroupTrunk:
		return "trunk_id", nil
	case GroupPrefix:
		return "left(destination, ?)", nil
	}
	return "", fmt.Errorf("unknown group_by %q", g)
}

func (s *Store) Summarize(ctx context.Context, f Filter, g GroupBy, prefixLen int) ([]SummaryRow, error) {
	key, err := keyExpr(g)
	if err != nil {
		return nil, err
	}
	where, args := f.where()
	if g == GroupPrefix {
		args = append([]any{uint8(prefixLen)}, args...)
	}
	q := `SELECT ` + key + ` AS k, count(), sum(charged_seconds), sum(amount_minor)
		FROM reports.cdrs FINAL
		WHERE ` + where + `
		GROUP BY k
		ORDER BY sum(amount_minor) DESC, k ASC`

	rs, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	var out []SummaryRow
	for rs.Next() {
		var row SummaryRow
		var calls uint64
		if err := rs.Scan(&row.Key, &calls, &row.Seconds, &row.AmountMinor); err != nil {
			return nil, err
		}
		row.Calls = int64(calls)
		out = append(out, row)
	}
	return out, rs.Err()
}
