package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"hash/crc32"
	"math/big"
	"net/http"
	"strconv"
	"testing"
	"time"
)

const paypalWebhookID = "WH-TEST"

type staticCertFetcher struct{ cert *x509.Certificate }

func (f staticCertFetcher) Cert(context.Context, string) (*x509.Certificate, error) {
	return f.cert, nil
}

func paypalKeyAndCert(t *testing.T) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "paypal-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, cert
}

func paypalHeaders(t *testing.T, key *rsa.PrivateKey, body []byte, transmissionID string) map[string]string {
	t.Helper()
	ts := "2026-12-11T10:00:00Z"
	msg := transmissionID + "|" + ts + "|" + paypalWebhookID + "|" +
		strconv.FormatUint(uint64(crc32.ChecksumIEEE(body)), 10)
	digest := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"Paypal-Transmission-Id":   transmissionID,
		"Paypal-Transmission-Time": ts,
		"Paypal-Cert-Url":          "https://api.paypal.com/v1/notifications/certs/CERT-1",
		"Paypal-Auth-Algo":         "SHA256withRSA",
		"Paypal-Transmission-Sig":  base64.StdEncoding.EncodeToString(sig),
	}
}

func paypalServer(t *testing.T) (*WebhookServer, *rsa.PrivateKey) {
	t.Helper()
	key, cert := paypalKeyAndCert(t)
	s := NewWebhookServer(pool, GatewayConfig{PayPalWebhookID: paypalWebhookID})
	s.paypalCerts = staticCertFetcher{cert: cert}
	return s, key
}

func TestPayPalCaptureRecordsPayment(t *testing.T) {
	if _, err := pool.Exec(context.Background(), `DELETE FROM payments WHERE event_id = 'CAP-1'`); err != nil {
		t.Fatal(err)
	}
	s, key := paypalServer(t)
	body := []byte(`{"id":"EV-1","event_type":"PAYMENT.CAPTURE.COMPLETED","resource":{"id":"CAP-1","status":"COMPLETED","custom_id":"acc-pp","amount":{"value":"10.50","currency_code":"USD"}}}`)
	rec := postGateway(t, s, "paypal", body, paypalHeaders(t, key, body, "tid-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var gateway string
	var amount int64
	if err := pool.QueryRow(context.Background(),
		`SELECT gateway, amount_minor FROM payments WHERE event_id = 'CAP-1'`).Scan(&gateway, &amount); err != nil {
		t.Fatal(err)
	}
	if gateway != "paypal" || amount != 105000 {
		t.Fatalf("recorded %s/%d, want paypal/105000", gateway, amount)
	}
}

func TestPayPalRejects(t *testing.T) {
	s, key := paypalServer(t)
	body := []byte(`{"id":"EV-2","event_type":"PAYMENT.CAPTURE.COMPLETED","resource":{"id":"CAP-2","status":"COMPLETED","custom_id":"acc-pp","amount":{"value":"1.00"}}}`)
	headers := paypalHeaders(t, key, body, "tid-2")

	tampered := []byte(`{"id":"EV-2","event_type":"PAYMENT.CAPTURE.COMPLETED","resource":{"id":"CAP-2","status":"COMPLETED","custom_id":"acc-pp","amount":{"value":"999.00"}}}`)
	if rec := postGateway(t, s, "paypal", tampered, headers); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered body = %d, want 401", rec.Code)
	}
	if rec := postGateway(t, s, "paypal", body, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing headers = %d, want 400", rec.Code)
	}

	unconfigured := NewWebhookServer(pool, GatewayConfig{})
	if rec := postGateway(t, unconfigured, "paypal", body, headers); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured = %d, want 503", rec.Code)
	}

	denied := []byte(`{"id":"EV-3","event_type":"PAYMENT.CAPTURE.DENIED","resource":{"id":"CAP-3","status":"DECLINED","custom_id":"acc-pp","amount":{"value":"1.00"}}}`)
	if rec := postGateway(t, s, "paypal", denied, paypalHeaders(t, key, denied, "tid-3")); rec.Code != http.StatusOK {
		t.Fatalf("denied event = %d, want ignored 200", rec.Code)
	}
}

func TestPayPalCertURLAllowlist(t *testing.T) {
	f := newHTTPCertFetcher()
	ctx := context.Background()
	for _, u := range []string{
		"http://api.paypal.com/cert.pem",
		"https://evil.example/cert.pem",
		"https://paypal.com.evil.example/cert.pem",
	} {
		if _, err := f.Cert(ctx, u); err == nil {
			t.Errorf("Cert(%q) allowed, want error", u)
		}
	}
}
