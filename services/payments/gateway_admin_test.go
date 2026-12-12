package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func fakeIdentity(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer admin":
			_ = json.NewEncoder(w).Encode(identityMe{UserID: "u-1", Email: "admin@x", Role: "admin"})
		case "Bearer reseller":
			_ = json.NewEncoder(w).Encode(identityMe{UserID: "u-2", Email: "res@x", Role: "reseller"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func adminDo(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestGatewayAdminConfigAndTest(t *testing.T) {
	ctx := context.Background()
	h := NewGatewayAdminHandler(pool, GatewayConfig{
		StripeSecret:   "test-secret",
		PaystackSecret: "",
	}, fakeIdentity(t).URL)
	if _, err := pool.Exec(ctx, `UPDATE payment_gateway_settings SET enabled = true`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `UPDATE payment_gateway_settings SET enabled = true`) })

	if rec := adminDo(t, h, "GET", "/payment-gateways", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := adminDo(t, h, "GET", "/payment-gateways", "reseller", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}
	rec := adminDo(t, h, "GET", "/payment-gateways", "admin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	var gateways []gatewayView
	if err := json.Unmarshal(rec.Body.Bytes(), &gateways); err != nil || len(gateways) != 4 {
		t.Fatalf("gateways = %+v, %v", gateways, err)
	}
	for _, g := range gateways {
		if g.Gateway == "stripe" && (!g.Ready || len(g.Missing) != 0) {
			t.Fatalf("stripe view = %+v", g)
		}
		if g.Gateway == "paystack" && (g.Ready || len(g.Missing) != 1) {
			t.Fatalf("paystack view = %+v", g)
		}
	}

	// A disabled gateway is refused by the real webhook path.
	if rec := adminDo(t, h, "PUT", "/payment-gateways/stripe", "admin", `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("disable %d: %s", rec.Code, rec.Body)
	}
	webhook := wrap(NewWebhookServer(pool, GatewayConfig{StripeSecret: secret}))
	body := []byte(`{"id":"evt-disabled-1","account_id":"acc-a","amount_minor":100}`)
	if rec := post(t, webhook, body, sign(t, body, time.Now())); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled webhook %d, want 503", rec.Code)
	}
	if rec := adminDo(t, h, "PUT", "/payment-gateways/stripe", "admin", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable %d: %s", rec.Code, rec.Body)
	}

	// The self-test signs a synthetic event with the configured secret and runs
	// the real verifier.
	rec = adminDo(t, h, "POST", "/payment-gateways/stripe/test", "admin", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stripe test %d: %s", rec.Code, rec.Body)
	}
	var stripe gatewayTest
	_ = json.Unmarshal(rec.Body.Bytes(), &stripe)
	if !stripe.Ready {
		t.Fatalf("stripe test = %+v", stripe)
	}
	rec = adminDo(t, h, "POST", "/payment-gateways/paystack/test", "admin", "")
	var paystack gatewayTest
	_ = json.Unmarshal(rec.Body.Bytes(), &paystack)
	if paystack.Ready || len(paystack.Checks) == 0 || paystack.Checks[0].OK {
		t.Fatalf("paystack test = %+v", paystack)
	}

	if rec := adminDo(t, h, "PUT", "/payment-gateways/unknown", "admin", `{"enabled":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown gateway %d, want 404", rec.Code)
	}
	if rec := adminDo(t, h, "PUT", "/payment-gateways/stripe", "admin", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled %d, want 400", rec.Code)
	}
}
