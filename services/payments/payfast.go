package main

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	payfastValidateURL        = "https://www.payfast.co.za/eng/query/validate"
	payfastSandboxValidateURL = "https://sandbox.payfast.co.za/eng/query/validate"
	payfastTimeout            = 15 * time.Second
)

// payfastHosts are PayFast's ITN source hosts, per the official PHP SDK.
var payfastHosts = []string{
	"www.payfast.co.za",
	"sandbox.payfast.co.za",
	"w1w.payfast.co.za",
	"w2w.payfast.co.za",
}

type formPair struct{ key, value string }

// parseOrderedForm decodes an application/x-www-form-urlencoded body while
// preserving field order: PayFast signs the fields in the order they were
// posted, so a map would lose the signature's meaning.
func parseOrderedForm(body []byte) []formPair {
	var out []formPair
	for _, part := range strings.Split(string(body), "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		ku, err := url.QueryUnescape(k)
		if err != nil {
			ku = k
		}
		vu, err := url.QueryUnescape(v)
		if err != nil {
			vu = v
		}
		out = append(out, formPair{ku, vu})
	}
	return out
}

// phpURLEncode matches PHP's urlencode(), which is what the PayFast reference
// SDK applies to each value before hashing: space is '+', unreserved bytes are
// kept, everything else is uppercase %XX.
func phpURLEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// payfastParamString rebuilds the signed string from the posted fields in
// order, stopping at the signature field. The returned string excludes the
// passphrase; that is what PayFast's server confirmation expects back.
func payfastParamString(pairs []formPair) (param string, signature string, ok bool) {
	var b strings.Builder
	for _, p := range pairs {
		if p.key == "signature" {
			return strings.TrimSuffix(b.String(), "&"), p.value, true
		}
		b.WriteString(p.key)
		b.WriteByte('=')
		b.WriteString(phpURLEncode(p.value))
		b.WriteByte('&')
	}
	return strings.TrimSuffix(b.String(), "&"), "", false
}

// payfastSignature is MD5(paramString[&passphrase=...]) as the SDK computes it.
func payfastSignature(param, passphrase string) string {
	signed := param
	if passphrase != "" {
		signed += "&passphrase=" + phpURLEncode(passphrase)
	}
	sum := md5.Sum([]byte(signed))
	return hex.EncodeToString(sum[:])
}

func (s *WebhookServer) parsePayFast(r *http.Request, body []byte) (*WebhookRequest, error) {
	pairs := parseOrderedForm(body)
	param, signature, ok := payfastParamString(pairs)
	if !ok {
		return nil, errUnauth("payfast signature missing")
	}
	fields := make(map[string]string, len(pairs))
	for _, p := range pairs {
		fields[p.key] = p.value
	}

	expected := payfastSignature(param, s.cfg.PayFastPassphrase)
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(signature)), []byte(expected)) != 1 {
		return nil, errUnauth("payfast signature mismatch")
	}
	if s.cfg.PayFastMerchantID != "" && fields["merchant_id"] != s.cfg.PayFastMerchantID {
		return nil, errUnauth("payfast merchant mismatch")
	}
	if !strings.EqualFold(fields["payment_status"], "COMPLETE") {
		return nil, errIgnored
	}
	account := fields["custom_str1"]
	if account == "" {
		return nil, errBad("payfast account missing (custom_str1)")
	}
	id := fields["pf_payment_id"]
	if id == "" {
		return nil, errBad("payfast payment id missing")
	}
	amount, err := majorToMinor(fields["amount_gross"], 4)
	if err != nil || amount <= 0 {
		return nil, errBad("payfast amount invalid")
	}
	if s.cfg.PayFastValidateIP {
		if err := s.checkPayFastIP(r); err != nil {
			return nil, err
		}
	}
	if err := s.confirmPayFast(r.Context(), param); err != nil {
		return nil, err
	}
	return &WebhookRequest{ID: id, AccountID: account, Gateway: "payfast", AmountMinor: amount}, nil
}

// confirmPayFast posts the signed fields back to PayFast, which answers
// "VALID" only for an ITN it actually generated. This is the authoritative
// source check (and the one that still works behind a proxy).
func (s *WebhookServer) confirmPayFast(ctx context.Context, param string) error {
	if s.payfastValidateURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.payfastValidateURL, strings.NewReader(param))
	if err != nil {
		return errUnavail("payfast confirmation unavailable")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.payfastClient.Do(req)
	if err != nil {
		return errUnavail("payfast confirmation unavailable")
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(reply)) != "VALID" {
		return errUnauth("payfast server confirmation failed")
	}
	return nil
}

// checkPayFastIP optionally validates the peer address against PayFast's
// hosts. It only means something when nothing sits between PayFast and us.
func (s *WebhookServer) checkPayFastIP(r *http.Request) error {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil {
		return errUnauth("payfast source ip invalid")
	}
	for _, h := range payfastHosts {
		addrs, err := net.LookupHost(h)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ip := net.ParseIP(a); ip != nil && ip.Equal(peer) {
				return nil
			}
		}
	}
	return errUnauth("payfast source ip not allowed")
}
