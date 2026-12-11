package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	defaultResetTTL      = 30 * time.Minute
	defaultResetFrom     = "no-reply@omnifoni.local"
	defaultResetTimeout  = 10 * time.Second
	resetTokenBytes      = 32
	identityResetSubject = "Reset your Omni-Foní password"
)

// resetMailer sends the one-time reset link. Empty credentials skip AUTH; a
// relay that advertises STARTTLS is always upgraded before any credentials.
type resetMailer struct {
	addr     string
	from     string
	timeout  time.Duration
	username string
	password string
}

func newResetMailer(getenv func(string) string) (*resetMailer, error) {
	addr := strings.TrimSpace(getenv("IDENTITY_SMTP_ADDR"))
	if addr == "" {
		return nil, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("IDENTITY_SMTP_ADDR must be host:port, got %q", addr)
	}
	return &resetMailer{
		addr:     addr,
		from:     strings.TrimSpace(defaultString(getenv("IDENTITY_SMTP_FROM"), defaultResetFrom)),
		timeout:  defaultResetTimeout,
		username: getenv("IDENTITY_SMTP_USERNAME"),
		password: getenv("IDENTITY_SMTP_PASSWORD"),
	}, nil
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func parseResetTTL(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("IDENTITY_RESET_TTL"))
	if raw == "" {
		return defaultResetTTL, nil
	}
	ttl, err := time.ParseDuration(raw)
	if err != nil || ttl <= 0 {
		return 0, fmt.Errorf("IDENTITY_RESET_TTL must be a positive duration, got %q", raw)
	}
	return ttl, nil
}

// configureReset wires the optional password-reset flow. An empty SMTP address
// leaves the routes registered but disabled (404), like SSO.
func (s *IdentityServer) configureReset(mailer *resetMailer, ttl time.Duration, consoleURL string) {
	s.resetMailer = mailer
	s.resetTTL = ttl
	s.consoleURL = strings.TrimRight(defaultString(consoleURL, "http://localhost:5173"), "/")
}

func newResetToken() (string, string, error) {
	raw := make([]byte, resetTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

func hashResetToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (m *resetMailer) send(ctx context.Context, to, link string, expires time.Time) error {
	if m == nil {
		return errors.New("reset mailer disabled")
	}
	host, _, err := net.SplitHostPort(m.addr)
	if err != nil {
		return err
	}
	d := net.Dialer{Timeout: m.timeout}
	conn, err := d.DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if m.timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(m.timeout))
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if m.username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.username, m.password, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	body := fmt.Sprintf(`A password reset was requested for your Omni-Foní account.

Open this link to choose a new password:
%s

The link expires at %s. If you did not request a reset, ignore this email;
your password stays unchanged.
`, link, expires.UTC().Format(time.RFC3339))
	if _, err := w.Write(smtpMessage(m.from, to, identityResetSubject, body)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func smtpMessage(from, to, subject, body string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", to)
	fmt.Fprintf(&b, "Subject: %s\r\n", subject)
	fmt.Fprint(&b, "MIME-Version: 1.0\r\n")
	fmt.Fprint(&b, "Content-Type: text/plain; charset=UTF-8\r\n")
	fmt.Fprint(&b, "\r\n")
	fmt.Fprintf(&b, "%s\r\n", body)
	return b.Bytes()
}

// RequestPasswordReset is POST /password-reset. It always answers 202 so an
// unknown address cannot be distinguished from a known one; only a known user
// gets mail. A new request invalidates that user's unused earlier links.
func (s *IdentityServer) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	if s.resetMailer == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Email) == "" {
		http.Error(w, "email required", http.StatusBadRequest)
		return
	}
	var userID string
	err := s.pool.QueryRow(r.Context(),
		`SELECT user_id::text FROM users WHERE lower(email) = lower($1)`,
		strings.TrimSpace(req.Email)).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	token, hash, err := newResetToken()
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	expires := time.Now().Add(s.resetTTL)
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(),
		`DELETE FROM password_reset_tokens WHERE user_id = $1 AND used_at IS NULL`, userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`INSERT INTO password_reset_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		hash, userID, expires); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	link := s.consoleURL + "/#reset=" + token
	if err := s.resetMailer.send(r.Context(), strings.TrimSpace(req.Email), link, expires); err != nil {
		// The token stays valid; the operator can retry or use the admin reset.
		slog.ErrorContext(r.Context(), "password reset mail failed", "err", err)
	}
	w.WriteHeader(http.StatusAccepted)
}

// ConfirmPasswordReset is POST /password-reset/confirm. The token row is
// consumed atomically (used_at is set only once), the password is replaced and
// every session of the user is revoked.
func (s *IdentityServer) ConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	if s.resetMailer == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" || !validPassword(req.NewPassword) {
		http.Error(w, "token and new_password(8..72) required", http.StatusBadRequest)
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	tx, err := s.pool.Begin(r.Context())
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	defer tx.Rollback(r.Context())
	var userID string
	err = tx.QueryRow(r.Context(),
		`UPDATE password_reset_tokens SET used_at = now()
		 WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
		 RETURNING user_id::text`, hashResetToken(req.Token)).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "invalid or expired token", http.StatusBadRequest)
		return
	}
	if err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE users SET password_hash = $1 WHERE user_id = $2`, string(newHash), userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.err500(r.Context(), w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
