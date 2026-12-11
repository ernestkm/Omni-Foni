package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"omnifoni/dbmigrate"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies pending migrations. Idempotent, safe to run at boot.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return dbmigrate.Run(ctx, pool, migrationsFS, "migrations")
}

// IdentityServer serves the admin/portal REST surface (stdlib net/http; HTTPS
// terminates at the mesh edge per plan section 3.3).
type IdentityServer struct {
	pool             *pgxpool.Pool
	maxTenantDepth   int
	closureGraceDays int
	oidc             *oidcProvider
	resetMailer      *resetMailer
	resetTTL         time.Duration
	consoleURL       string
	internalToken    string
}

func NewIdentityServer(pool *pgxpool.Pool) *IdentityServer {
	return &IdentityServer{pool: pool, maxTenantDepth: 3, closureGraceDays: defaultClosureGraceDays, resetTTL: defaultResetTTL}
}

const sessionTTL = 24 * time.Hour

// Bootstrap creates the first tenant and an admin user, but only while the
// users table is empty (409 afterwards). Dev conveniences: production portals
// provision the first admin through an operator flow instead.
func (s *IdentityServer) Bootstrap(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantName string `json:"tenant_name"`
		Email      string `json:"email"`
		Password   string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TenantName == "" ||
		req.Email == "" || len(req.Password) < 8 {
		http.Error(w, "tenant_name, email, password(>=8) required", http.StatusBadRequest)
		return
	}
	var n int64
	if err := s.pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if n > 0 {
		http.Error(w, "already bootstrapped", http.StatusConflict)
		return
	}
	// ponytail: two statements, not one tx; bootstrap race window is benign
	var tenantID string
	if err := s.pool.QueryRow(r.Context(),
		`INSERT INTO tenants (name) VALUES ($1) RETURNING tenant_id::text`,
		req.TenantName).Scan(&tenantID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	userID, token, err := s.createUser(r.Context(), tenantID, req.Email, req.Password, "admin")
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"tenant_id": tenantID, "user_id": userID, "session_token": token})
}

