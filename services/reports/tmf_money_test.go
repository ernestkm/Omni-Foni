package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	billingpb "omnifoni/billing/gen/billingpb"
	chargingpb "omnifoni/charging/gen/chargingpb"
)

const (
	testTMFBalancePath = "/tmf-api/balanceManagement/v4/balance"
	testTMFBillPath    = "/tmf-api/customerBillManagement/v5/customerBill"
)

type fakeTMFBilling struct {
	totalsReq  *billingpb.GetInvoicesByAccountsRequest
	invoiceReq *billingpb.GetInvoiceRequest
	totals     *billingpb.GetInvoicesByAccountsResponse
	invoice    *billingpb.GetInvoiceResponse
	err        error
}

func (f *fakeTMFBilling) GetInvoicesByAccounts(_ context.Context, req *billingpb.GetInvoicesByAccountsRequest, _ ...grpc.CallOption) (*billingpb.GetInvoicesByAccountsResponse, error) {
	f.totalsReq = req
	if f.err != nil {
		return nil, f.err
	}
	return f.totals, nil
}

func (f *fakeTMFBilling) GetInvoice(_ context.Context, req *billingpb.GetInvoiceRequest, _ ...grpc.CallOption) (*billingpb.GetInvoiceResponse, error) {
	f.invoiceReq = req
	if f.err != nil {
		return nil, f.err
	}
	return f.invoice, nil
}

type tmfMoneyTestAccountRef struct {
	ID   string `json:"id"`
	Type string `json:"@type"`
}

type tmfMoneyTestBalance struct {
	ID               string                 `json:"id"`
	Href             string                 `json:"href"`
	Account          tmfMoneyTestAccountRef `json:"account"`
	BalanceType      string                 `json:"balanceType"`
	AmountMinor      int64                  `json:"amountMinor"`
	CreditLimitMinor int64                  `json:"creditLimitMinor"`
	Currency         string                 `json:"currency"`
	Type             string                 `json:"@type"`
}

type tmfMoneyTestBalanceList struct {
	Balances   []tmfMoneyTestBalance `json:"balances"`
	NextCursor string                `json:"nextCursor"`
}

type tmfMoneyTestPeriod struct {
	StartDateTime time.Time `json:"startDateTime"`
	EndDateTime   time.Time `json:"endDateTime"`
}

type tmfMoneyTestBillItem struct {
	CallID         string `json:"callId"`
	ChargedSeconds int64  `json:"chargedSeconds"`
	AmountMinor    int64  `json:"amountMinor"`
	RatePerSec     string `json:"ratePerSec"`
	Type           string `json:"@type"`
}

type tmfMoneyTestBill struct {
	ID            string                 `json:"id"`
	Href          string                 `json:"href"`
	BillDate      time.Time              `json:"billDate"`
	BillingPeriod tmfMoneyTestPeriod     `json:"billingPeriod"`
	TotalMinor    int64                  `json:"totalMinor"`
	LineCount     int64                  `json:"lineCount"`
	Account       tmfMoneyTestAccountRef `json:"account"`
	BillItem      []tmfMoneyTestBillItem `json:"billItem"`
	Type          string                 `json:"@type"`
}

type tmfMoneyTestError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Type    string `json:"@type"`
}

func newTMFMoneyFacade(t *testing.T, charges *fakeCharges, billing *fakeTMFBilling) (*httptest.Server, *httpServer) {
	t.Helper()
	h := &httpServer{
		api:     &reportsServer{charges: charges},
		billing: billing,
		auth:    NewAuthenticator(fakeIdentity(t).URL),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+testTMFBalancePath, h.ListTMFBalances)
	mux.HandleFunc("GET "+testTMFBalancePath+"/{id}", h.GetTMFBalance)
	mux.HandleFunc("GET "+testTMFBillPath, h.ListTMFCustomerBills)
	mux.HandleFunc("GET "+testTMFBillPath+"/{id}", h.GetTMFCustomerBill)
	mux.HandleFunc("GET /reports/low-balance", h.LowBalance)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, h
}

