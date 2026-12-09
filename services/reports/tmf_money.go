package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	billingpb "omnifoni/billing/gen/billingpb"
	pb "omnifoni/reports/gen/reportspb"
)

const (
	tmfBalanceBase = "/tmf-api/balanceManagement/v4/balance"
	tmfBillBase    = "/tmf-api/customerBillManagement/v5/customerBill"

	// The low-balance source returns balances at or below the threshold. The
	// maximum int64 therefore turns it into an all-balances read without
	// changing the charging contract.
	allBalancesThreshold = int64(^uint64(0) >> 1)
)

// BillingSource is the billing read surface used by the TMF bill handlers.
type BillingSource interface {
	GetInvoice(context.Context, *billingpb.GetInvoiceRequest, ...grpc.CallOption) (*billingpb.GetInvoiceResponse, error)
	GetInvoicesByAccounts(context.Context, *billingpb.GetInvoicesByAccountsRequest, ...grpc.CallOption) (*billingpb.GetInvoicesByAccountsResponse, error)
}

type tmfError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Type    string `json:"@type"`
}

func writeTMFError(w http.ResponseWriter, status int, reason string) {
	writeJSON(w, status, tmfError{
		Code: strconv.Itoa(status), Message: http.StatusText(status), Reason: reason, Type: "Error",
	})
}

func tmfSourceReason(w http.ResponseWriter, err error) bool {
	if status.Code(err) == codes.InvalidArgument {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return false
	}
	writeTMFError(w, http.StatusServiceUnavailable, "source unavailable")
	return false
}

