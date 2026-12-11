package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// IdentitySenderResolver reads a tenant's notification sender profile from the
// identity service over its internal, token-guarded route. A missing profile
// is not an error: the caller falls back to the service default sender.
type IdentitySenderResolver struct {
	base   string
	token  string
	client *http.Client
}

func NewIdentitySenderResolver(base, token string) *IdentitySenderResolver {
	return &IdentitySenderResolver{
		base:   strings.TrimRight(base, "/"),
		token:  token,
		client: &http.Client{Timeout: 3 * time.Second},
	}
}

func (s *IdentitySenderResolver) ResolveSender(ctx context.Context, tenantID string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		s.base+"/internal/sender-profile?tenant_id="+url.QueryEscape(tenantID), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("X-Internal-Token", s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", &SenderProfileError{Status: resp.StatusCode}
	}
	var profile struct {
		FromAddress string `json:"from_address"`
		ReplyTo     string `json:"reply_to"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&profile); err != nil {
		return "", "", err
	}
	return profile.FromAddress, profile.ReplyTo, nil
}

type SenderProfileError struct{ Status int }

func (e *SenderProfileError) Error() string {
	return "identity sender profile: status " + http.StatusText(e.Status)
}
