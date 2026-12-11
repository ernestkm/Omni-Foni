package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func postGateway(t *testing.T, s *WebhookServer, gateway string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/"+gateway+"/payment", bytes.NewReader(body))
	req.SetPathValue("gateway", gateway)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.RecordPayment(rec, req)
	return rec
}

func payfastITN(fields []formPair) string {
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, url.QueryEscape(f.key)+"="+url.QueryEscape(f.value))
	}
	return strings.Join(parts, "&")
}

func payfastSigned(fields []formPair, passphrase string) []byte {
	param, _, _ := payfastParamString(fields)
	fields = append(fields, formPair{"signature", payfastSignature(param, passphrase)})
	return []byte(payfastITN(fields))
}

// TestPayFastSignatureVector pins the algorithm to a digest computed
// independently from the documented PHP SDK steps.
func TestPayFastSignatureVector(t *testing.T) {
	param := "m_payment_id=order-1&pf_payment_id=PF-1&payment_status=COMPLETE&amount_gross=123.45&custom_str1=acc-1&merchant_id=10000100"
	if got := payfastSignature(param, "secret"); got != "eb27b92793dfd8cf2fa1c343e741066c" {
		t.Fatalf("signature = %s, want eb27b92793dfd8cf2fa1c343e741066c", got)
	}
}

func TestPHPURLEncode(t *testing.T) {
	cases := map[string]string{
		"plain-1_2.3": "plain-1_2.3",
		"a b":         "a+b",
		"a+b/c":       "a%2Bb%2Fc",
		"é":           "%C3%A9",
	}
	for in, want := range cases {
		if got := phpURLEncode(in); got != want {
			t.Errorf("phpURLEncode(%q) = %q, want %q", in, got, want)
		}
	}
}

func payfastFields() []formPair {
	return []formPair{
		{"m_payment_id", "order-1"},
		{"pf_payment_id", "PF-1"},
		{"payment_status", "COMPLETE"},
		{"amount_gross", "123.45"},
		{"custom_str1", "acc-1"},
		{"merchant_id", "10000100"},
	}
}

func payfastServer(t *testing.T, validateReply string) (*WebhookServer, *httptest.Server) {
	t.Helper()
	validate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != "m_payment_id=order-1&pf_payment_id=PF-1&payment_status=COMPLETE&amount_gross=123.45&custom_str1=acc-1&merchant_id=10000100" {
			t.Errorf("confirmation body = %q", body)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
			t.Errorf("content-type = %q", ct)
		}
		_, _ = w.Write([]byte(validateReply))
	}))
	s := NewWebhookServer(pool, GatewayConfig{PayFastPassphrase: "secret", PayFastMerchantID: "10000100"})
	s.payfastValidateURL = validate.URL
	s.payfastClient = validate.Client()
	return s, validate
}

func TestPayFastITNRecordsPayment(t *testing.T) {
	if _, err := pool.Exec(context.Background(), `DELETE FROM payments WHERE event_id = 'PF-1'`); err != nil {
		t.Fatal(err)
	}
	s, validate := payfastServer(t, "VALID")
	defer validate.Close()
	rec := postGateway(t, s, "payfast", payfastSigned(payfastFields(), "secret"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var amount int64
	if err := pool.QueryRow(context.Background(),
		`SELECT amount_minor FROM payments WHERE event_id = 'PF-1'`).Scan(&amount); err != nil {
		t.Fatal(err)
	}
	if amount != 1234500 {
		t.Fatalf("amount = %d, want 1234500 (1/10000 ZAR)", amount)
	}
}

func TestPayFastITNRejects(t *testing.T) {
	s, validate := payfastServer(t, "INVALID")
	defer validate.Close()

	tampered := payfastSigned(payfastFields(), "secret")
	tampered = bytes.Replace(tampered, []byte("123.45"), []byte("999.45"), 1)
	if rec := postGateway(t, s, "payfast", tampered, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered signature = %d, want 401", rec.Code)
	}

	wrongMerchant := payfastFields()
	wrongMerchant[5].value = "99999999"
	if rec := postGateway(t, s, "payfast", payfastSigned(wrongMerchant, "secret"), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("merchant mismatch = %d, want 401", rec.Code)
	}

	failed := payfastFields()
	failed[2].value = "FAILED"
	if rec := postGateway(t, s, "payfast", payfastSigned(failed, "secret"), nil); rec.Code != http.StatusOK {
		t.Fatalf("failed status = %d, want ignored 200", rec.Code)
	}

	noAccount := payfastFields()
	noAccount[4].value = ""
	if rec := postGateway(t, s, "payfast", payfastSigned(noAccount, "secret"), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing account = %d, want 400", rec.Code)
	}

	if rec := postGateway(t, s, "payfast", payfastSigned(payfastFields(), "secret"), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("server confirmation INVALID = %d, want 401", rec.Code)
	}
}