func (h *httpServer) tmfMoneyScope(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	token, ok := bearer(r)
	if !ok {
		writeTMFError(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	_, ids, code, err := h.auth.Scope(r.Context(), token, r.URL.Query().Get("tenant_id"))
	if err != nil {
		if code == http.StatusUnauthorized {
			reason := "unauthorized"
			if err.Error() != "" {
				reason = err.Error()
			}
			writeTMFError(w, code, reason)
			return nil, false
		}
		writeTMFError(w, code, err.Error())
		return nil, false
	}
	return ids, true
}

func intersectTMFAccounts(allowed, requested []string) []string {
	if len(requested) == 0 {
		return allowed
	}
	return intersect(allowed, requested)
}

func tmfMoneyLimit(w http.ResponseWriter, raw string, fallback int) (int, bool) {
	if raw == "" {
		return fallback, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit <= 0 || limit > maxLimit {
		writeTMFError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(maxLimit))
		return 0, false
	}
	return limit, true
}

func tmfMoneyOffset(w http.ResponseWriter, raw string) (int, bool) {
	if raw == "" {
		return 0, true
	}
	offset, err := strconv.Atoi(raw)
	if err != nil || offset < 0 {
		writeTMFError(w, http.StatusBadRequest, "offset must be a non-negative integer")
		return 0, false
	}
	return offset, true
}

type tmfMoneyAccountRef struct {
	ID   string `json:"id"`
	Type string `json:"@type"`
}

type tmfBalance struct {
	ID               string             `json:"id"`
	Href             string             `json:"href"`
	Account          tmfMoneyAccountRef `json:"account"`
	BalanceType      string             `json:"balanceType"`
	AmountMinor      int64              `json:"amountMinor"`
	CreditLimitMinor int64              `json:"creditLimitMinor"`
	Currency         string             `json:"currency"`
	Type             string             `json:"@type"`
}

type tmfBalanceList struct {
	Balances   []tmfBalance `json:"balances"`
	NextCursor string       `json:"nextCursor"`
}

func tmfBalanceResponse(row *pb.BalanceRow) tmfBalance {
	return tmfBalance{
		ID: row.GetAccountId(), Href: tmfBalanceBase + "/" + row.GetAccountId(),
		Account:     tmfMoneyAccountRef{ID: row.GetAccountId(), Type: "AccountRef"},
		BalanceType: row.GetKind(), AmountMinor: row.GetBalance(),
		CreditLimitMinor: row.GetCreditLimit(), Currency: row.GetCurrency(), Type: "Balance",
	}
}

func (h *httpServer) ListTMFBalances(w http.ResponseWriter, r *http.Request) {
	ids, ok := h.tmfMoneyScope(w, r)
	if !ok {
		return
	}
	ids = intersectTMFAccounts(ids, r.URL.Query()["account_id"])
	if len(ids) == 0 {
		writeJSON(w, http.StatusOK, tmfBalanceList{Balances: []tmfBalance{}})
		return
	}
	threshold := allBalancesThreshold
	if raw := r.URL.Query().Get("thresholdMinor"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeTMFError(w, http.StatusBadRequest, "invalid thresholdMinor")
			return
		}
		threshold = value
	}
	limit, ok := tmfMoneyLimit(w, r.URL.Query().Get("limit"), defaultLimit)
	if !ok {
		return
	}
	resp, err := h.api.ListLowBalance(r.Context(), &pb.LowBalanceRequest{
		AccountIds: ids, ThresholdMinor: threshold, Limit: int32(limit), Cursor: r.URL.Query().Get("cursor"),
	})
	if err != nil {
		tmfSourceReason(w, err)
		return
	}
	out := tmfBalanceList{Balances: []tmfBalance{}, NextCursor: resp.GetNextCursor()}
	for _, row := range resp.GetAccounts() {
		out.Balances = append(out.Balances, tmfBalanceResponse(row))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *httpServer) GetTMFBalance(w http.ResponseWriter, r *http.Request) {
	ids, ok := h.tmfMoneyScope(w, r)
	if !ok {
		return
	}
	accountID := r.PathValue("id")
	allowed := false
	for _, id := range ids {
		if id == accountID {
			allowed = true
			break
		}
	}
	if !allowed {
		writeTMFError(w, http.StatusNotFound, "balance not found")
		return
	}
	resp, err := h.api.ListLowBalance(r.Context(), &pb.LowBalanceRequest{
		AccountIds: []string{accountID}, ThresholdMinor: allBalancesThreshold, Limit: 1,
	})
	if err != nil {
		tmfSourceReason(w, err)
		return
	}
	if len(resp.GetAccounts()) == 0 {
		writeTMFError(w, http.StatusNotFound, "balance not found")
		return
	}
	writeJSON(w, http.StatusOK, tmfBalanceResponse(resp.GetAccounts()[0]))
}

type tmfTimePeriod struct {
	StartDateTime time.Time `json:"startDateTime"`
	EndDateTime   time.Time `json:"endDateTime"`
}

type tmfBillItem struct {
	CallID         string `json:"callId"`
	ChargedSeconds int64  `json:"chargedSeconds"`
	AmountMinor    int64  `json:"amountMinor"`
	RatePerSec     string `json:"ratePerSec"`
	Type           string `json:"@type"`
}

type tmfCustomerBill struct {
	ID            string             `json:"id"`
	Href          string             `json:"href"`
	BillDate      time.Time          `json:"billDate"`
	BillingPeriod tmfTimePeriod      `json:"billingPeriod"`
	TotalMinor    int64              `json:"totalMinor"`
	LineCount     int64              `json:"lineCount"`
	Account       tmfMoneyAccountRef `json:"account"`
	BillItem      []tmfBillItem      `json:"billItem,omitempty"`
	Type          string             `json:"@type"`
}

func parseBillPeriod(value string) (time.Time, time.Time, error) {
	start, err := time.ParseInLocation("2006-01", value, time.UTC)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("period must be YYYY-MM")
	}
	return start, start.AddDate(0, 1, 0), nil
}

func billID(accountID, period string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(accountID + "|" + period))
}

func decodeBillID(id string) (string, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return "", "", errors.New("invalid bill id")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return "", "", errors.New("invalid bill id")
	}
	if _, _, err := parseBillPeriod(parts[1]); err != nil {
		return "", "", err
	}
	return parts[0], parts[1], nil
}

