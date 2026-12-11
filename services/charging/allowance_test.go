package main

import (
	"context"
	"testing"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
	pb "omnifoni/charging/gen/chargingpb"
)

func authorizeReq(t *testing.T, req *pb.AuthorizeRequest) *pb.AuthorizeResponse {
	t.Helper()
	resp, err := NewServer(pool, catClient).Authorize(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func chargeReq(t *testing.T, req *pb.ChargeRequest) *pb.ChargeResponse {
	t.Helper()
	resp, err := NewServer(pool, catClient).Charge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func grant(t *testing.T, req *pb.GrantAllowanceRequest) *pb.AllowanceBucket {
	t.Helper()
	resp, err := NewServer(pool, catClient).GrantAllowance(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetBucket()
}

func balanceOf(t *testing.T, account string) int64 {
	t.Helper()
	var balance int64
	if err := pool.QueryRow(context.Background(),
		`SELECT balance FROM accounts WHERE account_id = $1`, account).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	return balance
}

func TestAllowanceConsumedBeforeWallet(t *testing.T) {
	truncate(t)
	acc := seed(t, 1000)
	// Destination 2782 is 0.05 minor units per second.
	grant(t, &pb.GrantAllowanceRequest{AccountId: acc, BucketType: "voice_seconds", GrantedUnits: 100, Priority: 10})

	resp := authorizeReq(t, &pb.AuthorizeRequest{AccountId: acc, Destination: "27821234567"})
	if !resp.GetAllow() || resp.GetAllowanceUnits() != 100 || resp.GetUnit() != "second" {
		t.Fatalf("authorize: %+v", resp)
	}
	// 100 bundle seconds + floor(1000 / 0.05) wallet seconds.
	if resp.GetMaxUnits() != 20100 || resp.GetMaxSeconds() != 20100 {
		t.Fatalf("max_units = %d, max_seconds = %d", resp.GetMaxUnits(), resp.GetMaxSeconds())
	}
	session := resp.GetSessionId()

	first := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 50})
	if !first.GetApplied() || first.GetAllowanceUsed() != 50 || balanceOf(t, acc) != 1000 {
		t.Fatalf("bundle-only charge: %+v balance=%d", first, balanceOf(t, acc))
	}
	second := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 150})
	// 50 more bundle seconds, then 50 wallet seconds at 0.05 = 3 (2.5 rounds away).
	if !second.GetApplied() || second.GetAllowanceUsed() != 100 || balanceOf(t, acc) != 997 {
		t.Fatalf("mixed charge: %+v balance=%d", second, balanceOf(t, acc))
	}
	if third := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 150}); third.GetApplied() {
		t.Fatalf("replayed total applied again: %+v", third)
	}
}

func TestOOBCapBoundsWalletSpend(t *testing.T) {
	truncate(t)
	acc := seed(t, 1000)
	s := NewServer(pool, catClient)
	if _, err := s.SetOOBSpendCap(context.Background(), &pb.SetOOBSpendCapRequest{AccountId: acc, CapMinor: 20}); err != nil {
		t.Fatal(err)
	}
	// 20 minor at 0.05/s = 400 s of wallet-funded media.
	resp := authorizeReq(t, &pb.AuthorizeRequest{AccountId: acc, Destination: "27821234567"})
	if !resp.GetAllow() || resp.GetMaxUnits() != 400 || resp.GetOobCapMinor() != 20 {
		t.Fatalf("capped authorize: %+v", resp)
	}
	session := resp.GetSessionId()
	if denied := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 500}); !denied.GetDenied() || balanceOf(t, acc) != 1000 {
		t.Fatalf("over-cap charge not denied: %+v balance=%d", denied, balanceOf(t, acc))
	}
	if ok := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 300}); !ok.GetApplied() || balanceOf(t, acc) != 985 {
		t.Fatalf("under-cap charge: %+v balance=%d", ok, balanceOf(t, acc))
	}
	// Remaining cap is 5 minor -> 100 s.
	resp = authorizeReq(t, &pb.AuthorizeRequest{AccountId: acc, Destination: "27821234567"})
	if resp.GetMaxUnits() != 100 {
		t.Fatalf("remaining cap max = %d, want 100", resp.GetMaxUnits())
	}
	session = resp.GetSessionId()
	if ok := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 100}); !ok.GetApplied() {
		t.Fatalf("final cap charge: %+v", ok)
	}
	if denied := chargeReq(t, &pb.ChargeRequest{SessionId: session, TotalSeconds: 120}); !denied.GetDenied() {
		t.Fatalf("exhausted cap not denied: %+v", denied)
	}
}

