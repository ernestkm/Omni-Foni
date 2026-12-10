package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// resetClosure clears every table the closure job can touch, including the run
// ledger and the hold interlock, so each case starts from an empty world.
func resetClosure(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE sessions, users, tenants, accounts, parties, party_roles,
		 billing_accounts, account_access, commission_rules, retention_runs,
		 legal_holds CASCADE`); err != nil {
		t.Fatal(err)
	}
}

func seedTenant(t *testing.T, name, parent string) string {
	t.Helper()
	var id string
	var err error
	if parent == "" {
		err = pool.QueryRow(context.Background(),
			`INSERT INTO tenants (name) VALUES ($1) RETURNING tenant_id::text`, name).Scan(&id)
	} else {
		err = pool.QueryRow(context.Background(),
			`INSERT INTO tenants (name, parent_tenant_id) VALUES ($1, $2) RETURNING tenant_id::text`,
			name, parent).Scan(&id)
	}
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func seedUser(t *testing.T, tenantID, email, role string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO users (tenant_id, email, password_hash, role)
		 VALUES ($1, $2, 'x', $3) RETURNING user_id::text`, tenantID, email, role).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedParty(t *testing.T, tenantID, name string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO parties (tenant_id, party_type, display_name)
		 VALUES ($1, 'individual', $2) RETURNING party_id::text`, tenantID, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedPartyRole(t *testing.T, partyID, tenantID, roleType string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO party_roles (party_id, tenant_id, role_type) VALUES ($1, $2, $3)`,
		partyID, tenantID, roleType); err != nil {
		t.Fatal(err)
	}
}

// seedBillingAccount inserts a billing account whose window is already set.
// A zero effectiveTo means no end date.
func seedBillingAccount(t *testing.T, tenantID, partyID, name, state string, from, to time.Time) string {
	t.Helper()
	var end any
	if !to.IsZero() {
		end = to
	}
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from, effective_to)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING billing_account_id::text`,
		tenantID, partyID, name, state, from, end).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedAccount(t *testing.T, accountID, tenantID, createdBy, billingAccountID string) {
	t.Helper()
	var billing any
	if billingAccountID != "" {
		billing = billingAccountID
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id)
		 VALUES ($1, $2, $3, $4)`, accountID, tenantID, createdBy, billing); err != nil {
		t.Fatal(err)
	}
}

func seedAccess(t *testing.T, accountID, userID, tenantID, accessRole, grantedBy string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO account_access (account_id, user_id, tenant_id, access_role, granted_by)
		 VALUES ($1, $2, $3, $4, $5)`, accountID, userID, tenantID, accessRole, grantedBy); err != nil {
		t.Fatal(err)
	}
}

func seedCommissionRule(t *testing.T, tenantID, createdBy string, rateBps int, from time.Time, to *time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO commission_rules (tenant_id, rate_bps, effective_from, effective_to, created_by)
		 VALUES ($1, $2, $3, $4, $5)`, tenantID, rateBps, from, to, createdBy); err != nil {
		t.Fatal(err)
	}
}

// closedAccountFixture builds a tenant whose single user owns one account under
// a closed billing account past the grace window.
type closedFixture struct {
	tenantID         string
	userID           string
	partyID          string
	billingAccountID string
	accountID        string
}

func seedClosedAccount(t *testing.T, tenantName, parent string, closedAt time.Time) closedFixture {
	t.Helper()
	tenantID := seedTenant(t, tenantName, parent)
	userID := seedUser(t, tenantID, tenantName+"@example.test", "admin")
	partyID := seedParty(t, tenantID, tenantName+" party")
	seedPartyRole(t, partyID, tenantID, "customer")
	billingID := seedBillingAccount(t, tenantID, partyID, tenantName+" billing", "closed",
		closedAt.Add(-30*24*time.Hour), closedAt)
	accountID := "acct-" + tenantName
	seedAccount(t, accountID, tenantID, userID, billingID)
	seedAccess(t, accountID, userID, tenantID, "owner", userID)
	return closedFixture{
		tenantID:         tenantID,
		userID:           userID,
		partyID:          partyID,
		billingAccountID: billingID,
		accountID:        accountID,
	}
}

