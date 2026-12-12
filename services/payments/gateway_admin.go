package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Admin HTTP facade for payment-gateway configuration and self-tests. It never
// records money: the test route runs the real adapter verification against a
// synthetic, correctly signed event.

var knownGateways = map[string]bool{"stripe": true, "payfast": true, "paystack": true, "paypal": true}

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

func writeJSONPB(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type gatewayAdmin struct {
	pool         *pgxpool.Pool
	identityBase string
	client       *http.Client
	webhooks     *WebhookServer
}

func NewGatewayAdminHandler(pool *pgxpool.Pool, cfg GatewayConfig, identityBase string) http.Handler {
	a := &gatewayAdmin{
		pool:         pool,
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
		webhooks:     NewWebhookServer(pool, cfg),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /payment-gateways", a.listGateways)
	mux.HandleFunc("PUT /payment-gateways/{gateway}", a.updateGateway)
	mux.HandleFunc("POST /payment-gateways/{gateway}/test", a.testGateway)
	return mux
}

func (a *gatewayAdmin) authorize(w http.ResponseWriter, r *http.Request) (identityMe, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) || strings.TrimSpace(strings.TrimPrefix(h, prefix)) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return identityMe{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	req.Header.Set("Authorization", h)
	resp, err := a.client.Do(req)
	if err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return identityMe{}, false
	}
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return identityMe{}, false
	}
	if me.Role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return identityMe{}, false
	}
	return me, true
}

// gatewayMissing reports the credential environment variables an adapter
// needs but does not have. Values are never returned.
func (a *gatewayAdmin) gatewayMissing(gateway string) []string {
	cfg := a.webhooks.cfg
	missing := []string{}
	need := func(name, value string) {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}
	switch gateway {
	case "stripe":
		need("PAYMENTS_WEBHOOK_SECRET", cfg.StripeSecret)
	case "payfast":
		need("PAYMENTS_PAYFAST_PASSPHRASE", cfg.PayFastPassphrase)
		need("PAYMENTS_PAYFAST_MERCHANT_ID", cfg.PayFastMerchantID)
	case "paystack":
		need("PAYMENTS_PAYSTACK_SECRET", cfg.PaystackSecret)
	case "paypal":
		need("PAYMENTS_PAYPAL_WEBHOOK_ID", cfg.PayPalWebhookID)
	}
	return missing
}

type gatewayView struct {
	Gateway     string    `json:"gateway"`
	Enabled     bool      `json:"enabled"`
	Ready       bool      `json:"ready"`
	Missing     []string  `json:"missing"`
	WebhookPath string    `json:"webhook_path"`
	UpdatedBy   string    `json:"updated_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (a *gatewayAdmin) listGateways(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r); !ok {
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT gateway, enabled, updated_by, updated_at FROM payment_gateway_settings ORDER BY gateway`)
	if err != nil {
		http.Error(w, "list gateways failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []gatewayView{}
	for rows.Next() {
		var g gatewayView
		if err := rows.Scan(&g.Gateway, &g.Enabled, &g.UpdatedBy, &g.UpdatedAt); err != nil {
			http.Error(w, "list gateways failed", http.StatusInternalServerError)
			return
		}
		g.Missing = a.gatewayMissing(g.Gateway)
		g.Ready = len(g.Missing) == 0
		g.WebhookPath = "/api/payments/webhook/" + g.Gateway + "/payment"
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "list gateways failed", http.StatusInternalServerError)
		return
	}
	writeJSONPB(w, http.StatusOK, out)
}

func (a *gatewayAdmin) updateGateway(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorize(w, r)
	if !ok {
		return
	}
	gateway := r.PathValue("gateway")
	if !knownGateways[gateway] {
		http.Error(w, "unknown gateway", http.StatusNotFound)
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.Enabled == nil {
		http.Error(w, "enabled is required", http.StatusBadRequest)
		return
	}
	var g gatewayView
	err := a.pool.QueryRow(r.Context(),
		`UPDATE payment_gateway_settings SET enabled = $2, updated_by = $3, updated_at = now()
		 WHERE gateway = $1 RETURNING gateway, enabled, updated_by, updated_at`,
		gateway, *req.Enabled, me.Email).
		Scan(&g.Gateway, &g.Enabled, &g.UpdatedBy, &g.UpdatedAt)
	if err != nil {
		http.Error(w, "update gateway failed", http.StatusInternalServerError)
		return
	}
	g.Missing = a.gatewayMissing(gateway)
	g.Ready = len(g.Missing) == 0
	g.WebhookPath = "/api/payments/webhook/" + gateway + "/payment"
	writeJSONPB(w, http.StatusOK, g)
}

type gatewayCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type gatewayTest struct {
	Gateway string         `json:"gateway"`
	Ready   bool           `json:"ready"`
	Checks  []gatewayCheck `json:"checks"`
}

func (a *gatewayAdmin) testGateway(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r); !ok {
		return
	}
	gateway := r.PathValue("gateway")
	if !knownGateways[gateway] {
		http.Error(w, "unknown gateway", http.StatusNotFound)
		return
	}
	out := gatewayTest{Gateway: gateway, Checks: []gatewayCheck{}}
	missing := a.gatewayMissing(gateway)
	out.Checks = append(out.Checks, gatewayCheck{
		Name: "credentials", OK: len(missing) == 0,
		Detail: strings.Join(missing, ", "),
	})

	// Run the real adapter verification where it can be done offline.
	testReq := r.Clone(r.Context())
	testReq.SetPathValue("gateway", gateway)
	switch gateway {
	case "stripe":
		if a.webhooks.cfg.StripeSecret != "" {
			body := []byte(fmt.Sprintf(`{"id":"evt_test_%d","account_id":"acc-test","amount_minor":100,"gateway":"stripe"}`, time.Now().UnixNano()))
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(a.webhooks.cfg.StripeSecret))
			fmt.Fprintf(mac, "%s.", ts)
			mac.Write(body)
			testReq.Header.Set("Stripe-Signature", "t="+ts+",v1="+hex.EncodeToString(mac.Sum(nil)))
			parsed, err := a.webhooks.parse(testReq, body)
			out.Checks = append(out.Checks, gatewayCheck{
				Name: "signature", OK: err == nil && parsed != nil,
				Detail: errorDetail(err),
			})
		}
	case "paystack":
		if a.webhooks.cfg.PaystackSecret != "" {
			body := []byte(`{"event":"charge.success","data":{"id":1,"reference":"ref_test","status":"success","amount":100,"currency":"ZAR","metadata":{"account_id":"acc-test"}}}`)
			mac := hmac.New(sha512.New, []byte(a.webhooks.cfg.PaystackSecret))
			mac.Write(body)
			testReq.Header.Set("x-paystack-signature", hex.EncodeToString(mac.Sum(nil)))
			parsed, err := a.webhooks.parse(testReq, body)
			out.Checks = append(out.Checks, gatewayCheck{
				Name: "signature", OK: err == nil && parsed != nil,
				Detail: errorDetail(err),
			})
		}
	case "payfast":
		out.Checks = append(out.Checks, gatewayCheck{
			Name: "signature", OK: len(missing) == 0,
			Detail: "confirmed by PayFast on the next live ITN",
		})
	case "paypal":
		out.Checks = append(out.Checks, gatewayCheck{
			Name: "signature", OK: len(missing) == 0,
			Detail: "certificate verification happens on the next live webhook",
		})
	}
	out.Ready = true
	for _, c := range out.Checks {
		out.Ready = out.Ready && c.OK
	}
	writeJSONPB(w, http.StatusOK, out)
}

func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
