package main

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// certFetcher resolves the PEM certificate named by paypal-cert-url.
type certFetcher interface {
	Cert(ctx context.Context, certURL string) (*x509.Certificate, error)
}

const paypalCertMaxBody = 1 << 20

type httpCertFetcher struct {
	client *http.Client
	mu     sync.Mutex
	cache  map[string]*x509.Certificate
}

func newHTTPCertFetcher() *httpCertFetcher {
	return &httpCertFetcher{
		client: &http.Client{Timeout: 10 * time.Second},
		cache:  map[string]*x509.Certificate{},
	}
}

// Cert downloads and caches a PayPal certificate. Only https URLs on
// paypal.com (or a subdomain) are followed, so a forged header cannot point
// verification at an attacker's key.
func (f *httpCertFetcher) Cert(ctx context.Context, certURL string) (*x509.Certificate, error) {
	u, err := url.Parse(certURL)
	if err != nil || u.Scheme != "https" {
		return nil, errors.New("paypal cert url invalid")
	}
	host := strings.ToLower(u.Hostname())
	if host != "paypal.com" && !strings.HasSuffix(host, ".paypal.com") {
		return nil, errors.New("paypal cert host not allowed")
	}
	f.mu.Lock()
	cached := f.cache[certURL]
	f.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, certURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("paypal cert status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, paypalCertMaxBody))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("paypal cert not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.cache[certURL] = cert
	f.mu.Unlock()
	return cert, nil
}

// parsePayPal verifies the transmission signature with the certificate PayPal
// names, then maps a completed capture to a payment.
func (s *WebhookServer) parsePayPal(r *http.Request, body []byte) (*WebhookRequest, error) {
	if s.cfg.PayPalWebhookID == "" {
		return nil, errUnavail("paypal webhook id not configured")
	}
	if err := s.verifyPayPal(r, body); err != nil {
		return nil, err
	}

	var ev struct {
		ID        string `json:"id"`
		EventType string `json:"event_type"`
		Resource  struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			CustomID  string `json:"custom_id"`
			InvoiceID string `json:"invoice_id"`
			Amount    struct {
				Value        string `json:"value"`
				CurrencyCode string `json:"currency_code"`
			} `json:"amount"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, errBad("bad json")
	}
	if ev.EventType != "PAYMENT.CAPTURE.COMPLETED" || !strings.EqualFold(ev.Resource.Status, "COMPLETED") {
		return nil, errIgnored
	}
	account := ev.Resource.CustomID
	if account == "" {
		account = ev.Resource.InvoiceID
	}
	if account == "" {
		return nil, errBad("paypal account missing (custom_id)")
	}
	id := ev.Resource.ID
	if id == "" {
		id = ev.ID
	}
	if id == "" {
		return nil, errBad("paypal event id missing")
	}
	amount, err := majorToMinor(ev.Resource.Amount.Value, 4)
	if err != nil || amount <= 0 {
		return nil, errBad("paypal amount invalid")
	}
	return &WebhookRequest{ID: id, AccountID: account, Gateway: "paypal", AmountMinor: amount}, nil
}

// verifyPayPal implements PayPal's documented self-verification: the
// signature is RSA-SHA256 over
// "transmissionId|timeStamp|webhookId|crc32(rawBody)" using the public key in
// the certificate at paypal-cert-url.
func (s *WebhookServer) verifyPayPal(r *http.Request, body []byte) error {
	transmissionID := r.Header.Get("Paypal-Transmission-Id")
	timeStamp := r.Header.Get("Paypal-Transmission-Time")
	sig := r.Header.Get("Paypal-Transmission-Sig")
	certURL := r.Header.Get("Paypal-Cert-Url")
	algo := r.Header.Get("Paypal-Auth-Algo")
	if transmissionID == "" || timeStamp == "" || sig == "" || certURL == "" {
		return errBad("paypal signature headers missing")
	}
	if algo != "" && !strings.EqualFold(algo, "SHA256withRSA") {
		return errUnauth("paypal auth algo unsupported")
	}
	cert, err := s.paypalCerts.Cert(r.Context(), certURL)
	if err != nil {
		return errUnavail("paypal certificate unavailable")
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return errUnavail("paypal certificate key unsupported")
	}
	msg := transmissionID + "|" + timeStamp + "|" + s.cfg.PayPalWebhookID + "|" +
		strconv.FormatUint(uint64(crc32.ChecksumIEEE(body)), 10)
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(sig)
	}
	if err != nil {
		return errBad("paypal signature malformed")
	}
	digest := sha256.Sum256([]byte(msg))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], raw); err != nil {
		return errUnauth("paypal signature mismatch")
	}
	return nil
}