func tmfCustomerBillResponse(accountID, period string, totalMinor, lineCount int64, lines []*billingpb.InvoiceLine) tmfCustomerBill {
	start, end, _ := parseBillPeriod(period)
	id := billID(accountID, period)
	bill := tmfCustomerBill{
		ID: id, Href: tmfBillBase + "/" + id, BillDate: start,
		BillingPeriod: tmfTimePeriod{StartDateTime: start, EndDateTime: end},
		TotalMinor:    totalMinor, LineCount: lineCount,
		Account: tmfMoneyAccountRef{ID: accountID, Type: "AccountRef"}, Type: "CustomerBill",
	}
	if lines != nil {
		bill.BillItem = make([]tmfBillItem, 0, len(lines))
		for _, line := range lines {
			bill.BillItem = append(bill.BillItem, tmfBillItem{
				CallID: line.GetCallId(), ChargedSeconds: line.GetChargedSeconds(),
				AmountMinor: line.GetAmountMinor(), RatePerSec: line.GetRatePerSec(), Type: "BillItem",
			})
		}
	}
	return bill
}

func (h *httpServer) ListTMFCustomerBills(w http.ResponseWriter, r *http.Request) {
	ids, ok := h.tmfMoneyScope(w, r)
	if !ok {
		return
	}
	period := r.URL.Query().Get("period")
	if _, _, err := parseBillPeriod(period); err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	ids = intersectTMFAccounts(ids, r.URL.Query()["account_id"])
	if len(ids) == 0 {
		w.Header().Set("X-Total-Count", "0")
		writeJSON(w, http.StatusOK, []tmfCustomerBill{})
		return
	}
	offset, ok := tmfMoneyOffset(w, r.URL.Query().Get("offset"))
	if !ok {
		return
	}
	limit, ok := tmfMoneyLimit(w, r.URL.Query().Get("limit"), defaultLimit)
	if !ok {
		return
	}
	resp, err := h.billing.GetInvoicesByAccounts(r.Context(),
		&billingpb.GetInvoicesByAccountsRequest{AccountIds: ids, Period: period})
	if err != nil {
		tmfSourceReason(w, err)
		return
	}
	totals := resp.GetTotals()
	total := len(totals)
	if offset >= total {
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		writeJSON(w, http.StatusOK, []tmfCustomerBill{})
		return
	}
	end := offset + limit
	if end > total {
		end = total
	}
	out := make([]tmfCustomerBill, 0, end-offset)
	for _, row := range totals[offset:end] {
		out = append(out, tmfCustomerBillResponse(
			row.GetAccountId(), period, row.GetTotalMinor(), row.GetLineCount(), nil))
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
}

func (h *httpServer) GetTMFCustomerBill(w http.ResponseWriter, r *http.Request) {
	ids, ok := h.tmfMoneyScope(w, r)
	if !ok {
		return
	}
	accountID, period, err := decodeBillID(r.PathValue("id"))
	if err != nil {
		writeTMFError(w, http.StatusBadRequest, err.Error())
		return
	}
	allowed := false
	for _, id := range ids {
		if id == accountID {
			allowed = true
			break
		}
	}
	if !allowed {
		writeTMFError(w, http.StatusNotFound, "customer bill not found")
		return
	}
	resp, err := h.billing.GetInvoice(r.Context(), &billingpb.GetInvoiceRequest{
		AccountId: accountID, Period: period,
	})
	if err != nil {
		tmfSourceReason(w, err)
		return
	}
	if resp.GetLineCount() == 0 {
		writeTMFError(w, http.StatusNotFound, "customer bill not found")
		return
	}
	writeJSON(w, http.StatusOK, tmfCustomerBillResponse(
		resp.GetAccountId(), resp.GetPeriod(), resp.GetTotalMinor(), resp.GetLineCount(), resp.GetLines()))
}