func (s *IdentityServer) CreateUser(w http.ResponseWriter, r *http.Request) {
	_, role, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		TenantID string `json:"tenant_id"`
		Email    string `json:"email"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TenantID == "" ||
		req.Email == "" || len(req.Password) < 8 || (req.Role != "admin" && req.Role != "reseller" && req.Role != "user") {
		http.Error(w, "tenant_id, email, password(>=8), role(admin|reseller|user)", http.StatusBadRequest)
		return
	}
	userID, token, err := s.createUser(r.Context(), req.TenantID, req.Email, req.Password, req.Role)
	if err != nil {
		if errors.Is(err, errDupEmail) || errors.Is(err, errNoTenant) {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"user_id": userID, "session_token": token})
}

func (s *IdentityServer) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var userID, hash string
	err := s.pool.QueryRow(r.Context(),
		`SELECT user_id::text, password_hash FROM users WHERE email = $1`,
		req.Email).Scan(&userID, &hash)
	if errors.Is(err, errNotFound) || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		// Same response for unknown email and bad password.
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	// Second factor: a confirmed TOTP secret turns the password into the
	// first step only. The header lets the console prompt for the code.
	secret, mfa, err := s.confirmedMFASecret(r.Context(), userID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if mfa {
		w.Header().Set("X-MFA-Required", "1")
		if req.TOTPCode == "" {
			http.Error(w, "mfa required", http.StatusUnauthorized)
			return
		}
		if !verifyTOTP(secret, req.TOTPCode, time.Now()) {
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
	}
	token, err := newToken()
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := s.pool.Exec(r.Context(),
		`INSERT INTO sessions (token, user_id, expires_at) VALUES ($1, $2, $3)`,
		token, userID, time.Now().Add(sessionTTL)); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"user_id": userID, "session_token": token})
}

func (s *IdentityServer) Me(w http.ResponseWriter, r *http.Request) {
	userID, role, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var email, tenantID string
	if err := s.pool.QueryRow(r.Context(),
		`SELECT email, role, tenant_id::text FROM users WHERE user_id = $1`,
		userID).Scan(&email, &role, &tenantID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"user_id": userID, "email": email, "role": role, "tenant_id": tenantID})
}

// authenticate resolves the bearer token to (user_id, role, nil) or an error.
func (s *IdentityServer) authenticate(r *http.Request) (string, string, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return "", "", errNotFound
	}
	var userID, role string
	err := s.pool.QueryRow(r.Context(),
		`SELECT u.user_id::text, u.role FROM sessions s
		 JOIN users u ON u.user_id = s.user_id
		 WHERE s.token = $1 AND s.expires_at > now()`,
		strings.TrimPrefix(h, "Bearer ")).Scan(&userID, &role)
	return userID, role, err
}

// CreateTenant registers a new tenant; admins only. A parent makes the tenant
// part of the reseller hierarchy; root depth is zero and the configured cap is
// inclusive.
func (s *IdentityServer) CreateTenant(w http.ResponseWriter, r *http.Request) {
	if _, role, err := s.authenticate(r); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	} else if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		Name           string `json:"name"`
		ParentTenantID string `json:"parent_tenant_id"`
		TenantClass    string `json:"tenant_class"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	if req.TenantClass == "" {
		req.TenantClass = "mvno"
	}
	if !tenantClasses[req.TenantClass] {
		http.Error(w, "tenant_class must be mvna|mvne|mvno", http.StatusBadRequest)
		return
	}
	depth := 0
	var parent any
	if req.ParentTenantID != "" {
		if !validUUID(req.ParentTenantID) {
			http.Error(w, "invalid parent_tenant_id", http.StatusBadRequest)
			return
		}
		parentDepth, found, err := s.tenantDepth(r.Context(), req.ParentTenantID)
		if err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		if !found {
			http.Error(w, "parent tenant not found", http.StatusBadRequest)
			return
		}
		depth = parentDepth + 1
		if depth > s.maxTenantDepth {
			http.Error(w, "tenant hierarchy depth exceeded", http.StatusBadRequest)
			return
		}
		parent = req.ParentTenantID
	}
	var tenantID string
	if err := s.pool.QueryRow(r.Context(),
		`INSERT INTO tenants (name, parent_tenant_id, tenant_class) VALUES ($1, $2::uuid, $3)
		 RETURNING tenant_id::text`,
		req.Name, parent, req.TenantClass).Scan(&tenantID); err != nil {
		if isUniqueViolation(err) {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	var parentID *string
	if req.ParentTenantID != "" {
		parentID = &req.ParentTenantID
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"tenant_id": tenantID, "parent_tenant_id": parentID,
		"tenant_class": req.TenantClass, "depth": depth})
}

type accountJSON struct {
	AccountID        string  `json:"account_id"`
	TenantID         string  `json:"tenant_id"`
	BillingAccountID *string `json:"billing_account_id"`
	PartyID          *string `json:"party_id"`
}

// CreateAccount registers a charging account under a tenant. Admins may
// register into any tenant; resellers only into their own (zero cross-tenant
// access); plain users are forbidden entirely. The billing-account link is
// optional so existing provisioning flows keep working.
func (s *IdentityServer) CreateAccount(w http.ResponseWriter, r *http.Request) {
	userID, role, tenantID, err := s.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if role == "user" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		AccountID        string `json:"account_id"`
		TenantID         string `json:"tenant_id"`
		BillingAccountID string `json:"billing_account_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" || req.TenantID == "" {
		http.Error(w, "account_id and tenant_id required", http.StatusBadRequest)
		return
	}
	if role != "admin" && req.TenantID != tenantID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if req.BillingAccountID != "" {
		ok, err := s.billingAccountInTenant(r.Context(), req.BillingAccountID, req.TenantID)
		if err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		if !ok {
			http.Error(w, "billing account not found in tenant", http.StatusBadRequest)
			return
		}
	}
	var billingAccount any
	if req.BillingAccountID != "" {
		billingAccount = req.BillingAccountID
	}
	if _, err := s.pool.Exec(r.Context(),
		`INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id)
		 VALUES ($1, $2::uuid, $3, $4::uuid)`,
		req.AccountID, req.TenantID, userID, billingAccount); err != nil {
		if isUniqueViolation(err) {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		s.err500(r.Context(), w, err)
		return
	}
	a, err := s.accountByID(r.Context(), req.AccountID)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

// ListAccounts returns caller-visible accounts. Admins may list any tenant,
// resellers their own tenant, and plain users only accounts with an explicit
// account_access grant.
func (s *IdentityServer) ListAccounts(w http.ResponseWriter, r *http.Request) {
	userID, role, tenantID, err := s.authenticateWithTenant(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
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
	grantedUser := ""
	if role == "user" {
		grantedUser = userID
	}
	accounts, err := s.listAccounts(r.Context(), scope, grantedUser)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, accounts)
}

type tenantJSON struct {
	TenantID       string    `json:"tenant_id"`
	Name           string    `json:"name"`
	ParentTenantID *string   `json:"parent_tenant_id"`
	TenantClass    string    `json:"tenant_class"`
	Depth          int       `json:"depth"`
	CreatedAt      time.Time `json:"created_at"`
}

// ListTenants returns the tenant registry for admin-facing consoles. The
// identity service owns the registry, so this is the only way an admin can
// discover the tenant IDs that reports and accounts are scoped to.
func (s *IdentityServer) ListTenants(w http.ResponseWriter, r *http.Request) {
	if _, role, err := s.authenticate(r); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	} else if role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	rows, err := s.pool.Query(r.Context(),
		`WITH RECURSIVE ancestry(tenant_id, parent_tenant_id, depth) AS (
		     SELECT tenant_id, parent_tenant_id, 0 FROM tenants
		     UNION ALL
		     SELECT a.tenant_id, t.parent_tenant_id, a.depth + 1
		     FROM ancestry a JOIN tenants t ON t.tenant_id = a.parent_tenant_id
		 )
		 SELECT t.tenant_id::text, t.name, t.parent_tenant_id::text, t.tenant_class,
		        COALESCE(MAX(a.depth), 0), t.created_at
		 FROM tenants t LEFT JOIN ancestry a ON a.tenant_id = t.tenant_id
		 GROUP BY t.tenant_id, t.name, t.parent_tenant_id, t.tenant_class, t.created_at
		 ORDER BY t.name, t.tenant_id`)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []tenantJSON{}
	for rows.Next() {
		var t tenantJSON
		if err := rows.Scan(&t.TenantID, &t.Name, &t.ParentTenantID, &t.TenantClass, &t.Depth, &t.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type userJSON struct {
	UserID    string    `json:"user_id"`
	TenantID  string    `json:"tenant_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// ListUsers returns the tenant's users. Admins see every tenant (optionally
// filtered by tenant_id); resellers see only their own tenant; plain users are
// forbidden. Password hashes are never selected into the response.
func (s *IdentityServer) ListUsers(w http.ResponseWriter, r *http.Request) {
	_, role, tenantID, err := s.authenticateWithTenant(r)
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
	const cols = `SELECT user_id::text, tenant_id::text, email, role, created_at FROM users`
	query, args := cols+` ORDER BY email, user_id`, []any{}
	if scope != "" {
		query, args = cols+` WHERE tenant_id = $1::uuid ORDER BY email, user_id`, []any{scope}
	}
	rows, err := s.pool.Query(r.Context(), query, args...)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer rows.Close()
	out := []userJSON{}
	for rows.Next() {
		var u userJSON
		if err := rows.Scan(&u.UserID, &u.TenantID, &u.Email, &u.Role, &u.CreatedAt); err != nil {
			s.err500(r.Context(), w, err)
			return
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// authenticateWithTenant resolves the bearer token to (user_id, role, tenant_id).
func (s *IdentityServer) authenticateWithTenant(r *http.Request) (string, string, string, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return "", "", "", errNotFound
	}
	var userID, role, tenantID string
	err := s.pool.QueryRow(r.Context(),
		`SELECT u.user_id::text, u.role, u.tenant_id::text FROM sessions s
		 JOIN users u ON u.user_id = s.user_id
		 WHERE s.token = $1 AND s.expires_at > now()`,
		strings.TrimPrefix(h, "Bearer ")).Scan(&userID, &role, &tenantID)
	return userID, role, tenantID, err
}

// isUniqueViolation reports postgres unique_violation via pgconn.PgError.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

var errDupEmail = errors.New("duplicate email")
var errNoTenant = errors.New("no tenant")
var errNotFound = errors.New("not found")

// createUser hashes, inserts, and opens a session; duplicate emails and
// missing tenants are surfaced as typed errors.
func (s *IdentityServer) createUser(ctx context.Context, tenantID, email, password, role string) (string, string, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists); err != nil {
		return "", "", err
	}
	if exists {
		return "", "", errDupEmail
	}
	var tenantOK bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM tenants WHERE tenant_id = $1::uuid)`, tenantID).Scan(&tenantOK); err != nil {
		return "", "", err
	}
	if !tenantOK {
		return "", "", errNoTenant
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", "", err
	}
	var userID string
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO users (tenant_id, email, password_hash, role)
		 VALUES ($1::uuid, $2, $3, $4) RETURNING user_id::text`,
		tenantID, email, string(hash), role).Scan(&userID); err != nil {
		return "", "", err
	}
	token, err := newToken()
	if err != nil {
		return "", "", err
	}
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO sessions (token, user_id, expires_at) VALUES ($1, $2, $3)`,
		token, userID, time.Now().Add(sessionTTL)); err != nil {
		return "", "", err
	}
	return userID, token, nil
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *IdentityServer) err500(ctx context.Context, w http.ResponseWriter, err error) {
	slog.ErrorContext(ctx, "identity", "err", err)
	http.Error(w, "internal", http.StatusInternalServerError)
}
