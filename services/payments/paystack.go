package main

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// parsePaystack verifies the x-paystack-signature header (hex HMAC-SHA512 of
// the raw body with the secret key, per Paystack's official sample) and maps a
// successful charge to a payment.
func (s *WebhookServer) parsePaystack(r *http.Request, body []byte) (*WebhookRequest, error) {
	if s.cfg.PaystackSecret == "" {
		return nil, errUnavail("paystack secret not configured")
	}
	mac := hmac.New(sha512.New, []byte(s.cfg.PaystackSecret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	got := strings.ToLower(r.Header.Get("x-paystack-signature"))
	if !hmac.Equal([]byte(expected), []byte(got)) {
		return nil, errUnauth("paystack signature mismatch")
	}

	var ev struct {
		Event string `json:"event"`
		Data  struct {
			ID        int64           `json:"id"`
			Reference string          `json:"reference"`
			Status    string          `json:"status"`
			Amount    int64           `json:"amount"`
			Currency  string          `json:"currency"`
			Metadata  json.RawMessage `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, errBad("bad json")
	}
	if ev.Event != "charge.success" || ev.Data.Status != "success" {
		return nil, errIgnored
	}

	account := metadataString(ev.Data.Metadata, "account_id")
	if account == "" {
		return nil, errBad("paystack account missing (metadata.account_id)")
	}
	id := ev.Data.Reference
	if ev.Data.ID != 0 {
		id = strconv.FormatInt(ev.Data.ID, 10)
	}
	if id == "" {
		return nil, errBad("paystack event id missing")
	}
	amount := subunitToMinor(ev.Data.Amount, ev.Data.Currency)
	if amount <= 0 {
		return nil, errBad("paystack amount invalid")
	}
	return &WebhookRequest{ID: id, AccountID: account, Gateway: "paystack", AmountMinor: amount}, nil
}

// metadataString reads a string field from a metadata object, tolerating the
// stringified-JSON form some Paystack integrations send.
func metadataString(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return ""
		}
		if json.Unmarshal([]byte(str), &m) != nil {
			return ""
		}
	}
	v, _ := m[key].(string)
	return v
}

func pow10(n int) int64 {
	v := int64(1)
	for i := 0; i < n; i++ {
		v *= 10
	}
	return v
}

// currencyExponent is the number of decimal places a currency's smallest unit
// has. Paystack amounts arrive in that unit; Omni-Foní money is always 1/10000.
func currencyExponent(currency string) int {
	switch strings.ToUpper(currency) {
	case "XOF", "XAF", "RWF", "UGX", "JPY", "KRW", "CLP", "VND", "GNF", "KMF", "PYG", "ISK":
		return 0
	case "KWD", "BHD", "OMR", "JOD", "TND", "IQD", "LYD":
		return 3
	default:
		return 2
	}
}

func subunitToMinor(amount int64, currency string) int64 {
	exp := currencyExponent(currency)
	if exp <= 4 {
		return amount * pow10(4-exp)
	}
	return amount / pow10(exp-4)
}
