package main

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	pb "omnifoni/catalogue/gen/cataloguepb"
)

func dsn() string {
	if s := os.Getenv("CATALOGUE_DSN"); s != "" {
		return s
	}
	return "postgres://postgres:dev-only@localhost:5432/catalogue"
}

var pool *pgxpool.Pool

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	pool, err = pgxpool.New(ctx, dsn())
	if err != nil {
		fmt.Fprintln(os.Stderr, "pool:", err)
		os.Exit(1)
	}
	if err := Migrate(ctx, pool); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func seed(t *testing.T, prefix, rate string) {
	t.Helper()
	_, err := NewServer(pool).PutRate(context.Background(),
		&pb.PutRateRequest{Prefix: prefix, RatePerSec: rate})
	if err != nil {
		t.Fatal(err)
	}
}

// TestLongestPrefixMatch: the golden prefix set resolves longest-prefix wins
// and clean misses, identical to the contract Charging consumes.
func TestLongestPrefixMatch(t *testing.T) {
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `TRUNCATE rates`); err != nil {
		t.Fatal(err)
	}
	seed(t, "1", "0.250000")
	seed(t, "27", "0.100000")
	seed(t, "2782", "0.050000")
	s := NewServer(pool)

	for _, c := range []struct {
		dest, wantPrefix, wantRate string
	}{
		{"27821234567", "2782", "0.050000"},
		{"27311234567", "27", "0.100000"},
		{"12125550123", "1", "0.250000"},
	} {
		r, err := s.GetRate(ctx, &pb.GetRateRequest{Destination: c.dest})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Found || r.MatchedPrefix != c.wantPrefix || r.RatePerSec != c.wantRate {
			t.Fatalf("%s: got %+v", c.dest, r)
		}
	}

	r, err := s.GetRate(ctx, &pb.GetRateRequest{Destination: "447900000000"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Found {
		t.Fatalf("want miss, got %+v", r)
	}

	// PutRate upserts: same prefix gets the new value.
	seed(t, "2782", "0.060000")
	r, err = s.GetRate(ctx, &pb.GetRateRequest{Destination: "27821234567"})
	if err != nil {
		t.Fatal(err)
	}
	if r.RatePerSec != "0.060000" {
		t.Fatalf("upsert failed: %+v", r)
	}
}

// TestServiceRateResolution: longest prefix wins, then the most specific
// network zone, and each service type resolves independently.
func TestServiceRateResolution(t *testing.T) {
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `TRUNCATE service_rates`); err != nil {
		t.Fatal(err)
	}
	s := NewServer(pool)
	put := func(req *pb.PutServiceRateRequest) {
		t.Helper()
		if _, err := s.PutServiceRate(ctx, req); err != nil {
			t.Fatalf("put %+v: %v", req, err)
		}
	}
	put(&pb.PutServiceRateRequest{Prefix: "27", ServiceType: "voice", Unit: "second", RateMinor: "0.100000", WholesaleRateMinor: "0.050000"})
	put(&pb.PutServiceRateRequest{Prefix: "2782", ServiceType: "voice", Unit: "second", NetworkZone: "roaming", RateMinor: "0.500000"})
	put(&pb.PutServiceRateRequest{Prefix: "27", ServiceType: "data", Unit: "kilobyte", RateMinor: "0.010000"})

	cases := []struct {
		dest, serviceType, zone string
		found                   bool
		prefix, rate, unit      string
	}{
		{"27821234567", "voice", "", true, "27", "0.100000", "second"},
		{"27821234567", "voice", "roaming", true, "2782", "0.500000", "second"},
		{"27821234567", "data", "", true, "27", "0.010000", "kilobyte"},
		{"27821234567", "sms", "", false, "", "", ""},
	}
	for _, c := range cases {
		got, err := s.ResolveServiceRate(ctx, &pb.ResolveServiceRateRequest{
			Destination: c.dest, ServiceType: c.serviceType, NetworkZone: c.zone})
		if err != nil {
			t.Fatalf("resolve %s/%s: %v", c.dest, c.serviceType, err)
		}
		if got.GetFound() != c.found || got.GetMatchedPrefix() != c.prefix ||
			got.GetRateMinor() != c.rate || got.GetUnit() != c.unit {
			t.Fatalf("%s/%s/%s = %+v", c.dest, c.serviceType, c.zone, got)
		}
	}
}
