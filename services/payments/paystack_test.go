package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"testing"
)

const paystackSecret = "sk_test_paystack"

func paystackSign(body []byte) string {
	mac := hmac.New(sha512.New, []byte(paystackSecret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestPaystackChargeRecordsPayment(t *testing.T) {
	if _, err := pool.Exec(context.Background(), `DELETE FROM payments WHERE event_id = '42'`); err != nil {
		t.Fatal(err)
	}
	s := NewWebhookServer(pool, GatewayConfig{PaystackSecret: paystackSecret})
	body := []byte(`{"event":"charge.success","data":{"id":42,"reference":"ref-42","status":"success","amount":12345,"currency":"ZAR","metadata":{"account_id":"acc-1"}}}`)
	rec := postGateway(t, s, "paystack", body, map[string]string{"x-paystack-signature": paystackSign(body)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var gateway string
	var amount int64
	if err := pool.QueryRow(context.Background(),
		`SELECT gateway, amount_minor FROM payments WHERE event_id = '42'`).Scan(&gateway, &amount); err != nil {
		t.Fatal(err)
	}
	if gateway != "paystack" || amount != 1234500 {
		t.Fatalf("recorded %s/%d, want paystack/1234500", gateway, amount)
	}
}

func TestPaystackRejects(t *testing.T) {
	s := NewWebhookServer(pool, GatewayConfig{PaystackSecret: paystackSecret})
	body := []byte(`{"event":"charge.success","data":{"id":43,"status":"success","amount":100,"currency":"ZAR","metadata":{"account_id":"acc-1"}}}`)
	if rec := postGateway(t, s, "paystack", body, map[string]string{"x-paystack-signature": "00"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d, want 401", rec.Code)
	}
	if rec := postGateway(t, s, "paystack", body, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature = %d, want 401", rec.Code)
	}

	unconfigured := NewWebhookServer(pool, GatewayConfig{})
	if rec := postGateway(t, unconfigured, "paystack", body, map[string]string{"x-paystack-signature": paystackSign(body)}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured = %d, want 503", rec.Code)
	}

	failed := []byte(`{"event":"charge.failed","data":{"id":44,"status":"failed","amount":100,"currency":"ZAR","metadata":{"account_id":"acc-1"}}}`)
	if rec := postGateway(t, s, "paystack", failed, map[string]string{"x-paystack-signature": paystackSign(failed)}); rec.Code != http.StatusOK {
		t.Fatalf("non-success event = %d, want ignored 200", rec.Code)
	}

	noAccount := []byte(`{"event":"charge.success","data":{"id":45,"status":"success","amount":100,"currency":"ZAR"}}`)
	if rec := postGateway(t, s, "paystack", noAccount, map[string]string{"x-paystack-signature": paystackSign(noAccount)}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing account = %d, want 400", rec.Code)
	}
}

func TestPaystackMetadataString(t *testing.T) {
	body := []byte(`{"event":"charge.success","data":{"id":46,"status":"success","amount":100,"currency":"ZAR","metadata":"{\"account_id\":\"acc-2\"}"}}`)
	s := NewWebhookServer(pool, GatewayConfig{PaystackSecret: paystackSecret})
	if rec := postGateway(t, s, "paystack", body, map[string]string{"x-paystack-signature": paystackSign(body)}); rec.Code != http.StatusOK {
		t.Fatalf("string metadata = %d, want 200", rec.Code)
	}
}

func TestSubunitToMinor(t *testing.T) {
	cases := []struct {
		amount   int64
		currency string
		want     int64
	}{
		{12345, "ZAR", 1234500}, // cents -> 1/10000
		{500, "XOF", 5000000},   // no subunit
		{100, "KWD", 1000},      // 3 decimals -> 1/10000
		{7, "ZZZ", 700},         // unknown defaults to 2
	}
	for _, c := range cases {
		if got := subunitToMinor(c.amount, c.currency); got != c.want {
			t.Errorf("subunitToMinor(%d, %s) = %d, want %d", c.amount, c.currency, got, c.want)
		}
	}
}