func doTMFMoney(t *testing.T, method, url, token string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body strings.Builder
	if _, err := io.Copy(&body, resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, []byte(body.String())
}

func decodeTMFMoney(t *testing.T, body []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

func assertTMFMoneyError(t *testing.T, code int, body []byte, want int) {
	t.Helper()
	if code != want {
		t.Fatalf("status = %d, want %d: %s", code, want, body)
	}
	var failure tmfMoneyTestError
	decodeTMFMoney(t, body, &failure)
	if failure.Code == "" || failure.Message == "" || failure.Reason == "" || failure.Type != "Error" {
		t.Fatalf("error = %+v, want TMF Error", failure)
	}
}

func TestTMFBalanceListGetAndScope(t *testing.T) {
	charges := &fakeCharges{balance: &chargingpb.ListLowBalanceResponse{
		Accounts: []*chargingpb.BalanceRow{{
			AccountId: "a1", Kind: "prepaid", Balance: 1250, CreditLimit: 0, Currency: "ZAR",
		}},
		NextCursor: "next-balance",
	}}
	srv, _ := newTMFMoneyFacade(t, charges, &fakeTMFBilling{})

	code, headers, body := doTMFMoney(t, "GET",
		srv.URL+testTMFBalancePath+"?thresholdMinor=2000&limit=1&cursor=current", "reseller")
	if code != http.StatusOK {
		t.Fatalf("list balances = %d: %s", code, body)
	}
	var listed tmfMoneyTestBalanceList
	decodeTMFMoney(t, body, &listed)
	if listed.NextCursor != "next-balance" || len(listed.Balances) != 1 {
		t.Fatalf("balances = %+v", listed)
	}
	balance := listed.Balances[0]
	if balance.ID != "a1" || balance.Href != testTMFBalancePath+"/a1" ||
		balance.Account.ID != "a1" || balance.Account.Type != "AccountRef" ||
		balance.BalanceType != "prepaid" || balance.AmountMinor != 1250 ||
		balance.CreditLimitMinor != 0 || balance.Currency != "ZAR" || balance.Type != "Balance" {
		t.Fatalf("balance = %+v", balance)
	}
	if charges.balanceReq.GetThresholdMinor() != 2000 || charges.balanceReq.GetLimit() != 1 ||
		charges.balanceReq.GetCursor() != "current" || len(charges.balanceReq.GetAccountIds()) != 1 ||
		charges.balanceReq.GetAccountIds()[0] != "a1" {
		t.Fatalf("balance request = %+v", charges.balanceReq)
	}
	if got := headers.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("Content-Type = %q", got)
	}

	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"/a1", "reseller")
	if code != http.StatusOK {
		t.Fatalf("get balance = %d: %s", code, body)
	}
	decodeTMFMoney(t, body, &balance)
	if balance.ID != "a1" || balance.AmountMinor != 1250 {
		t.Fatalf("get balance = %+v", balance)
	}
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"/a2", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusNotFound)

	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"?account_id=a2", "reseller")
	if code != http.StatusOK {
		t.Fatalf("cross-tenant list = %d: %s", code, body)
	}
	decodeTMFMoney(t, body, &listed)
	if len(listed.Balances) != 0 {
		t.Fatalf("cross-tenant balances = %+v", listed.Balances)
	}

	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"?tenant_id=t2", "admin")
	if code != http.StatusOK {
		t.Fatalf("admin balance list = %d: %s", code, body)
	}
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath, "admin")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath, "user")
	if code != http.StatusOK {
		t.Fatalf("user balance list = %d: %s", code, body)
	}
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath, "")
	assertTMFMoneyError(t, code, body, http.StatusUnauthorized)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"?thresholdMinor=bad", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"?limit=0", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
}

func TestTMFBalanceDefaultsAndSourceErrors(t *testing.T) {
	charges := &fakeCharges{balance: &chargingpb.ListLowBalanceResponse{}}
	srv, _ := newTMFMoneyFacade(t, charges, &fakeTMFBilling{})
	code, _, body := doTMFMoney(t, "GET", srv.URL+testTMFBalancePath, "reseller")
	if code != http.StatusOK {
		t.Fatalf("default list = %d: %s", code, body)
	}
	if charges.balanceReq.GetThresholdMinor() != int64(^uint64(0)>>1) || charges.balanceReq.GetLimit() != 100 {
		t.Fatalf("default request = %+v", charges.balanceReq)
	}

	charges.err = status.Error(codes.InvalidArgument, "invalid cursor")
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath+"?cursor=bad", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	charges.err = status.Error(codes.Unavailable, "charging down")
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBalancePath, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusServiceUnavailable)

	// The existing low-balance report keeps its legacy envelope and shape.
	charges.err = nil
	code, _, body = doTMFMoney(t, "GET", srv.URL+"/reports/low-balance", "reseller")
	if code != http.StatusOK {
		t.Fatalf("legacy low balance = %d: %s", code, body)
	}
	var legacy map[string]any
	decodeTMFMoney(t, body, &legacy)
	if _, ok := legacy["accounts"]; !ok {
		t.Fatalf("legacy response = %+v", legacy)
	}
}

