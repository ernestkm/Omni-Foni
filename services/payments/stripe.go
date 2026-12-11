package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// staleWindow bounds how old a signature timestamp may be; older requests are
// rejected even before idempotency, bounding replay risk.
const staleWindow = 5 * time.Minute

// VerifySignature implements the Stripe-Signature scheme: HMAC-SHA256 over
// "<timestamp>.<payload>" with the webhook secret, hex-encoded in v1=.
func VerifySignature(secret, header string, payload []byte, now time.Time) error {
	var ts, mac string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			mac = v
		}
	}
	if ts == "" || mac == "" {
		return errors.New("signature header missing fields")
	}
	tUnix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("signature timestamp invalid")
	}
	if now.Sub(time.Unix(tUnix, 0)) > staleWindow || time.Unix(tUnix, 0).Sub(now) > time.Minute {
		return errors.New("signature timestamp stale")
	}
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "%s.", ts)
	h.Write(payload)
	if !hmac.Equal([]byte(hex.EncodeToString(h.Sum(nil))), []byte(mac)) {
		return errors.New("signature mismatch")
	}
	return nil
}

// parseStripe verifies the Stripe-Signature header and decodes the normalized
// JSON body the Stripe integration posts.
func (s *WebhookServer) parseStripe(r *http.Request, body []byte) (*WebhookRequest, error) {
	if s.cfg.StripeSecret == "" {
		return nil, errUnavail("stripe secret not configured")
	}
	if err := VerifySignature(s.cfg.StripeSecret, r.Header.Get("Stripe-Signature"), body, time.Now()); err != nil {
		return nil, errUnauth(err.Error())
	}
	var req WebhookRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, errBad("bad json")
	}
	if req.ID == "" || req.AccountID == "" || req.AmountMinor <= 0 {
		return nil, errBad("bad event")
	}
	if req.Gateway == "" {
		req.Gateway = "stripe"
	}
	return &req, nil
}
