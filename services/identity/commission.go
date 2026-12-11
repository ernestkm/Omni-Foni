package main

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"omnifoni/observability"

	billingpb "omnifoni/billing/gen/billingpb"
)

// periodRE is the billing.v1 YYYY-MM period syntax.
var periodRE = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

type commissionAccountJSON struct {
	AccountID       string `json:"account_id"`
	TenantID        string `json:"tenant_id"`
	TotalMinor      int64  `json:"total_minor"`
	CommissionMinor int64  `json:"commission_minor"`
	LineCount       int64  `json:"line_count"`
}

type commissionTenantJSON struct {
	TenantID        string `json:"tenant_id"`
	TotalMinor      int64  `json:"total_minor"`
	CommissionMinor int64  `json:"commission_minor"`
	LineCount       int64  `json:"line_count"`
}

type commissionJSON struct {
	TenantID        string                  `json:"tenant_id"`
	Period          string                  `json:"period"`
	RateBPS         int                     `json:"rate_bps"`
	TotalMinor      int64                   `json:"total_minor"`
	CommissionMinor int64                   `json:"commission_minor"`
	Accounts        []commissionAccountJSON `json:"accounts"`
	Tenants         []commissionTenantJSON  `json:"tenants"`
}

// CommissionServer answers the reseller commission report: self+descendant
// tenant accounts joined against billing invoice totals for one period.
type CommissionServer struct {
	id      *IdentityServer
	billing billingpb.BillingClient
}

func NewCommissionServer(id *IdentityServer, billing billingpb.BillingClient) *CommissionServer {
	return &CommissionServer{id: id, billing: billing}
}

// roundedCommission applies ROUND(total*rate/10000), half away from zero.
// big.Int keeps the intermediate multiplication and rounding exact for every
// int64 billing total; an unrepresentable final value fails closed.
func roundedCommission(total int64, rate int) (int64, error) {
	if total == 0 || rate == 0 {
		return 0, nil
	}
	numerator := new(big.Int).Mul(big.NewInt(total), big.NewInt(int64(rate)))
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, big.NewInt(10000), remainder)
	twiceRemainder := new(big.Int).Lsh(new(big.Int).Abs(remainder), 1)
	if twiceRemainder.Cmp(big.NewInt(10000)) >= 0 {
		if numerator.Sign() > 0 {
			quotient.Add(quotient, big.NewInt(1))
		} else {
			quotient.Sub(quotient, big.NewInt(1))
		}
	}
	if !quotient.IsInt64() {
		return 0, errors.New("commission amount overflows int64")
	}
	return quotient.Int64(), nil
}

// ServeHTTP implements GET /commission?tenant_id=&period=YYYY-MM. The earning
// tenant's latest month-start rule applies to its complete descendant tree.
// Account and tenant sums reconcile exactly to the top-level totals.
func (s *CommissionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, role, tenantID, err := s.id.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role == "user" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	scope := r.URL.Query().Get("tenant_id")
	if role != "admin" {
		scope = tenantID
	}
	if scope == "" {
		http.Error(w, "tenant_id required", http.StatusBadRequest)
		return
	}
	if !validUUID(scope) {
		http.Error(w, "invalid tenant_id", http.StatusBadRequest)
		return
	}
	period := r.URL.Query().Get("period")
	if !periodRE.MatchString(period) {
		http.Error(w, "period must be YYYY-MM", http.StatusBadRequest)
		return
	}
	report, err := s.report(r.Context(), scope, period)
	if err != nil {
		s.id.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// report computes the commission for one earning tenant and period. The
// on-demand report and payout accrual share it.
func (s *CommissionServer) report(ctx context.Context, scope, period string) (commissionJSON, error) {
	periodStart, _ := time.Parse("2006-01", period)
	rate, err := s.id.commissionRateAt(ctx, scope, periodStart)
	if err != nil {
		return commissionJSON{}, err
	}
	report := commissionJSON{TenantID: scope, Period: period, RateBPS: rate,
		Accounts: []commissionAccountJSON{}, Tenants: []commissionTenantJSON{}}

	rows, err := s.id.pool.Query(ctx,
		`WITH RECURSIVE tenant_tree(tenant_id) AS (
		     SELECT tenant_id FROM tenants WHERE tenant_id = $1::uuid
		     UNION
		     SELECT t.tenant_id FROM tenants t
		       JOIN tenant_tree tt ON t.parent_tenant_id = tt.tenant_id
		 )
		 SELECT a.account_id, a.tenant_id::text FROM accounts a
		   JOIN tenant_tree tt ON tt.tenant_id = a.tenant_id
		 ORDER BY a.account_id`, scope)
	if err != nil {
		return commissionJSON{}, err
	}
	defer rows.Close()
	accountTenants := map[string]string{}
	var accountIDs []string
	for rows.Next() {
		var accountID, accountTenant string
		if err := rows.Scan(&accountID, &accountTenant); err != nil {
			return commissionJSON{}, err
		}
		accountIDs = append(accountIDs, accountID)
		accountTenants[accountID] = accountTenant
	}
	if err := rows.Err(); err != nil {
		return commissionJSON{}, err
	}
	if len(accountIDs) == 0 {
		return report, nil
	}

	billCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := s.billing.GetInvoicesByAccounts(billCtx,
		&billingpb.GetInvoicesByAccountsRequest{AccountIds: accountIDs, Period: period})
	if err != nil {
		return commissionJSON{}, err
	}
	tenantTotals := map[string]*commissionTenantJSON{}
	for _, total := range res.GetTotals() {
		commission, err := roundedCommission(total.GetTotalMinor(), rate)
		if err != nil {
			return commissionJSON{}, err
		}
		accountTenant := accountTenants[total.GetAccountId()]
		report.Accounts = append(report.Accounts, commissionAccountJSON{
			AccountID: total.GetAccountId(), TenantID: accountTenant,
			TotalMinor: total.GetTotalMinor(), CommissionMinor: commission,
			LineCount: total.GetLineCount()})
		report.TotalMinor += total.GetTotalMinor()
		report.CommissionMinor += commission
		tenant := tenantTotals[accountTenant]
		if tenant == nil {
			tenant = &commissionTenantJSON{TenantID: accountTenant}
			tenantTotals[accountTenant] = tenant
		}
		tenant.TotalMinor += total.GetTotalMinor()
		tenant.CommissionMinor += commission
		tenant.LineCount += total.GetLineCount()
	}
	tenantIDs := make([]string, 0, len(tenantTotals))
	for tenantID := range tenantTotals {
		tenantIDs = append(tenantIDs, tenantID)
	}
	sort.Strings(tenantIDs)
	for _, tenantID := range tenantIDs {
		report.Tenants = append(report.Tenants, *tenantTotals[tenantID])
	}
	return report, nil
}

// DialBilling opens the identity→billing gRPC client used by /commission.
func DialBilling(addr string) (*grpc.ClientConn, error) {
	return grpc.NewClient(addr, append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}, observability.ClientOptions()...)...)
}
