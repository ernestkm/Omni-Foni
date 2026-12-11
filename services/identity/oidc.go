package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// oidcConfig is the optional SSO login. An empty issuer disables it.
type oidcConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string // must be registered with the IdP
	ConsoleURL   string // where the browser returns with the session
}

func oidcConfigFromEnv(getenv func(string) string) (oidcConfig, bool, error) {
	cfg := oidcConfig{
		Issuer:       strings.TrimRight(strings.TrimSpace(getenv("IDENTITY_OIDC_ISSUER")), "/"),
		ClientID:     strings.TrimSpace(getenv("IDENTITY_OIDC_CLIENT_ID")),
		ClientSecret: getenv("IDENTITY_OIDC_CLIENT_SECRET"),
		RedirectURL:  strings.TrimSpace(getenv("IDENTITY_OIDC_REDIRECT_URL")),
		ConsoleURL:   strings.TrimRight(strings.TrimSpace(getenv("IDENTITY_OIDC_CONSOLE_URL")), "/"),
	}
	if cfg.Issuer == "" {
		return cfg, false, nil
	}
	if cfg.ClientID == "" || cfg.RedirectURL == "" || cfg.ConsoleURL == "" {
		return cfg, false, errors.New("IDENTITY_OIDC_ISSUER requires CLIENT_ID, REDIRECT_URL and CONSOLE_URL")
	}
	return cfg, true, nil
}

// oidcDiscovery caches the provider metadata for an hour.
type oidcDiscovery struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	Issuer                string `json:"issuer"`
}

type oidcProvider struct {
	cfg    oidcConfig
	client *http.Client

	mu       sync.Mutex
	cached   oidcDiscovery
	cachedAt time.Time
	cacheTTL time.Duration
	jwks     []rsa.PublicKey
	jwksAt   time.Time
	jwksTTL  time.Duration
}

func newOIDCProvider(cfg oidcConfig) *oidcProvider {
	return &oidcProvider{cfg: cfg, client: &http.Client{Timeout: 5 * time.Second},
		cacheTTL: time.Hour, jwksTTL: time.Hour}
}

func (p *oidcProvider) discovery(ctx context.Context) (oidcDiscovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.discoveryLocked(ctx)
}

type jwksDocument struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (p *oidcProvider) publicKeys(ctx context.Context) ([]rsa.PublicKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.jwksAt.IsZero() && time.Since(p.jwksAt) < p.jwksTTL {
		return p.jwks, nil
	}
	d, err := p.discoveryLocked(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.JWKSURI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks answered %d", resp.StatusCode)
	}
	var doc jwksDocument
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, err
	}
	var keys []rsa.PublicKey
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		e, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		exponent := 0
		for _, b := range e {
			exponent = exponent<<8 | int(b)
		}
		if exponent == 0 {
			continue
		}
		keys = append(keys, rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent})
	}
	if len(keys) == 0 {
		return nil, errors.New("jwks has no usable RSA signing key")
	}
	p.jwks, p.jwksAt = keys, time.Now()
	return keys, nil
}

// discoveryLocked is discovery without taking the lock (publicKeys holds it).
func (p *oidcProvider) discoveryLocked(ctx context.Context) (oidcDiscovery, error) {
	if !p.cachedAt.IsZero() && time.Since(p.cachedAt) < p.cacheTTL {
		return p.cached, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.Issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return oidcDiscovery{}, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return oidcDiscovery{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return oidcDiscovery{}, fmt.Errorf("discovery answered %d", resp.StatusCode)
	}
	var d oidcDiscovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return oidcDiscovery{}, err
	}
	p.cached, p.cachedAt = d, time.Now()
	return d, nil
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func b64urlDecode(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// verifyIDToken checks an RS256 id_token's signature against the provider keys
// and its iss/aud/exp/nonce claims. It returns the claims.
func (p *oidcProvider) verifyIDToken(ctx context.Context, raw, nonce string) (map[string]any, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("id_token is not a JWS")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	headerBytes, err := b64urlDecode(parts[0])
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, err
	}
	if header.Alg != "RS256" {
		return nil, fmt.Errorf("unsupported id_token alg %q", header.Alg)
	}
	sig, err := b64urlDecode(parts[2])
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	keys, err := p.publicKeys(ctx)
	if err != nil {
		return nil, err
	}
	verified := false
	for i := range keys {
		if err := rsa.VerifyPKCS1v15(&keys[i], crypto.SHA256, digest[:], sig); err == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, errors.New("id_token signature invalid")
	}
	claimsBytes, err := b64urlDecode(parts[1])
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		return nil, err
	}
	if iss, _ := claims["iss"].(string); strings.TrimRight(iss, "/") != p.cfg.Issuer {
		return nil, fmt.Errorf("id_token issuer %v does not match", claims["iss"])
	}
	if !audienceMatches(claims["aud"], p.cfg.ClientID) {
		return nil, errors.New("id_token audience does not include the client")
	}
	if exp, ok := claims["exp"].(float64); !ok || time.Now().Unix() >= int64(exp) {
		return nil, errors.New("id_token expired")
	}
	if nonce != "" {
		if got, _ := claims["nonce"].(string); got != nonce {
			return nil, errors.New("id_token nonce mismatch")
		}
	}
	return claims, nil
}