func TestTMFCustomerBillListAndPeriod(t *testing.T) {
	billing := &fakeTMFBilling{totals: &billingpb.GetInvoicesByAccountsResponse{
		Totals: []*billingpb.AccountTotal{{AccountId: "a1", TotalMinor: 30, LineCount: 2}},
	}}
	srv, _ := newTMFMoneyFacade(t, &fakeCharges{}, billing)
	code, headers, body := doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-11&limit=1", "reseller")
	if code != http.StatusOK || headers.Get("X-Total-Count") != "1" {
		t.Fatalf("bill list = %d total %q: %s", code, headers.Get("X-Total-Count"), body)
	}
	var bills []tmfMoneyTestBill
	decodeTMFMoney(t, body, &bills)
	if len(bills) != 1 {
		t.Fatalf("bills = %+v", bills)
	}
	bill := bills[0]
	wantID := base64.RawURLEncoding.EncodeToString([]byte("a1|2026-11"))
	if bill.ID != wantID || bill.Href != testTMFBillPath+"/"+wantID ||
		bill.TotalMinor != 30 || bill.LineCount != 2 || bill.Account.ID != "a1" ||
		bill.Type != "CustomerBill" || bill.BillDate.Format(time.RFC3339) != "2026-11-01T00:00:00Z" ||
		bill.BillingPeriod.StartDateTime.Format(time.RFC3339) != "2026-11-01T00:00:00Z" ||
		bill.BillingPeriod.EndDateTime.Format(time.RFC3339) != "2026-12-01T00:00:00Z" {
		t.Fatalf("bill = %+v", bill)
	}
	if billing.totalsReq.GetPeriod() != "2026-11" || len(billing.totalsReq.GetAccountIds()) != 1 ||
		billing.totalsReq.GetAccountIds()[0] != "a1" {
		t.Fatalf("totals request = %+v", billing.totalsReq)
	}

	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-11&offset=1&limit=1", "reseller")
	if code != http.StatusOK {
		t.Fatalf("offset list = %d: %s", code, body)
	}
	decodeTMFMoney(t, body, &bills)
	if len(bills) != 0 {
		t.Fatalf("offset bills = %+v", bills)
	}
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-11&account_id=a2", "reseller")
	if code != http.StatusOK {
		t.Fatalf("cross-tenant bills = %d: %s", code, body)
	}
	decodeTMFMoney(t, body, &bills)
	if len(bills) != 0 {
		t.Fatalf("cross-tenant bills = %+v", bills)
	}
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-13", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-11&offset=-1", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
}

func TestTMFCustomerBillDetailAndErrors(t *testing.T) {
	billing := &fakeTMFBilling{invoice: &billingpb.GetInvoiceResponse{
		AccountId: "a1", Period: "2026-11", TotalMinor: 30, LineCount: 2,
		Lines: []*billingpb.InvoiceLine{
			{CallId: "call-1", ChargedSeconds: 60, AmountMinor: 10, RatePerSec: "0.100000"},
			{CallId: "call-2", ChargedSeconds: 120, AmountMinor: 20, RatePerSec: "0.200000"},
		},
	}}
	srv, _ := newTMFMoneyFacade(t, &fakeCharges{}, billing)
	id := base64.RawURLEncoding.EncodeToString([]byte("a1|2026-11"))
	code, _, body := doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+id, "reseller")
	if code != http.StatusOK {
		t.Fatalf("bill detail = %d: %s", code, body)
	}
	var bill tmfMoneyTestBill
	decodeTMFMoney(t, body, &bill)
	if bill.ID != id || bill.TotalMinor != 30 || bill.LineCount != 2 || len(bill.BillItem) != 2 {
		t.Fatalf("bill = %+v", bill)
	}
	if bill.BillItem[0].CallID != "call-1" || bill.BillItem[0].ChargedSeconds != 60 ||
		bill.BillItem[0].AmountMinor != 10 || bill.BillItem[0].RatePerSec != "0.100000" ||
		bill.BillItem[0].Type != "BillItem" || bill.BillItem[1].CallID != "call-2" {
		t.Fatalf("bill items = %+v", bill.BillItem)
	}
	if billing.invoiceReq.GetAccountId() != "a1" || billing.invoiceReq.GetPeriod() != "2026-11" {
		t.Fatalf("invoice request = %+v", billing.invoiceReq)
	}

	otherID := base64.RawURLEncoding.EncodeToString([]byte("a2|2026-11"))
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+otherID, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusNotFound)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/bad", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	badPeriod := base64.RawURLEncoding.EncodeToString([]byte("a1|2026-13"))
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+badPeriod, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)

	billing.invoice.LineCount = 0
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+id, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusNotFound)
	billing.err = status.Error(codes.InvalidArgument, "bad period")
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+id, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusBadRequest)
	billing.err = status.Error(codes.Unavailable, "billing down")
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"/"+id, "reseller")
	assertTMFMoneyError(t, code, body, http.StatusServiceUnavailable)
	code, _, body = doTMFMoney(t, "GET", srv.URL+testTMFBillPath+"?period=2026-11", "reseller")
	assertTMFMoneyError(t, code, body, http.StatusServiceUnavailable)
}
