package main

import (
	"context"
	"embed"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	pb "omnifoni/catalogue/gen/cataloguepb"
	"omnifoni/changeaudit"
	"omnifoni/dbmigrate"
	"omnifoni/observability"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Server serves rate lookups against the catalogue DB.
type Server struct {
	pb.UnimplementedCatalogueServer
	pool *pgxpool.Pool
}

func NewServer(pool *pgxpool.Pool) *Server { return &Server{pool: pool} }

// Migrate applies the schema. Idempotent, safe to run at boot.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return dbmigrate.Run(ctx, pool, migrationsFS, "migrations")
}

// GetRate resolves the longest-prefix rate for a destination. The empty prefix
// is a legal catch-all matching every destination.
func (s *Server) GetRate(ctx context.Context, req *pb.GetRateRequest) (resp *pb.GetRateResponse, err error) {
	ctx, span := otel.Tracer("omnifoni/catalogue").Start(ctx, "catalogue.get_rate",
		trace.WithAttributes(attribute.String("destination", observability.Mask(req.GetDestination()))))
	defer func() {
		if resp != nil {
			span.SetAttributes(
				attribute.String("matched_prefix", resp.GetMatchedPrefix()),
				attribute.String("rate_per_sec", resp.GetRatePerSec()))
		}
		span.End()
	}()
	if req.GetDestination() == "" {
		return &pb.GetRateResponse{Found: false}, nil
	}
	var prefix, rate string
	err = s.pool.QueryRow(ctx,
		`SELECT prefix, rate_per_sec::text FROM rates
		 WHERE LEFT($1, LENGTH(prefix)) = prefix
		 ORDER BY LENGTH(prefix) DESC LIMIT 1`,
		req.GetDestination()).Scan(&prefix, &rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return &pb.GetRateResponse{Found: false}, nil
	}
	if err != nil {
		return nil, err
	}
	return &pb.GetRateResponse{Found: true, MatchedPrefix: prefix, RatePerSec: rate}, nil
}

// PutRate upserts one rate row.
func (s *Server) PutRate(ctx context.Context, req *pb.PutRateRequest) (*pb.PutRateResponse, error) {
	if req.GetPrefix() == "" || req.GetRatePerSec() == "" {
		return nil, errors.New("prefix and rate_per_sec required")
	}
	event := systemChangeEvent("rate", req.GetPrefix(), observability.RequestIDFrom(ctx))
	if err := mutateRate(ctx, s.pool, event, &rateJSON{Prefix: req.GetPrefix(), RatePerSec: req.GetRatePerSec()}); err != nil {
		return nil, err
	}
	return &pb.PutRateResponse{}, nil
}

// peakHours are UTC: 08:00-18:00 South African standard time. Rates can be
// defined per window, so the boundary is a policy constant, not a schema one.
func todWindow(at time.Time) string {
	if hour := at.UTC().Hour(); hour >= 6 && hour < 16 {
		return "peak"
	}
	return "off_peak"
}

var serviceRateTypes = map[string]bool{"voice": true, "sms": true, "data": true, "vas": true, "fttx": true}
var serviceRateUnits = map[string]bool{"second": true, "message": true, "kilobyte": true, "event": true}
var serviceRateZones = map[string]bool{"any": true, "on_net": true, "off_net": true, "national": true, "international": true, "roaming": true}
var serviceRateWindows = map[string]bool{"any": true, "peak": true, "off_peak": true}

// ResolveServiceRate picks the most specific active rate for a service, with
// longest-prefix winning before zone and time-of-day specificity.
func (s *Server) ResolveServiceRate(ctx context.Context, req *pb.ResolveServiceRateRequest) (resp *pb.ResolveServiceRateResponse, err error) {
	ctx, span := otel.Tracer("omnifoni/catalogue").Start(ctx, "catalogue.resolve_service_rate",
		trace.WithAttributes(
			attribute.String("destination", observability.Mask(req.GetDestination())),
			attribute.String("service_type", req.GetServiceType())))
	defer span.End()
	serviceType := req.GetServiceType()
	if serviceType == "" {
		serviceType = "voice"
	}
	if !serviceRateTypes[serviceType] {
		return &pb.ResolveServiceRateResponse{Found: false}, nil
	}
	zone := req.GetNetworkZone()
	if zone == "" {
		zone = "any"
	}
	if !serviceRateZones[zone] {
		return &pb.ResolveServiceRateResponse{Found: false}, nil
	}
	at := time.Now()
	if req.GetAtMs() > 0 {
		at = time.UnixMilli(req.GetAtMs())
	}
	window := todWindow(at)
	if req.GetDestination() == "" {
		return &pb.ResolveServiceRateResponse{Found: false}, nil
	}
	var prefix, rate, wholesale, unit, matchedType, matchedZone, matchedWindow string
	err = s.pool.QueryRow(ctx,
		`SELECT prefix, rate_minor::text, COALESCE(wholesale_rate_minor::text, ''), unit,
		        service_type, network_zone, tod_window
		 FROM service_rates
		 WHERE service_type = $1 AND LEFT($2, LENGTH(prefix)) = prefix
		   AND network_zone IN ('any', $3) AND tod_window IN ('any', $4)
		   AND effective_from <= $5 AND (effective_to IS NULL OR effective_to > $5)
		 ORDER BY LENGTH(prefix) DESC, (network_zone = $3) DESC, (tod_window = $4) DESC,
		          effective_from DESC
		 LIMIT 1`,
		serviceType, req.GetDestination(), zone, window, at).Scan(
		&prefix, &rate, &wholesale, &unit, &matchedType, &matchedZone, &matchedWindow)
	if errors.Is(err, pgx.ErrNoRows) {
		return &pb.ResolveServiceRateResponse{Found: false}, nil
	}
	if err != nil {
		return nil, err
	}
	return &pb.ResolveServiceRateResponse{
		Found: true, MatchedPrefix: prefix, RateMinor: rate, WholesaleRateMinor: wholesale,
		Unit: unit, ServiceType: matchedType, NetworkZone: matchedZone, TodWindow: matchedWindow,
	}, nil
}