func audienceMatches(aud any, clientID string) bool {
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}

// oidcLoginState is the short-lived cookie carried through the redirect.
type oidcLoginState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
}

const oidcStateCookie = "oidc_login"

func randomURL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return b64url(b), nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64url(sum[:])
}

// OIDCLogin is GET /oidc/login: it starts the authorization-code flow with PKCE
// and a nonce kept in a short-lived cookie.
func (s *IdentityServer) OIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.oidc.discovery(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc discovery", "err", err)
		http.Error(w, "sso unavailable", http.StatusServiceUnavailable)
		return
	}
	state, err1 := randomURL(24)
	nonce, err2 := randomURL(24)
	verifier, err3 := randomURL(32)
	if err1 != nil || err2 != nil || err3 != nil {
		s.err500(r.Context(), w, errors.Join(err1, err2, err3))
		return
	}
	payload, _ := json.Marshal(oidcLoginState{State: state, Nonce: nonce, Verifier: verifier})
	http.SetCookie(w, &http.Cookie{
		Name: oidcStateCookie, Value: b64url(payload), Path: "/oidc",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600, Secure: r.TLS != nil,
	})
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {s.oidc.cfg.ClientID},
		"redirect_uri":          {s.oidc.cfg.RedirectURL},
		"scope":                 {"openid email profile"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {pkceChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, d.AuthorizationEndpoint+"?"+q.Encode(), http.StatusFound)
}

// OIDCCallback is GET /oidc/callback: it verifies state, exchanges the code and
// signs in the existing user matched by the verified email claim. It never
// creates users.
func (s *IdentityServer) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	cookie, err := r.Cookie(oidcStateCookie)
	if err != nil {
		http.Error(w, "login state missing", http.StatusBadRequest)
		return
	}
	raw, err := b64urlDecode(cookie.Value)
	if err != nil {
		http.Error(w, "login state invalid", http.StatusBadRequest)
		return
	}
	var saved oidcLoginState
	if err := json.Unmarshal(raw, &saved); err != nil {
		http.Error(w, "login state invalid", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oidcStateCookie, Value: "", Path: "/oidc", MaxAge: -1})
	if r.URL.Query().Get("state") != saved.State {
		http.Error(w, "login state mismatch", http.StatusBadRequest)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		http.Error(w, "sso failed: "+e, http.StatusUnauthorized)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "code missing", http.StatusBadRequest)
		return
	}
	d, err := s.oidc.discovery(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {s.oidc.cfg.RedirectURL},
		"client_id":     {s.oidc.cfg.ClientID},
		"code_verifier": {saved.Verifier},
	}
	if s.oidc.cfg.ClientSecret != "" {
		form.Set("client_secret", s.oidc.cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, d.TokenEndpoint,
		strings.NewReader(form.Encode()))
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.oidc.client.Do(req)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "token exchange failed", http.StatusUnauthorized)
		return
	}
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokens); err != nil || tokens.IDToken == "" {
		http.Error(w, "token exchange failed", http.StatusUnauthorized)
		return
	}
	claims, err := s.oidc.verifyIDToken(r.Context(), tokens.IDToken, saved.Nonce)
	if err != nil {
		slog.WarnContext(r.Context(), "oidc id_token rejected", "err", err)
		http.Error(w, "invalid id_token", http.StatusUnauthorized)
		return
	}
	if verified, ok := claims["email_verified"].(bool); ok && !verified {
		http.Error(w, "email is not verified by the identity provider", http.StatusUnauthorized)
		return
	}
	email, _ := claims["email"].(string)
	if email == "" {
		http.Error(w, "id_token has no email", http.StatusUnauthorized)
		return
	}
	var userID string
	if err := s.pool.QueryRow(r.Context(), `SELECT user_id::text FROM users WHERE email = $1`, email).Scan(&userID); err != nil {
		http.Error(w, "no local account for this email", http.StatusUnauthorized)
		return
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
	http.Redirect(w, r, s.oidc.cfg.ConsoleURL+"/#sso="+url.QueryEscape(token), http.StatusFound)
}
