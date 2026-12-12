package main

import (
	"context"
	"embed"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/dbmigrate"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies pending migrations. Idempotent, safe to run at boot.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return dbmigrate.Run(ctx, pool, migrationsFS, "migrations")
}

// WebhookRequest is the normalized payment event every gateway adapter
// produces. AmountMinor is integer minor units (1/10000 currency).
type WebhookRequest struct {
	ID          string `json:"id"`           // gateway event id, used for idempotency
	AccountID   string `json:"account_id"`   // Omni-Foní account
	Gateway     string `json:"gateway"`      // stripe | payfast | paypal | paystack
	AmountMinor int64  `json:"amount_minor"` // integer minor units (1/10000 currency)
}

// GatewayConfig carries the per-gateway verification material. Every field
// defaults to empty, and an adapter with no configured secret refuses events
// (fail closed) rather than accepting unverified money.
type GatewayConfig struct {
	StripeSecret string

	PayFastPassphrase string
	PayFastMerchantID string
	PayFastSandbox    bool
	// PayFastValidateIP enables the source-IP check against PayFast's hosts.
	// Only meaningful when the service is directly exposed: behind a proxy the
	// peer address is the proxy, so it defaults off and the server
	// confirmation is the authoritative check.
	PayFastValidateIP bool

	PaystackSecret string

	PayPalWebhookID string
}

// WebhookServer records gateway payments idempotently by event id.
type WebhookServer struct {
	pool *pgxpool.Pool
	cfg  GatewayConfig

	// payfastClient and payfastValidateURL are overridable in tests.
	payfastClient      *http.Client
	payfastValidateURL string

	// paypalCerts resolves the certificate named by paypal-cert-url.
	paypalCerts certFetcher
}

// NewWebhookServer builds a server with the production adapters wired.
func NewWebhookServer(pool *pgxpool.Pool, cfg GatewayConfig) *WebhookServer {
	s := &WebhookServer{
		pool:          pool,
		cfg:           cfg,
		payfastClient: &http.Client{Timeout: payfastTimeout},
		paypalCerts:   newHTTPCertFetcher(),
	}
	if cfg.PayFastSandbox {
		s.payfastValidateURL = payfastSandboxValidateURL
	} else {
		s.payfastValidateURL = payfastValidateURL
	}
	return s
}

// webhookError carries the HTTP status an adapter failure maps to.
type webhookError struct {
	status int
	msg    string
}

func (e *webhookError) Error() string { return e.msg }

func errBad(msg string) error     { return &webhookError{http.StatusBadRequest, msg} }
func errUnauth(msg string) error  { return &webhookError{http.StatusUnauthorized, msg} }
func errUnavail(msg string) error { return &webhookError{http.StatusServiceUnavailable, msg} }

// errIgnored marks a well-formed event that is not a completed payment; it is
// acknowledged with 200 and records nothing.
var errIgnored = errors.New("event ignored")

// RecordPayment dispatches on the gateway path segment, verifies the event
// with that gateway's scheme, then inserts the payment keyed by the gateway
// event id; a replay returns 200 with no second row.
func (s *WebhookServer) RecordPayment(w http.ResponseWriter, r *http.Request) {
	gateway := r.PathValue("gateway")
	if gateway == "" {
		gateway = "stripe"
	}
	if !s.gatewayEnabled(r.Context(), gateway) {
		http.Error(w, "gateway disabled", http.StatusServiceUnavailable)
		return
	}
	body, err := readBody(r)
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	req, err := s.parse(r, body)
	if errors.Is(err, errIgnored) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err != nil {
		status := http.StatusBadRequest
		var we *webhookError
		if errors.As(err, &we) {
			status = we.status
		}
		slog.WarnContext(r.Context(), "webhook rejected", "gateway", r.PathValue("gateway"), "err", err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	tag, err := s.pool.Exec(r.Context(),
		`INSERT INTO payments (event_id, account_id, gateway, amount_minor)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (event_id) DO NOTHING`,
		req.ID, req.AccountID, req.Gateway, req.AmountMinor)
	if err != nil {
		slog.ErrorContext(r.Context(), "payment insert", "err", err)
		http.Error(w, "internal", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		slog.InfoContext(r.Context(), "webhook replay absorbed", "event", req.ID, "gateway", req.Gateway)
	}
	w.WriteHeader(http.StatusOK)
}

func (s *WebhookServer) parse(r *http.Request, body []byte) (*WebhookRequest, error) {
	gateway := r.PathValue("gateway")
	if gateway == "" {
		// Direct handler use (tests, or a mount without the path pattern):
		// keep the historical Stripe default.
		gateway = "stripe"
	}
	switch gateway {
	case "stripe":
		return s.parseStripe(r, body)
	case "payfast":
		return s.parsePayFast(r, body)
	case "paypal":
		return s.parsePayPal(r, body)
	case "paystack":
		return s.parsePaystack(r, body)
	default:
		return nil, &webhookError{http.StatusNotFound, "unknown gateway"}
	}
}

// gatewayEnabled honours the admin facade's on/off switch. A missing row or a
// read failure leaves the gateway enabled: only an explicit disable blocks it.
func (s *WebhookServer) gatewayEnabled(ctx context.Context, gateway string) bool {
	var enabled bool
	err := s.pool.QueryRow(ctx,
		`SELECT enabled FROM payment_gateway_settings WHERE gateway = $1`, gateway).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	if err != nil {
		slog.ErrorContext(ctx, "gateway setting read failed", "gateway", gateway, "err", err)
		return true
	}
	return enabled
}

// maxBody bounds webhook payloads; anything larger is refused unread.
const maxBody = 1 << 16

func readBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(io.LimitReader(r.Body, maxBody))
}

// majorToMinor converts a decimal major-unit amount ("123.45") into integer
// minor units with the given scale (4 for Omni-Foní money). Extra precision is
// rounded half away from zero; overflow and malformed input are errors.
func majorToMinor(s string, scale int) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty amount")
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	if intPart == "" {
		intPart = "0"
	}
	for _, c := range intPart + frac {
		if c < '0' || c > '9' {
			return 0, errors.New("malformed amount")
		}
	}
	// Keep exactly scale fraction digits, rounding on the first dropped one.
	roundUp := false
	if len(frac) > scale {
		roundUp = frac[scale] >= '5'
		frac = frac[:scale]
	}
	for len(frac) < scale {
		frac += "0"
	}
	v, err := parseScaled(intPart + frac)
	if err != nil {
		return 0, err
	}
	if roundUp {
		if v == math.MaxInt64 {
			return 0, errors.New("amount out of range")
		}
		v++
	}
	if neg {
		v = -v
	}
	return v, nil
}

func parseScaled(digits string) (int64, error) {
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errors.New("amount out of range")
	}
	return v, nil
}
