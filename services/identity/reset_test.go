package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type resetMailbox struct {
	mu       sync.Mutex
	messages []string
}

func (m *resetMailbox) all() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.messages...)
}

// startResetSMTP serves a minimal plaintext SMTP session and records DATA.
func startResetSMTP(t *testing.T) (string, *resetMailbox) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	box := &resetMailbox{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				_, _ = fmt.Fprint(conn, "220 fake ESMTP\r\n")
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					cmd, _, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
					switch strings.ToUpper(cmd) {
					case "EHLO", "HELO":
						_, _ = fmt.Fprint(conn, "250-fake\r\n250 OK\r\n")
					case "MAIL", "RCPT":
						_, _ = fmt.Fprint(conn, "250 ok\r\n")
					case "DATA":
						_, _ = fmt.Fprint(conn, "354 end with .\r\n")
						var data strings.Builder
						for {
							l, err := br.ReadString('\n')
							if err != nil {
								return
							}
							if l == ".\r\n" {
								break
							}
							data.WriteString(l)
						}
						box.mu.Lock()
						box.messages = append(box.messages, data.String())
						box.mu.Unlock()
						_, _ = fmt.Fprint(conn, "250 queued\r\n")
					case "QUIT":
						_, _ = fmt.Fprint(conn, "221 bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(conn, "250 ok\r\n")
					}
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), box
}

func newResetServer(t *testing.T, smtpAddr string) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE sessions, users, tenants, accounts CASCADE`); err != nil {
		t.Fatal(err)
	}
	id := NewIdentityServer(pool)
	if smtpAddr != "" {
		id.configureReset(&resetMailer{addr: smtpAddr, from: "no-reply@example.test",
			timeout: 2 * time.Second}, 30*time.Minute, "https://console.example.test")
	} else {
		id.configureReset(nil, 30*time.Minute, "https://console.example.test")
	}
	mux := http.NewServeMux()
	registerIdentityRoutes(mux, id)
	return mux
}

var resetLinkPattern = regexp.MustCompile(`#reset=([A-Za-z0-9_-]+)`)

func resetTokenFromMail(t *testing.T, body string) string {
	t.Helper()
	match := resetLinkPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("no reset link in mail: %q", body)
	}
	return match[1]
}

func TestPasswordResetDisabled(t *testing.T) {
	h := newResetServer(t, "")
	if rec := call(t, h, "POST", "/password-reset", "", map[string]string{"email": "a@example.test"}); rec.Code != http.StatusNotFound {
		t.Fatalf("request = %d, want 404", rec.Code)
	}
	if rec := call(t, h, "POST", "/password-reset/confirm", "", map[string]string{"token": "x", "new_password": "password1"}); rec.Code != http.StatusNotFound {
		t.Fatalf("confirm = %d, want 404", rec.Code)
	}
}

func TestPasswordResetFlow(t *testing.T) {
	addr, box := startResetSMTP(t)
	h := newResetServer(t, addr)

	rec := call(t, h, "POST", "/bootstrap", "",
		map[string]string{"tenant_name": "Reset Co", "email": "admin@example.test", "password": "initial-pass"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bootstrap = %d: %s", rec.Code, rec.Body.String())
	}
	var boot struct {
		SessionToken string `json:"session_token"`
	}
	decode(t, rec, &boot)

	// Unknown address: same 202, no mail, no token row.
	rec = call(t, h, "POST", "/password-reset", "", map[string]string{"email": "nobody@example.test"})
	if rec.Code != http.StatusAccepted || len(box.all()) != 0 {
		t.Fatalf("unknown request = %d, messages %d", rec.Code, len(box.all()))
	}

	// Known address gets one link on the console.
	rec = call(t, h, "POST", "/password-reset", "", map[string]string{"email": "Admin@Example.test"})
	if rec.Code != http.StatusAccepted || len(box.all()) != 1 {
		t.Fatalf("request = %d, messages %d", rec.Code, len(box.all()))
	}
	first := resetTokenFromMail(t, box.all()[0])
	if !strings.Contains(box.all()[0], "https://console.example.test/#reset="+first) {
		t.Fatalf("mail missing console link: %q", box.all()[0])
	}

	// A second request invalidates the first link.
	call(t, h, "POST", "/password-reset", "", map[string]string{"email": "admin@example.test"})
	if len(box.all()) != 2 {
		t.Fatalf("messages = %d, want 2", len(box.all()))
	}
	second := resetTokenFromMail(t, box.all()[1])
	if second == first {
		t.Fatal("second token equals the first")
	}
	if rec := call(t, h, "POST", "/password-reset/confirm", "",
		map[string]string{"token": first, "new_password": "new-password"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("old token = %d, want 400", rec.Code)
	}

	// Too-short password is rejected without consuming the token.
	if rec := call(t, h, "POST", "/password-reset/confirm", "",
		map[string]string{"token": second, "new_password": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("short password = %d, want 400", rec.Code)
	}
	if rec := call(t, h, "POST", "/password-reset/confirm", "",
		map[string]string{"token": second, "new_password": "new-password"}); rec.Code != http.StatusNoContent {
		t.Fatalf("confirm = %d: %s", rec.Code, rec.Body.String())
	}

	// Old credentials fail, new ones work, and the pre-reset session is gone.
	if rec := call(t, h, "POST", "/sessions", "",
		map[string]string{"email": "admin@example.test", "password": "initial-pass"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password = %d, want 401", rec.Code)
	}
	if rec := call(t, h, "GET", "/me", boot.SessionToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session = %d, want 401", rec.Code)
	}
	rec = call(t, h, "POST", "/sessions", "",
		map[string]string{"email": "admin@example.test", "password": "new-password"})
	if rec.Code != http.StatusOK {
		t.Fatalf("new password = %d: %s", rec.Code, rec.Body.String())
	}

	// Replay is rejected.
	if rec := call(t, h, "POST", "/password-reset/confirm", "",
		map[string]string{"token": second, "new_password": "third-password"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("replay = %d, want 400", rec.Code)
	}
}

func TestPasswordResetExpiredToken(t *testing.T) {
	addr, _ := startResetSMTP(t)
	h := newResetServer(t, addr)
	call(t, h, "POST", "/bootstrap", "",
		map[string]string{"tenant_name": "Expired Co", "email": "admin@example.test", "password": "initial-pass"})

	var userID string
	if err := pool.QueryRow(context.Background(),
		`SELECT user_id::text FROM users WHERE email = 'admin@example.test'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	token := "expired-token"
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO password_reset_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, now() - interval '1 minute')`,
		hashResetToken(token), userID); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, h, "POST", "/password-reset/confirm", "",
		map[string]string{"token": token, "new_password": "new-password"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expired token = %d, want 400", rec.Code)
	}
}

func TestResetOptions(t *testing.T) {
	if _, err := parseResetTTL(func(string) string { return "bogus" }); err == nil {
		t.Fatal("invalid ttl accepted")
	}
	if _, err := parseResetTTL(func(string) string { return "-1m" }); err == nil {
		t.Fatal("negative ttl accepted")
	}
	ttl, err := parseResetTTL(func(string) string { return "" })
	if err != nil || ttl != defaultResetTTL {
		t.Fatalf("default ttl = %v, %v", ttl, err)
	}
	if m, err := newResetMailer(func(string) string { return "" }); err != nil || m != nil {
		t.Fatalf("empty smtp = %v, %v", m, err)
	}
	if _, err := newResetMailer(func(key string) string {
		if key == "IDENTITY_SMTP_ADDR" {
			return "not-a-host-port"
		}
		return ""
	}); err == nil {
		t.Fatal("malformed smtp address accepted")
	}
}