// PutServiceRate expires the current row for the same dimensions and inserts a
// new effective one, recording the change in the audit trail.
func (s *Server) PutServiceRate(ctx context.Context, req *pb.PutServiceRateRequest) (*pb.PutServiceRateResponse, error) {
	if req.GetPrefix() == "" || req.GetRateMinor() == "" {
		return nil, errors.New("prefix and rate_minor required")
	}
	if !serviceRateTypes[req.GetServiceType()] || !serviceRateUnits[req.GetUnit()] {
		return nil, errors.New("service_type(voice|sms|data|vas) and unit(second|message|kilobyte|event) required")
	}
	zone, window := req.GetNetworkZone(), req.GetTodWindow()
	if zone == "" {
		zone = "any"
	}
	if window == "" {
		window = "any"
	}
	if !serviceRateZones[zone] || !serviceRateWindows[window] {
		return nil, errors.New("invalid network_zone or tod_window")
	}
	key := strings.Join([]string{req.GetPrefix(), req.GetServiceType(), zone, window}, "|")
	event := systemChangeEvent("service_rate", key, observability.RequestIDFrom(ctx))
	after := map[string]string{
		"prefix": req.GetPrefix(), "service_type": req.GetServiceType(), "unit": req.GetUnit(),
		"network_zone": zone, "tod_window": window, "rate_minor": req.GetRateMinor(),
		"wholesale_rate_minor": req.GetWholesaleRateMinor(),
	}
	if err := changeaudit.Apply(ctx, s.pool, event, func(tx pgx.Tx) (any, any, bool, error) {
		if _, err := tx.Exec(ctx,
			`UPDATE service_rates SET effective_to = now()
			 WHERE prefix = $1 AND service_type = $2 AND network_zone = $3
			   AND tod_window = $4 AND effective_to IS NULL`,
			req.GetPrefix(), req.GetServiceType(), zone, window); err != nil {
			return nil, nil, false, err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO service_rates
			     (prefix, service_type, unit, network_zone, tod_window, rate_minor, wholesale_rate_minor)
			 VALUES ($1, $2, $3, $4, $5, $6::numeric, NULLIF($7, '')::numeric)`,
			req.GetPrefix(), req.GetServiceType(), req.GetUnit(), zone, window,
			req.GetRateMinor(), req.GetWholesaleRateMinor()); err != nil {
			return nil, nil, false, err
		}
		return nil, after, true, nil
	}); err != nil {
		return nil, err
	}
	return &pb.PutServiceRateResponse{}, nil
}

// ListFTTXBillables returns active FTTx access lines and the monthly rental of
// the rate card effective at the start of the period. Lines without a linked
// service account or an applicable rate card are still returned (zero
// amount); billing skips them.
func (s *Server) ListFTTXBillables(ctx context.Context, req *pb.ListFTTXBillablesRequest) (*pb.ListFTTXBillablesResponse, error) {
	period := req.GetPeriod()
	start, err := time.Parse("2006-01", period)
	if err != nil || len(period) != 7 {
		return nil, errors.New("period must be YYYY-MM")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT f.access_id::text, COALESCE(svc.account_id, ''), f.fttx_type,
		       COALESCE(rc.speed_profile, ''), COALESCE(rc.monthly_rental_minor, 0),
		       COALESCE(rc.data_cap_bytes, 0), COALESCE(rc.fup_throttle_kbps, 0),
		       COALESCE(rc.rate_id::text, ''), $1
		FROM fttx_access_lines f
		LEFT JOIN services svc ON svc.service_id = f.service_id
		LEFT JOIN LATERAL (
		    SELECT rate_id, speed_profile, monthly_rental_minor, data_cap_bytes, fup_throttle_kbps
		    FROM fttx_rate_cards
		    WHERE fttx_type = f.fttx_type
		      AND effective_from < $3
		      AND (effective_to IS NULL OR effective_to > $2)
		    ORDER BY effective_from DESC
		    LIMIT 1
		) rc ON true
		WHERE f.access_status = 'active'
		ORDER BY f.access_id`, period, start.UTC(), start.AddDate(0, 1, 0).UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	resp := &pb.ListFTTXBillablesResponse{}
	for rows.Next() {
		var b pb.FTTXBillable
		if err := rows.Scan(&b.AccessId, &b.AccountId, &b.FttxType, &b.SpeedProfile,
			&b.MonthlyRentalMinor, &b.DataCapBytes, &b.FupThrottleKbps, &b.RateId, &b.Period); err != nil {
			return nil, err
		}
		resp.Billables = append(resp.Billables, &b)
	}
	return resp, rows.Err()
}
