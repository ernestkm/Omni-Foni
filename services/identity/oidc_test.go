package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOIDCConfig(t *testing.T) {
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	if _, on, err := oidcConfigFromEnv(get); on || err != nil {
		t.Fatalf("unset = on %v, err %v; want disabled", on, err)
	}
	env["IDENTITY_OIDC_ISSUER"] = "https://idp.example/"
	if _, on, err := oidcConfigFromEnv(get); on || err == nil {
		t.Fatalf("issuer alone = on %v, err %v; want an error", on, err)
	}
	env["IDENTITY_OIDC_CLIENT_ID"] = "console"
	env["IDENTITY_OIDC_REDIRECT_URL"] = "https://app.example/oidc/callback"
	env["IDENTITY_OIDC_CONSOLE_URL"] = "https://console.example/"
	cfg, on, err := oidcConfigFromEnv(get)
	if !on || err != nil || cfg.Issuer != "https://idp.example" || cfg.ConsoleURL != "https://console.example" {
		t.Fatalf("parsed = %+v, on %v, err %v", cfg, on, err)
	}
}

// fakeIDP is a minimal OpenID provider: discovery, JWKS, authorize and token.
type fakeIDP struct {
	server    *httptest.Server
	key       *rsa.PrivateKey
	email     string
	nonce     string
	challenge string
	code      string
}

func newFakeIDP(t *testing.T, email string) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &fakeIDP{key: key, email: email, code: "test-code"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                 idp.server.URL,
			"authorization_endpoint": idp.server.URL + "/authorize",
			"token_endpoint":         idp.server.URL + "/token",
			"jwks_uri":               idp.server.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		e := big.NewInt(int64(key.PublicKey.E)).Bytes()
		writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(e),
		}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != "console" || q.Get("redirect_uri") == "" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		idp.nonce = q.Get("nonce")
		idp.challenge = q.Get("code_challenge")
		target := q.Get("redirect_uri") + "?code=" + idp.code + "&state=" + url.QueryEscape(q.Get("state"))
		http.Redirect(w, r, target, http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != idp.code || r.Form.Get("grant_type") != "authorization_code" {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		if pkceChallenge(r.Form.Get("code_verifier")) != idp.challenge {
			http.Error(w, "bad verifier", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": "at", "token_type": "Bearer",
			"id_token": idp.signIDToken(t),
		})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (idp *fakeIDP) signIDToken(t *testing.T) string {
	t.Helper()
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test"}
	claims := map[string]any{
		"iss": idp.server.URL, "aud": "console", "sub": "subject-1",
		"email": idp.email, "email_verified": true,
		"exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix(),
		"nonce": idp.nonce,
	}
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signing := enc(header) + "." + enc(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, idp.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// newOIDCServer builds a handler whose identity server has SSO enabled.
func newOIDCServer(t *testing.T, cfg oidcConfig) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE sessions, users, tenants, accounts CASCADE`); err != nil {
		t.Fatal(err)
	}
	id := NewIdentityServer(pool)
	id.oidc = newOIDCProvider(cfg)
	mux := http.NewServeMux()
	registerIdentityRoutes(mux, id)
	return mux
}

// TestOIDCLoginFlow drives the full redirect dance against the fake IdP and
// proves the session the callback issues is real.
func TestOIDCLoginFlow(t *testing.T) {
	idp := newFakeIDP(t, "root@oidc.example")
	h := newOIDCServer(t, oidcConfig{
		Issuer: idp.server.URL, ClientID: "console",
		RedirectURL: "http://app.test/oidc/callback", ConsoleURL: "https://console.example",
	})
	// The local account must exist; SSO never creates users.
	if rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "oidc", "email": "root@oidc.example", "password": "hunter2hunter2"}); rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	// Bootstrap created a session; the SSO callback must add another one.

	rec := call(t, h, "GET", "/oidc/login", "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("login = %d: %s", rec.Code, rec.Body)
	}
	stateCookie := cookieNamed(t, rec, oidcStateCookie)
	if stateCookie == nil {
		t.Fatal("login set no state cookie")
	}
	authorize, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if authorize.Path != "/authorize" {
		t.Fatalf("authorize path = %s", authorize.Path)
	}
	// The IdP redirects back to the registered redirect URL with code+state.
	callback := idpRedirect(t, authorize.String())

	req, _ := http.NewRequest("GET", callback, nil)
	req.AddCookie(stateCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback = %d: %s", rec.Code, rec.Body)
	}
	location := rec.Header().Get("Location")
	prefix := "https://console.example/#sso="
	if !strings.HasPrefix(location, prefix) {
		t.Fatalf("callback redirect = %q, want %s...", location, prefix)
	}
	token, err := url.QueryUnescape(strings.TrimPrefix(location, prefix))
	if err != nil {
		t.Fatal(err)
	}
	rec = call(t, h, "GET", "/me", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("me with SSO token = %d: %s", rec.Code, rec.Body)
	}
	var me struct {
		Email string `json:"email"`
	}
	decode(t, rec, &me)
	if me.Email != "root@oidc.example" {
		t.Fatalf("me = %+v", me)
	}
}

// TestOIDCCallbackRejectsUnknownEmail: a valid id_token for an email with no
// local account is a 401, never a new user.
func TestOIDCCallbackRejectsUnknownEmail(t *testing.T) {
	idp := newFakeIDP(t, "stranger@oidc.example")
	h := newOIDCServer(t, oidcConfig{
		Issuer: idp.server.URL, ClientID: "console",
		RedirectURL: "http://app.test/oidc/callback", ConsoleURL: "https://console.example",
	})
	if rec := call(t, h, "POST", "/bootstrap", "", map[string]any{
		"tenant_name": "oidc", "email": "root@oidc.example", "password": "hunter2hunter2"}); rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap %d: %s", rec.Code, rec.Body)
	}
	rec := call(t, h, "GET", "/oidc/login", "", nil)
	stateCookie := cookieNamed(t, rec, oidcStateCookie)
	authorize, _ := url.Parse(rec.Header().Get("Location"))
	callback := idpRedirect(t, authorize.String())
	req, _ := http.NewRequest("GET", callback, nil)
	req.AddCookie(stateCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown email callback = %d, want 401", rec.Code)
	}
}

// idpRedirect asks the IdP's authorize endpoint without following its
// redirect to the (unreachable in tests) registered redirect URL.
func idpRedirect(t *testing.T, authorize string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(authorize)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	location := resp.Header.Get("Location")
	if location == "" {
		t.Fatalf("IdP did not redirect back (%d)", resp.StatusCode)
	}
	return location
}

func cookieNamed(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}
