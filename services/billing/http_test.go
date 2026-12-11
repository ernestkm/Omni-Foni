package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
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
			writeJSONTest(w, map[string]string{"user_id": "u-1", "email": "a@x", "role": "admin", "tenant_id": "00000000-0000-4000-8000-00000000000a"})
		case "Bearer reseller":
			writeJSONTest(w, map[string]string{"user_id": "u-2", "email": "r@x", "role": "reseller", "tenant_id": "00000000-0000-4000-8000-00000000000b"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func doHTTP(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBillingHTTPInvoicesAndWholesale(t *testing.T) {
	ctx := context.Background()
	const account, period = "http-acc", "1999-01"
	cleanup := func() {
		for _, q := range []string{
			`DELETE FROM wholesale_settlement_lines WHERE account_id = '` + account + `'`,
			`DELETE FROM wholesale_settlements WHERE period = '` + period + `'`,
			`DELETE FROM mno_wholesale_invoices WHERE period = '` + period + `'`,
			`DELETE FROM fno_wholesale_invoices WHERE period = '` + period + `'`,
			`DELETE FROM invoice_lines WHERE account_id = '` + account + `'`,
		} {
			if _, err := pool.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	for i, secs := range []int64{30, 60} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO invoice_lines (call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
			 VALUES ($1, $2, $3, $4, $5, 1)`,
			account+"-call-"+string(rune('a'+i)), account, period, secs, secs*2); err != nil {
			t.Fatal(err)
		}
	}

	h := NewHTTPHandler(pool, fakeIdentity(t).URL)

	if rec := doHTTP(t, h, "GET", "/invoices/"+account+"?period="+period, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/invoices/"+account+"?period="+period, "reseller", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/invoices/"+account+"?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"total_minor":180`)) {
		t.Fatalf("invoice %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/invoices?account_ids="+account+"&period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"account_id":"`+account+`"`)) {
		t.Fatalf("invoices %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/period-ledger?period="+period, "admin", nil); rec.Code != http.StatusOK {
		t.Fatalf("ledger %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/accounts?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"`+account+`"`)) {
		t.Fatalf("accounts %d: %s", rec.Code, rec.Body)
	}

	rec := doHTTP(t, h, "POST", "/wholesale-settlements", "admin", map[string]any{
		"mvna_tenant_id": "00000000-0000-4000-8000-0000000000a1",
		"mvno_tenant_id": "00000000-0000-4000-8000-0000000000b1",
		"mno_code":       "mtn", "period": period,
		"account_ids": []string{account}, "wholesale_rate": "2"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("generate settlement %d: %s", rec.Code, rec.Body)
	}
	var generated struct {
		Settlement struct {
			SettlementID string `json:"settlement_id"`
			AmountMinor  int64  `json:"amount_minor"`
		} `json:"settlement"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &generated); err != nil || generated.Settlement.SettlementID == "" {
		t.Fatalf("settlement body = %s, %v", rec.Body, err)
	}
	if generated.Settlement.AmountMinor != 180 {
		t.Fatalf("settlement amount = %d, want 180", generated.Settlement.AmountMinor)
	}
	if rec := doHTTP(t, h, "GET", "/wholesale-settlements/"+generated.Settlement.SettlementID, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"lines"`)) {
		t.Fatalf("get settlement %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/wholesale-totals?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"mno_code":"mtn"`)) {
		t.Fatalf("totals %d: %s", rec.Code, rec.Body)
	}

	if rec := doHTTP(t, h, "POST", "/mno-invoices", "admin", map[string]any{
		"mno_code": "mtn", "period": period, "amount_minor": 250, "source": "portal"}); rec.Code != http.StatusOK {
		t.Fatalf("put mno invoice %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/mno-invoices?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"amount_minor":250`)) {
		t.Fatalf("list mno invoices %d: %s", rec.Code, rec.Body)
	}

	if rec := doHTTP(t, h, "POST", "/fno-invoices", "admin", map[string]any{
		"fno_code": "openserve", "period": period, "amount_minor": 100, "source": "portal"}); rec.Code != http.StatusOK {
		t.Fatalf("put fno invoice %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/fno-invoices?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"fno_code":"openserve"`)) {
		t.Fatalf("list fno invoices %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/fno-reconciliation?period="+period, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"fno_code":"openserve"`)) ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"drift":true`)) {
		t.Fatalf("fno reconciliation %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/fno-reconciliation?period=bogus", "admin", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad fno period %d, want 400", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/period-ledger?period=bogus", "admin", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad period %d, want 400", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/wholesale-settlements/nope", "admin", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad settlement id %d, want 400", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/wholesale-settlements/00000000-0000-4000-8000-0000000000ff", "admin", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing settlement %d, want 404", rec.Code)
	}
}

type fakeBillables struct {
	rows []*cataloguepb.FTTXBillable
	err  error
}

func (f fakeBillables) ListFTTXBillables(context.Context, *cataloguepb.ListFTTXBillablesRequest, ...grpc.CallOption) (*cataloguepb.ListFTTXBillablesResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &cataloguepb.ListFTTXBillablesResponse{Billables: f.rows}, nil
}

func TestBillingFTTXRentals(t *testing.T) {
	ctx := context.Background()
	const period = "1999-03"
	cleanup := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM invoice_lines WHERE period = $1`, period); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM cdr_period_totals WHERE period = $1`, period); err != nil {
			t.Fatal(err)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	h := NewHTTPHandler(pool, fakeIdentity(t).URL, WithFTTXBillables(fakeBillables{
		rows: []*cataloguepb.FTTXBillable{{
			AccessId: "00000000-0000-4000-8000-0000000000a1", AccountId: "acc-rental",
			FttxType: "ftth", MonthlyRentalMinor: 500, Period: period,
		}},
	}))
	if rec := doHTTP(t, h, "POST", "/fttx-rentals/run?period="+period, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := doHTTP(t, h, "POST", "/fttx-rentals/run?period="+period, "reseller", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}
	rec := doHTTP(t, h, "POST", "/fttx-rentals/run?period="+period, "admin", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"created":1`)) {
		t.Fatalf("run %d: %s", rec.Code, rec.Body)
	}
	// Replay is a no-op: the synthetic call id is the dedup key.
	rec = doHTTP(t, h, "POST", "/fttx-rentals/run?period="+period, "admin", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"created":0`)) {
		t.Fatalf("replay %d: %s", rec.Code, rec.Body)
	}
	var amount int64
	if err := pool.QueryRow(ctx,
		`SELECT amount_minor FROM invoice_lines WHERE call_id = $1`,
		"fttx-rental:00000000-0000-4000-8000-0000000000a1:"+period).Scan(&amount); err != nil || amount != 500 {
		t.Fatalf("rental line = %d, %v", amount, err)
	}
	var sum int64
	if err := pool.QueryRow(ctx,
		`SELECT amount_sum FROM cdr_period_totals WHERE period = $1`, period).Scan(&sum); err != nil || sum != 500 {
		t.Fatalf("ledger = %d, %v", sum, err)
	}
	if rec := doHTTP(t, h, "POST", "/fttx-rentals/run?period=nope", "admin", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad period %d, want 400", rec.Code)
	}
}