func mustCount(t *testing.T, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertGone(t *testing.T, table, column, id string) {
	t.Helper()
	if n := mustCount(t, `SELECT count(*) FROM `+table+` WHERE `+column+` = $1`, id); n != 0 {
		t.Fatalf("%s.%s %s survived closure", table, column, id)
	}
}

// TestClosureDeletesClosedAccountPastGrace: the whole chain for a closed
// billing account past grace disappears in dependency order.
func TestClosureDeletesClosedAccountPastGrace(t *testing.T) {
	resetClosure(t)
	f := seedClosedAccount(t, "closed", "", time.Now().Add(-40*24*time.Hour))

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Held || res.DryRun {
		t.Fatalf("result = %+v, want a real unheld run", res)
	}
	for _, step := range []string{"account_access", "accounts", "billing_accounts", "party_roles", "parties"} {
		if res.Deleted[step] != 1 {
			t.Fatalf("deleted[%s] = %d, want 1 (all counts %v)", step, res.Deleted[step], res.Deleted)
		}
	}

	assertGone(t, "account_access", "account_id", f.accountID)
	assertGone(t, "accounts", "account_id", f.accountID)
	assertGone(t, "billing_accounts", "billing_account_id", f.billingAccountID)
	assertGone(t, "party_roles", "party_id", f.partyID)
	assertGone(t, "parties", "party_id", f.partyID)
	if n := mustCount(t, `SELECT count(*) FROM retention_runs WHERE run_id = $1`, res.RunID); n != 1 {
		t.Fatalf("retention_runs rows for run %d = %d, want 1", res.RunID, n)
	}
}

// TestClosureKeepsOpenAndInGraceAccounts: only a closed window past the grace
// cutoff is eligible.
func TestClosureKeepsOpenAndInGraceAccounts(t *testing.T) {
	resetClosure(t)
	tenantID := seedTenant(t, "tenant", "")
	userID := seedUser(t, tenantID, "user@example.test", "admin")

	partyID := seedParty(t, tenantID, "party")
	seedPartyRole(t, partyID, tenantID, "customer")
	openBilling := seedBillingAccount(t, tenantID, partyID, "open", "active",
		time.Now().Add(-60*24*time.Hour), time.Time{})
	seedAccount(t, "acct-open", tenantID, userID, openBilling)

	recentParty := seedParty(t, tenantID, "recent party")
	seedPartyRole(t, recentParty, tenantID, "customer")
	recentBilling := seedBillingAccount(t, tenantID, recentParty, "recent", "closed",
		time.Now().Add(-10*24*time.Hour), time.Now().Add(-24*time.Hour))
	seedAccount(t, "acct-recent", tenantID, userID, recentBilling)

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["billing_accounts"] != 0 || res.Deleted["accounts"] != 0 {
		t.Fatalf("deleted = %v, want nothing inside grace or open", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM billing_accounts`); n != 2 {
		t.Fatalf("billing_accounts = %d, want 2", n)
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts`); n != 2 {
		t.Fatalf("accounts = %d, want 2", n)
	}
	if n := mustCount(t, `SELECT count(*) FROM parties`); n != 2 {
		t.Fatalf("parties = %d, want 2", n)
	}
}

// TestClosureHonoursHold: an active identity hold freezes the class and still
// leaves one held run row behind.
func TestClosureHonoursHold(t *testing.T) {
	resetClosure(t)
	f := seedClosedAccount(t, "held", "", time.Now().Add(-40*24*time.Hour))
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO legal_holds (class_id, reference, reason, created_by)
		 VALUES ($1, 'case-1', 'litigation', 'test')`, identityClassID); err != nil {
		t.Fatal(err)
	}

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("held run: %v", err)
	}
	if !res.Held {
		t.Fatal("Held = false, want true")
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = $1`, f.accountID); n != 1 {
		t.Fatal("held run deleted the account")
	}
	if n := mustCount(t, `SELECT count(*) FROM retention_runs WHERE held AND run_id = $1`, res.RunID); n != 1 {
		t.Fatalf("held run rows = %d, want 1", n)
	}
}

// TestClosureDryRunCountsWithoutDeleting: a dry run reports exact counts,
// changes nothing, and records a dry run row.
func TestClosureDryRunCountsWithoutDeleting(t *testing.T) {
	resetClosure(t)
	f := seedClosedAccount(t, "dry", "", time.Now().Add(-40*24*time.Hour))

	res, err := RunClosure(context.Background(), pool, 30, "test", true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !res.DryRun || res.Deleted["billing_accounts"] != 1 || res.Deleted["accounts"] != 1 {
		t.Fatalf("dry run result = %+v, want one counted account", res)
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = $1`, f.accountID); n != 1 {
		t.Fatal("dry run deleted the account")
	}
	if n := mustCount(t, `SELECT count(*) FROM retention_runs WHERE dry_run AND run_id = $1`, res.RunID); n != 1 {
		t.Fatalf("dry run rows = %d, want 1", n)
	}
}

// TestClosureRerunIsNoOp: the first run clears the fixture, the second counts
// zero and still audits itself.
func TestClosureRerunIsNoOp(t *testing.T) {
	resetClosure(t)
	seedClosedAccount(t, "twice", "", time.Now().Add(-40*24*time.Hour))

	first, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if first.Deleted["billing_accounts"] != 1 {
		t.Fatalf("first run deleted = %v, want one billing account", first.Deleted)
	}
	second, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	for step, n := range second.Deleted {
		if n != 0 {
			t.Fatalf("second run deleted[%s] = %d, want 0", step, n)
		}
	}
	if n := mustCount(t, `SELECT count(*) FROM retention_runs`); n != 2 {
		t.Fatalf("retention_runs = %d, want 2", n)
	}
}

// TestClosureKeepsRootTenant: a root tenant is never deleted, while an emptied
// child tenant is.
func TestClosureKeepsRootTenant(t *testing.T) {
	resetClosure(t)
	root := seedTenant(t, "root", "")
	// A closed billing account directly on the root tenant: its user can go,
	// but the root tenant itself must survive.
	rootUser := seedUser(t, root, "root@example.test", "admin")
	rootParty := seedParty(t, root, "root party")
	seedPartyRole(t, rootParty, root, "customer")
	rootBilling := seedBillingAccount(t, root, rootParty, "root billing", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	seedAccount(t, "acct-root", root, rootUser, rootBilling)

	// A child tenant whose only content is the same closed shape.
	childUser := seedUser(t, seedTenant(t, "child", root), "child@example.test", "admin")
	var child string
	if err := pool.QueryRow(context.Background(),
		`SELECT tenant_id::text FROM users WHERE user_id = $1`, childUser).Scan(&child); err != nil {
		t.Fatal(err)
	}
	childParty := seedParty(t, child, "child party")
	seedPartyRole(t, childParty, child, "customer")
	childBilling := seedBillingAccount(t, child, childParty, "child billing", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	seedAccount(t, "acct-child", child, childUser, childBilling)

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["billing_accounts"] != 2 {
		t.Fatalf("deleted = %v, want both closed billing accounts", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM tenants WHERE tenant_id = $1`, root); n != 1 {
		t.Fatal("root tenant was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM tenants WHERE tenant_id = $1`, child); n != 0 {
		t.Fatal("emptied child tenant survived")
	}
}

// TestClosureKeepsSharedUserAndTenant: a user who still owns another account
// and a tenant with a second user both survive; only the closed account chain
// is removed.
func TestClosureKeepsSharedUserAndTenant(t *testing.T) {
	resetClosure(t)
	tenantID := seedTenant(t, "shared", "")
	owner := seedUser(t, tenantID, "owner@example.test", "admin")
	other := seedUser(t, tenantID, "other@example.test", "user")

	partyID := seedParty(t, tenantID, "party")
	seedPartyRole(t, partyID, tenantID, "customer")
	billingID := seedBillingAccount(t, tenantID, partyID, "closed", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	seedAccount(t, "acct-shared-closed", tenantID, owner, billingID)
	seedAccount(t, "acct-shared-live", tenantID, owner, "")

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["accounts"] != 1 || res.Deleted["billing_accounts"] != 1 {
		t.Fatalf("deleted = %v, want only the closed chain", res.Deleted)
	}
	if res.Deleted["users"] != 0 || res.Deleted["tenants"] != 0 {
		t.Fatalf("deleted = %v, want the shared user and tenant kept", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = 'acct-shared-live'`); n != 1 {
		t.Fatal("the live account was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM users WHERE user_id = $1`, owner); n != 1 {
		t.Fatal("owner user was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM users WHERE user_id = $1`, other); n != 1 {
		t.Fatal("second user was deleted")
	}
}

// TestClosurePrunesExpiredCommissionRulesForAffectedTenant: only rules whose
// window ended before the cutoff are removed.
func TestClosurePrunesExpiredCommissionRulesForAffectedTenant(t *testing.T) {
	resetClosure(t)
	f := seedClosedAccount(t, "commission", "", time.Now().Add(-40*24*time.Hour))
	old := time.Now().Add(-120 * 24 * time.Hour).Truncate(time.Microsecond)
	oldEnd := old.Add(24 * time.Hour)
	seedCommissionRule(t, f.tenantID, f.userID, 500, old, &oldEnd)
	liveFrom := time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Microsecond)
	seedCommissionRule(t, f.tenantID, f.userID, 700, liveFrom, nil)

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["commission_rules"] != 1 {
		t.Fatalf("deleted = %v, want one expired commission rule", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM commission_rules`); n != 1 {
		t.Fatalf("commission_rules = %d, want the live rule kept", n)
	}
}

// TestClosureKeepsUserAndTenantWithLiveAccount: a tenant that still holds a
// live account is not closing, so its only user and sessions survive even
// though a closed billing account in the same tenant was pruned.
func TestClosureKeepsUserAndTenantWithLiveAccount(t *testing.T) {
	resetClosure(t)
	root := seedTenant(t, "root", "")
	rootUser := seedUser(t, root, "root@example.test", "admin")
	child := seedTenant(t, "child", root)
	userID := seedUser(t, child, "child@example.test", "admin")
	seedSession(t, userID, "child-session", time.Hour)

	partyID := seedParty(t, child, "child party")
	seedPartyRole(t, partyID, child, "customer")
	closedBilling := seedBillingAccount(t, child, partyID, "closed", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	seedAccount(t, "acct-child-closed", child, userID, closedBilling)
	// The live account is created by the root admin, so the child user stays
	// eligible on every non-emptiness condition and only the gate saves it.
	seedAccount(t, "acct-child-live", child, rootUser, "")

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["accounts"] != 1 || res.Deleted["billing_accounts"] != 1 {
		t.Fatalf("deleted = %v, want only the closed chain", res.Deleted)
	}
	if res.Deleted["users"] != 0 || res.Deleted["sessions"] != 0 || res.Deleted["tenants"] != 0 {
		t.Fatalf("deleted = %v, want the live tenant's user, sessions and tenant kept", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM users WHERE user_id = $1`, userID); n != 1 {
		t.Fatal("the live tenant's only user was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM sessions WHERE token = 'child-session'`); n != 1 {
		t.Fatal("the live tenant's session was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM tenants WHERE tenant_id = $1`, child); n != 1 {
		t.Fatal("the live tenant was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = 'acct-child-live'`); n != 1 {
		t.Fatal("the live account was deleted")
	}
}

// TestClosureKeepsPartyWithOpenBillingAccount: a party with a second, open
// billing account keeps its customer role and survives the prune.
func TestClosureKeepsPartyWithOpenBillingAccount(t *testing.T) {
	resetClosure(t)
	tenantID := seedTenant(t, "party-tenant", "")
	userID := seedUser(t, tenantID, "party@example.test", "admin")
	partyID := seedParty(t, tenantID, "shared party")
	seedPartyRole(t, partyID, tenantID, "customer")

	closedBilling := seedBillingAccount(t, tenantID, partyID, "closed", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	openBilling := seedBillingAccount(t, tenantID, partyID, "open", "active",
		time.Now().Add(-70*24*time.Hour), time.Time{})
	seedAccount(t, "acct-party-closed", tenantID, userID, closedBilling)
	seedAccount(t, "acct-party-open", tenantID, userID, openBilling)

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["accounts"] != 1 || res.Deleted["billing_accounts"] != 1 {
		t.Fatalf("deleted = %v, want only the closed chain", res.Deleted)
	}
	if res.Deleted["party_roles"] != 0 || res.Deleted["parties"] != 0 {
		t.Fatalf("deleted = %v, want the open party and its role kept", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM party_roles WHERE party_id = $1 AND role_type = 'customer'`, partyID); n != 1 {
		t.Fatal("the open party's customer role was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM parties WHERE party_id = $1`, partyID); n != 1 {
		t.Fatal("the open party was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM billing_accounts WHERE billing_account_id = $1`, openBilling); n != 1 {
		t.Fatal("the open billing account was deleted")
	}
}

// TestClosureKeepsCommissionRuleWithLiveAccount: a tenant that still holds a
// live account is not closing, so its expired commission history survives.
func TestClosureKeepsCommissionRuleWithLiveAccount(t *testing.T) {
	resetClosure(t)
	tenantID := seedTenant(t, "commission-live", "")
	userID := seedUser(t, tenantID, "commission-live@example.test", "admin")
	partyID := seedParty(t, tenantID, "commission party")
	seedPartyRole(t, partyID, tenantID, "customer")
	closedBilling := seedBillingAccount(t, tenantID, partyID, "closed", "closed",
		time.Now().Add(-70*24*time.Hour), time.Now().Add(-40*24*time.Hour))
	seedAccount(t, "acct-commission-closed", tenantID, userID, closedBilling)
	seedAccount(t, "acct-commission-live", tenantID, userID, "")

	old := time.Now().Add(-120 * 24 * time.Hour).Truncate(time.Microsecond)
	oldEnd := old.Add(24 * time.Hour)
	seedCommissionRule(t, tenantID, userID, 500, old, &oldEnd)

	res, err := RunClosure(context.Background(), pool, 30, "test", false)
	if err != nil {
		t.Fatalf("RunClosure: %v", err)
	}
	if res.Deleted["commission_rules"] != 0 {
		t.Fatalf("deleted = %v, want no commission rule removed from a live tenant", res.Deleted)
	}
	if n := mustCount(t, `SELECT count(*) FROM commission_rules WHERE tenant_id = $1`, tenantID); n != 1 {
		t.Fatal("the live tenant's commission history was deleted")
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = 'acct-commission-closed'`); n != 0 {
		t.Fatal("the closed account survived")
	}
}

func newClosureServer(t *testing.T) http.Handler {
	t.Helper()
	resetClosure(t)
	id := NewIdentityServer(pool)
	mux := http.NewServeMux()
	registerIdentityRoutes(mux, id)
	return mux
}

func postRetention(t *testing.T, h http.Handler, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/retention/run", bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestRetentionRunRouteRequiresAdmin: no token is 401, a plain user is 403 and
// a malformed body is 400.
func TestRetentionRunRouteRequiresAdmin(t *testing.T) {
	h := newClosureServer(t)
	tenantID := seedTenant(t, "route", "")
	admin := seedUser(t, tenantID, "admin@example.test", "admin")
	plain := seedUser(t, tenantID, "plain@example.test", "user")
	seedSession(t, admin, "admin-token", time.Hour)
	seedSession(t, plain, "plain-token", time.Hour)

	if rec := postRetention(t, h, "", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", rec.Code)
	}
	if rec := postRetention(t, h, "plain-token", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user = %d, want 403", rec.Code)
	}
	if rec := postRetention(t, h, "admin-token", `{"dry_run":"yes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body = %d, want 400", rec.Code)
	}
}

// TestRetentionRunRouteRunsDryRun: an admin call returns the run summary and
// leaves the candidate rows in place.
func TestRetentionRunRouteRunsDryRun(t *testing.T) {
	h := newClosureServer(t)
	f := seedClosedAccount(t, "route-run", "", time.Now().Add(-40*24*time.Hour))
	admin := seedUser(t, f.tenantID, "admin2@example.test", "admin")
	seedSession(t, admin, "admin-run-token", time.Hour)

	rec := postRetention(t, h, "admin-run-token", `{"dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out ClosureResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Class != identityClassID || !out.DryRun || out.Held || out.Deleted["accounts"] != 1 || out.RunID == 0 {
		t.Fatalf("response = %+v, want a dry identity run with one account", out)
	}
	if n := mustCount(t, `SELECT count(*) FROM accounts WHERE account_id = $1`, f.accountID); n != 1 {
		t.Fatal("route dry run deleted the account")
	}
}

// TestParseClosureGraceDays: the env var is an integer greater than or equal to
// zero; anything else fails boot.
func TestParseClosureGraceDays(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	if days, err := parseClosureGraceDays(get); err != nil || days != defaultClosureGraceDays {
		t.Fatalf("default = %d, %v; want %d", days, err, defaultClosureGraceDays)
	}
	for _, value := range []string{"0", "7", "365"} {
		env["IDENTITY_CLOSURE_GRACE_DAYS"] = value
		days, err := parseClosureGraceDays(get)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if want := map[string]int{"0": 0, "7": 7, "365": 365}[value]; days != want {
			t.Fatalf("%q = %d, want %d", value, days, want)
		}
	}
	for _, value := range []string{"-1", "abc", "1.5"} {
		env["IDENTITY_CLOSURE_GRACE_DAYS"] = value
		if _, err := parseClosureGraceDays(get); err == nil {
			t.Fatalf("%q accepted, want an error", value)
		}
	}
}
