package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/observability"
	"omnifoni/retention"

	billingpb "omnifoni/billing/gen/billingpb"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	dsn := env("IDENTITY_DSN", "postgres://postgres:dev-only@postgres:5432/identity")
	addr := env("IDENTITY_ADDR", ":50056")

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	observability.SetupLogging("identity")
	shutdown, err := observability.Init(ctx, "identity")
	if err != nil {
		slog.Warn("tracing disabled", "err", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		slog.Error("db pool", "err", err)
		os.Exit(1)
	}
	if err := Migrate(ctx, pool); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}

	retentionOpts, err := retention.ParseOptions(os.Getenv)
	if err != nil {
		slog.Error("retention options", "err", err)
		os.Exit(1)
	}
	closureGraceDays, err := parseClosureGraceDays(os.Getenv)
	if err != nil {
		slog.Error("closure options", "err", err)
		os.Exit(1)
	}
	if retentionOpts.Interval > 0 {
		go RunRetentionTicker(ctx, pool, retentionOpts, closureGraceDays)
	}

	billingAddr := env("IDENTITY_BILLING_ADDR", "localhost:50054")
	bc, err := DialBilling(billingAddr)
	if err != nil {
		slog.Error("billing client", "err", err)
		os.Exit(1)
	}

	id := NewIdentityServer(pool)
	id.closureGraceDays = closureGraceDays
	oidcCfg, oidcOn, err := oidcConfigFromEnv(os.Getenv)
	if err != nil {
		slog.Error("oidc options", "err", err)
		os.Exit(1)
	}
	if oidcOn {
		id.oidc = newOIDCProvider(oidcCfg)
		slog.Info("identity sso enabled", "issuer", oidcCfg.Issuer)
	}
	resetMailer, err := newResetMailer(os.Getenv)
	if err != nil {
		slog.Error("password reset smtp", "err", err)
		os.Exit(1)
	}
	resetTTL, err := parseResetTTL(os.Getenv)
	if err != nil {
		slog.Error("password reset ttl", "err", err)
		os.Exit(1)
	}
	id.configureReset(resetMailer, resetTTL, env("IDENTITY_CONSOLE_URL", "http://localhost:5173"))
	id.internalToken = os.Getenv("IDENTITY_INTERNAL_TOKEN")
	if resetMailer != nil {
		slog.Info("identity password reset enabled", "ttl", resetTTL, "smtp", resetMailer.addr)
	}
	depth, err := strconv.Atoi(env("IDENTITY_MAX_TENANT_DEPTH", "3"))
	if err != nil || depth < 0 {
		slog.Error("IDENTITY_MAX_TENANT_DEPTH must be a non-negative integer")
		os.Exit(1)
	}
	id.maxTenantDepth = depth
	commission := NewCommissionServer(id, billingpb.NewBillingClient(bc))
	mux := http.NewServeMux()
	registerIdentityRoutes(mux, id)
	mux.HandleFunc("GET /commission", commission.ServeHTTP)
	mux.HandleFunc("POST /commission/payouts", commission.CreateCommissionPayout)
	mux.HandleFunc("GET /commission/payouts", commission.ListCommissionPayouts)
	mux.HandleFunc("PATCH /commission/payouts/{payout_id}", commission.PatchCommissionPayout)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := &http.Server{Addr: addr, Handler: observability.Middleware(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("identity up", "addr", addr)
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}

// registerIdentityRoutes is shared by the production server and integration
// tests so the contract checker and tests see exactly the same route surface.
func registerIdentityRoutes(mux *http.ServeMux, id *IdentityServer) {
	mux.HandleFunc("POST /bootstrap", id.Bootstrap)
	mux.HandleFunc("POST /users", id.CreateUser)
	mux.HandleFunc("POST /users/{user_id}/password", id.ResetUserPassword)
	mux.HandleFunc("GET /users", id.ListUsers)
	mux.HandleFunc("POST /tenants", id.CreateTenant)
	mux.HandleFunc("GET /tenants", id.ListTenants)
	mux.HandleFunc("PATCH /tenants/{tenant_id}", id.PatchTenant)
	mux.HandleFunc("POST /wholesale-commitments", id.CreateWholesaleCommitment)
	mux.HandleFunc("GET /wholesale-commitments", id.ListWholesaleCommitments)
	mux.HandleFunc("POST /wholesale-allocations", id.CreateWholesaleAllocation)
	mux.HandleFunc("POST /mvnx/tenants/onboard", id.OnboardMVNXTenant)
	mux.HandleFunc("GET /internal/sender-profile", id.GetSenderProfile)
	mux.HandleFunc("GET /wholesale-allocations", id.ListWholesaleAllocations)
	mux.HandleFunc("POST /sessions", id.Login)
	mux.HandleFunc("POST /password-reset", id.RequestPasswordReset)
	mux.HandleFunc("POST /password-reset/confirm", id.ConfirmPasswordReset)
	mux.HandleFunc("GET /me", id.Me)
	mux.HandleFunc("POST /me/password", id.ChangePassword)
	mux.HandleFunc("GET /oidc/login", id.OIDCLogin)
	mux.HandleFunc("GET /oidc/callback", id.OIDCCallback)
	mux.HandleFunc("GET /me/mfa", id.GetMFA)
	mux.HandleFunc("POST /me/mfa", id.EnrollMFA)
	mux.HandleFunc("POST /me/mfa/confirm", id.ConfirmMFA)
	mux.HandleFunc("DELETE /me/mfa", id.DisableMFA)
	mux.HandleFunc("GET /me/accounts", id.MyAccounts)
	mux.HandleFunc("POST /parties", id.CreateParty)
	mux.HandleFunc("GET /parties", id.ListParties)
	mux.HandleFunc("POST /billing-accounts", id.CreateBillingAccount)
	mux.HandleFunc("GET /billing-accounts", id.ListBillingAccounts)
	mux.HandleFunc("PATCH /billing-accounts/{billing_account_id}", id.PatchBillingAccount)
	mux.HandleFunc("POST /accounts", id.CreateAccount)
	mux.HandleFunc("GET /accounts", id.ListAccounts)
	mux.HandleFunc("PATCH /accounts/{account_id}", id.PatchAccount)
	mux.HandleFunc("POST /accounts/{account_id}/access", id.GrantAccountAccess)
	mux.HandleFunc("GET /accounts/{account_id}/access", id.ListAccountAccess)
	mux.HandleFunc("DELETE /accounts/{account_id}/access/{user_id}", id.RevokeAccountAccess)
	mux.HandleFunc("POST /commission/rules", id.CreateCommissionRule)
	mux.HandleFunc("GET /commission/rules", id.ListCommissionRules)
	mux.HandleFunc("PATCH /commission/rules/{commission_rule_id}", id.PatchCommissionRule)
	mux.HandleFunc("POST /sip-subscribers", id.CreateSIPSubscriber)
	mux.HandleFunc("GET /sip-subscribers", id.ListSIPSubscribers)
	mux.HandleFunc("PATCH /sip-subscribers/{subscriber_id}", id.PatchSIPSubscriber)
	mux.HandleFunc("DELETE /sip-subscribers/{subscriber_id}", id.DeleteSIPSubscriber)
	mux.HandleFunc("POST /rica-verifications", id.CreateRICAVerification)
	mux.HandleFunc("GET /rica-verifications", id.ListRICAVerifications)
	mux.HandleFunc("GET /rica-verifications/{id}", id.GetRICAVerification)
	mux.HandleFunc("PATCH /rica-verifications/{id}", id.PatchRICAVerification)
	mux.HandleFunc("GET /rica-verifications/{id}/events", id.ListRICAVerificationEvents)
	mux.HandleFunc("POST /retention/run", id.RetentionRun)
	// TMF-aligned party/customer resources (Phase 3 slice one).
	mux.HandleFunc("POST /tmf-api/party/v5/individual", id.CreateTMFIndividual)
	mux.HandleFunc("GET /tmf-api/party/v5/individual", id.ListTMFIndividuals)
	mux.HandleFunc("GET /tmf-api/party/v5/individual/{id}", id.GetTMFIndividual)
	mux.HandleFunc("PATCH /tmf-api/party/v5/individual/{id}", id.PatchTMFIndividual)
	mux.HandleFunc("POST /tmf-api/party/v5/organization", id.CreateTMFOrganization)
	mux.HandleFunc("GET /tmf-api/party/v5/organization", id.ListTMFOrganizations)
	mux.HandleFunc("GET /tmf-api/party/v5/organization/{id}", id.GetTMFOrganization)
	mux.HandleFunc("PATCH /tmf-api/party/v5/organization/{id}", id.PatchTMFOrganization)
	mux.HandleFunc("POST /tmf-api/customer/v5/customer", id.CreateTMFCustomer)
	mux.HandleFunc("GET /tmf-api/customer/v5/customer", id.ListTMFCustomers)
	mux.HandleFunc("GET /tmf-api/customer/v5/customer/{id}", id.GetTMFCustomer)
	mux.HandleFunc("PATCH /tmf-api/customer/v5/customer/{id}", id.PatchTMFCustomer)
}
