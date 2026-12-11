package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/charging/gen/chargingpb"
)

// unitFor maps a service type to the metering unit and the allowance bucket
// it consumes. VAS has no default bucket.
func unitFor(serviceType string) (unit, bucketType string) {
	switch serviceType {
	case "sms":
		return "message", "sms_units"
	case "data", "fttx":
		return "kilobyte", "data_bytes"
	case "vas":
		return "event", ""
	}
	return "second", "voice_seconds"
}

func bucketTypeForUnit(unit string) string {
	switch unit {
	case "message":
		return "sms_units"
	case "kilobyte":
		return "data_bytes"
	case "second":
		return "voice_seconds"
	}
	return ""
}

var allowanceBucketTypes = map[string]bool{"voice_seconds": true, "sms_units": true, "data_bytes": true}
var rolloverPolicies = map[string]bool{"none": true, "carry_over": true, "carry_over_capped": true}

// allowanceAvailable sums the spendable units of active buckets, in priority
// order is irrelevant for a sum. A session without an MSISDN only sees global
// buckets; with one it also sees that subscriber's buckets.
func allowanceAvailable(ctx context.Context, tx pgx.Tx, accountID, msisdn, bucketType string) (int64, error) {
	if bucketType == "" {
		return 0, nil
	}
	var units int64
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(SUM(granted_units + rollover_units - used_units), 0)
		 FROM allowance_buckets
		 WHERE account_id = $1 AND bucket_type = $2
		   AND (msisdn = '' OR ($3 <> '' AND msisdn = $3))
		   AND valid_from <= now() AND (expires_at IS NULL OR expires_at > now())
		   AND expired_at IS NULL`, accountID, bucketType, msisdn).Scan(&units)
	return units, err
}

// consumeAllowance takes delta units from the highest-priority active buckets
// and returns how many it covered.
func consumeAllowance(ctx context.Context, tx pgx.Tx, accountID, msisdn, bucketType string, delta int64) (int64, error) {
	if bucketType == "" || delta <= 0 {
		return 0, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT bucket_id::text, granted_units + rollover_units - used_units
		 FROM allowance_buckets
		 WHERE account_id = $1 AND bucket_type = $2
		   AND (msisdn = '' OR ($3 <> '' AND msisdn = $3))
		   AND valid_from <= now() AND (expires_at IS NULL OR expires_at > now())
		   AND expired_at IS NULL AND granted_units + rollover_units > used_units
		 ORDER BY priority, expires_at NULLS LAST, created_at
		 FOR UPDATE`, accountID, bucketType, msisdn)
	if err != nil {
		return 0, err
	}
	type bucket struct {
		id        string
		remaining int64
	}
	var buckets []bucket
	for rows.Next() {
		var b bucket
		if err := rows.Scan(&b.id, &b.remaining); err != nil {
			rows.Close()
			return 0, err
		}
		buckets = append(buckets, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	used := int64(0)
	for _, b := range buckets {
		if delta <= 0 {
			break
		}
		take := b.remaining
		if take > delta {
			take = delta
		}
		if _, err := tx.Exec(ctx,
			`UPDATE allowance_buckets SET used_units = used_units + $2 WHERE bucket_id = $1::uuid`, b.id, take); err != nil {
			return 0, err
		}
		used += take
		delta -= take
	}
	return used, nil
}

// oobSnapshot returns the cap and month-to-date out-of-bundle spend (0,0 when
// no cap is configured).
func oobSnapshot(ctx context.Context, tx pgx.Tx, accountID, msisdn string) (capMinor, spentMinor int64, err error) {
	err = tx.QueryRow(ctx,
		`SELECT cap_minor, spent_minor FROM oob_spend_caps WHERE account_id = $1 AND msisdn = $2`,
		accountID, msisdn).Scan(&capMinor, &spentMinor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	return capMinor, spentMinor, err
}

// addOOBSpend records wallet spend against the cap, resetting the period on a
// new calendar month.
func addOOBSpend(ctx context.Context, tx pgx.Tx, accountID, msisdn string, cost int64) error {
	if cost <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE oob_spend_caps
		 SET spent_minor = CASE WHEN period_start < date_trunc('month', now()) THEN $3 ELSE spent_minor + $3 END,
		     period_start = date_trunc('month', now()), updated_at = now()
		 WHERE account_id = $1 AND msisdn = $2`, accountID, msisdn, cost)
	return err
}

func (s *Server) GrantAllowance(ctx context.Context, req *pb.GrantAllowanceRequest) (*pb.GrantAllowanceResponse, error) {
	if req.GetAccountId() == "" || !allowanceBucketTypes[req.GetBucketType()] || req.GetGrantedUnits() < 0 {
		return nil, status.Error(codes.InvalidArgument, "account_id, bucket_type(voice_seconds|sms_units|data_bytes) and granted_units >= 0 required")
	}
	policy := req.GetRolloverPolicy()
	if policy == "" {
		policy = "none"
	}
	if !rolloverPolicies[policy] {
		return nil, status.Error(codes.InvalidArgument, "invalid rollover_policy")
	}
	var expiresAt *time.Time
	if req.GetExpiresAtMs() > 0 {
		t := time.UnixMilli(req.GetExpiresAtMs())
		if !t.After(time.Now()) {
			return nil, status.Error(codes.InvalidArgument, "expires_at_ms must be in the future")
		}
		expiresAt = &t
	}
	b := &pb.AllowanceBucket{
		AccountId: req.GetAccountId(), Msisdn: req.GetMsisdn(), BucketType: req.GetBucketType(),
		Priority: req.GetPriority(), GrantedUnits: req.GetGrantedUnits(),
		RolloverPolicy: policy, RolloverCapUnits: req.GetRolloverCapUnits(),
	}
	var expires any
	if expiresAt != nil {
		expires = *expiresAt
	}
	var validFrom time.Time
	var expiresOut *time.Time
	err := s.pool.QueryRow(ctx,
		`INSERT INTO allowance_buckets
		     (account_id, msisdn, bucket_type, priority, granted_units, expires_at, rollover_policy, rollover_cap_units)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 RETURNING bucket_id::text, valid_from, expires_at`,
		req.GetAccountId(), req.GetMsisdn(), req.GetBucketType(), req.GetPriority(),
		req.GetGrantedUnits(), expires, policy, req.GetRolloverCapUnits()).
		Scan(&b.BucketId, &validFrom, &expiresOut)
	if err != nil {
		return nil, status.Error(codes.Internal, "grant allowance failed")
	}
	b.ValidFromMs = validFrom.UnixMilli()
	if expiresOut != nil {
		b.ExpiresAtMs = expiresOut.UnixMilli()
	}
	return &pb.GrantAllowanceResponse{Bucket: b}, nil
}

// grantScan reads the bucket columns shared by the read RPCs.
const allowanceColumns = `bucket_id::text, account_id, msisdn, bucket_type, priority,
	granted_units, used_units, rollover_units, rollover_policy, rollover_cap_units,
	valid_from, COALESCE(expires_at, to_timestamp(0)), COALESCE(expired_at, to_timestamp(0))`

func scanAllowance(row pgx.Row) (*pb.AllowanceBucket, error) {
	var b pb.AllowanceBucket
	var validFrom, expires, expired time.Time
	if err := row.Scan(&b.BucketId, &b.AccountId, &b.Msisdn, &b.BucketType, &b.Priority,
		&b.GrantedUnits, &b.UsedUnits, &b.RolloverUnits, &b.RolloverPolicy, &b.RolloverCapUnits,
		&validFrom, &expires, &expired); err != nil {
		return nil, err
	}
	b.ValidFromMs = validFrom.UnixMilli()
	if !expires.IsZero() && expires.Unix() > 0 {
		b.ExpiresAtMs = expires.UnixMilli()
	}
	if expired.Unix() > 0 {
		b.ExpiredAtMs = expired.UnixMilli()
	}
	return &b, nil
}

func (s *Server) ListAllowances(ctx context.Context, req *pb.ListAllowancesRequest) (*pb.ListAllowancesResponse, error) {
	if req.GetAccountId() == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	query := `SELECT ` + allowanceColumns + ` FROM allowance_buckets WHERE account_id = $1`
	args := []any{req.GetAccountId()}
	if req.GetMsisdn() != "" {
		args = append(args, req.GetMsisdn())
		query += ` AND msisdn = $2`
	}
	if req.GetBucketType() != "" {
		if !allowanceBucketTypes[req.GetBucketType()] {
			return nil, status.Error(codes.InvalidArgument, "invalid bucket_type")
		}
		args = append(args, req.GetBucketType())
		query += ` AND bucket_type = $` + strconv.Itoa(len(args))
	}
	query += ` ORDER BY priority, created_at`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, status.Error(codes.Internal, "list allowances failed")
	}
	defer rows.Close()
	out := &pb.ListAllowancesResponse{Buckets: []*pb.AllowanceBucket{}}
	for rows.Next() {
		b, err := scanAllowance(rows)
		if err != nil {
			return nil, status.Error(codes.Internal, "list allowances failed")
		}
		out.Buckets = append(out.Buckets, b)
	}
	return out, rows.Err()
}

func (s *Server) SetOOBSpendCap(ctx context.Context, req *pb.SetOOBSpendCapRequest) (*pb.SetOOBSpendCapResponse, error) {
	if req.GetAccountId() == "" {
		return nil, status.Error(codes.InvalidArgument, "account_id required")
	}
	if req.GetCapMinor() < 0 {
		if _, err := s.pool.Exec(ctx,
			`DELETE FROM oob_spend_caps WHERE account_id = $1 AND msisdn = $2`,
			req.GetAccountId(), req.GetMsisdn()); err != nil {
			return nil, status.Error(codes.Internal, "remove oob cap failed")
		}
		return &pb.SetOOBSpendCapResponse{}, nil
	}
	var capMinor, spent int64
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO oob_spend_caps (account_id, msisdn, cap_minor)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (account_id, msisdn) DO UPDATE SET cap_minor = EXCLUDED.cap_minor, updated_at = now()
		 RETURNING cap_minor, spent_minor`,
		req.GetAccountId(), req.GetMsisdn(), req.GetCapMinor()).Scan(&capMinor, &spent); err != nil {
		return nil, status.Error(codes.Internal, "set oob cap failed")
	}
	return &pb.SetOOBSpendCapResponse{CapMinor: capMinor, SpentMinor: spent}, nil
}

// rolloverInterval parses CHARGING_ROLLOVER_INTERVAL: empty or 0 disables.
func rolloverInterval(getenv func(string) string) (time.Duration, error) {
	raw := getenv("CHARGING_ROLLOVER_INTERVAL")
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, errors.New("CHARGING_ROLLOVER_INTERVAL must be a non-negative duration")
	}
	return d, nil
}