func TestDataServiceMetersKilobytesWithMSISDNScopedBucket(t *testing.T) {
	truncate(t)
	acc := seed(t, 1000)
	ctx := context.Background()
	if _, err := catClient.PutServiceRate(ctx, &cataloguepb.PutServiceRateRequest{
		Prefix: "27", ServiceType: "data", Unit: "kilobyte", RateMinor: "0.010000"}); err != nil {
		t.Fatal(err)
	}
	const msisdn = "27821112222"
	grant(t, &pb.GrantAllowanceRequest{AccountId: acc, Msisdn: msisdn, BucketType: "data_bytes", GrantedUnits: 1000})

	resp := authorizeReq(t, &pb.AuthorizeRequest{AccountId: acc, Destination: "27821234567",
		ServiceType: "data", Msisdn: msisdn})
	if !resp.GetAllow() || resp.GetUnit() != "kilobyte" || resp.GetAllowanceUnits() != 1000 {
		t.Fatalf("data authorize: %+v", resp)
	}
	// 1000 KB bundle + floor(1000 / 0.01) KB wallet = 101000.
	if resp.GetMaxUnits() != 101000 || resp.GetMaxSeconds() != 0 {
		t.Fatalf("data max = %d seconds=%d", resp.GetMaxUnits(), resp.GetMaxSeconds())
	}
	charged := chargeReq(t, &pb.ChargeRequest{SessionId: resp.GetSessionId(), TotalUnits: 500})
	if !charged.GetApplied() || charged.GetAllowanceUsed() != 500 || balanceOf(t, acc) != 1000 {
		t.Fatalf("data charge: %+v balance=%d", charged, balanceOf(t, acc))
	}

	// The bucket is scoped to the MSISDN: another number sees no allowance.
	other := authorizeReq(t, &pb.AuthorizeRequest{AccountId: acc, Destination: "27821234567",
		ServiceType: "data", Msisdn: "27829998888"})
	if other.GetAllowanceUnits() != 0 {
		t.Fatalf("foreign MSISDN saw the bucket: %+v", other)
	}
}

func TestAllowanceRolloverCarriesRemainder(t *testing.T) {
	truncate(t)
	acc := seed(t, 0)
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`INSERT INTO allowance_buckets
		     (account_id, bucket_type, priority, granted_units, used_units, rollover_policy,
		      rollover_cap_units, expires_at)
		 VALUES ($1, 'data_bytes', 5, 300, 100, 'carry_over_capped', 150, now() - interval '1 hour')`,
		acc); err != nil {
		t.Fatal(err)
	}
	if err := rolloverExpired(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var expired, carried int64
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM allowance_buckets WHERE account_id = $1 AND expired_at IS NOT NULL`, acc).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(SUM(granted_units), 0) FROM allowance_buckets
		 WHERE account_id = $1 AND expired_at IS NULL AND expires_at > now()`, acc).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	// 200 remaining, capped at 150.
	if expired != 1 || carried != 150 {
		t.Fatalf("expired = %d, carried = %d (want 1, 150)", expired, carried)
	}
	// A second tick is a no-op: the expired bucket is not carried twice.
	if err := rolloverExpired(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(SUM(granted_units), 0) FROM allowance_buckets WHERE account_id = $1 AND expired_at IS NULL`, acc).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	if carried != 150 {
		t.Fatalf("second rollover carried again: %d", carried)
	}
}