// RunAllowanceRollover expires buckets on a ticker and carries their remainder
// forward according to the policy (ICASA-style rollover).
func RunAllowanceRollover(ctx context.Context, pool *pgxpool.Pool, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := rolloverExpired(ctx, pool); err != nil {
				slog.ErrorContext(ctx, "allowance rollover failed", "err", err)
			}
		}
	}
}

// rolloverExpired expires every due bucket once and inserts the carried-over
// remainder as a new 30-day bucket. The expiry update and the insert are one
// statement, so a crash cannot both keep the old bucket and create the new one.
func rolloverExpired(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		WITH expired AS (
		    UPDATE allowance_buckets SET expired_at = now()
		    WHERE expires_at <= now() AND expired_at IS NULL
		    RETURNING account_id, msisdn, bucket_type, priority, rollover_policy,
		              rollover_cap_units,
		              GREATEST(granted_units + rollover_units - used_units, 0) AS remaining
		)
		INSERT INTO allowance_buckets
		    (account_id, msisdn, bucket_type, priority, granted_units, rollover_policy,
		     rollover_cap_units, expires_at)
		SELECT account_id, msisdn, bucket_type, priority,
		       LEAST(remaining, COALESCE(NULLIF(rollover_cap_units, 0), remaining)),
		       rollover_policy, rollover_cap_units, now() + interval '30 days'
		FROM expired
		WHERE rollover_policy <> 'none' AND remaining > 0`)
	return err
}
