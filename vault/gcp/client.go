// Package gcp obtains short-lived service-account credentials using an operator's
// Google authorization. Source credentials belong to hubd, never the guest.
package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	CloudScope = "https://www.googleapis.com/auth/cloud-platform"
	// RuntimeLifetime is the approved lifetime of credentials handed to agents.
	RuntimeLifetime  = 15 * time.Minute
	maxResponseBytes = 1 << 20
)

// Token is a derived service-account credential. It is not an OAuth refresh grant.
type Token struct {
	AccessToken string    `json:"accessToken"`
	ExpiresAt   time.Time `json:"expireTime"`
}

// OAuthGrant stays inside the credential broker's protected storage.
type OAuthGrant struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

// Client uses a caller-owned HTTP client so request deadlines and transport
// policy are shared with the owning daemon. Endpoints are fixed Google APIs.
type Client struct {
	HTTP *http.Client
}

// Refresh renews the operator authorization. Google can omit refresh_token on
// renewal; that means keep the previous grant rather than discard its authority.
func (c Client) Refresh(ctx context.Context, clientID, clientSecret, refreshToken string) (OAuthGrant, error) {
	form := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {clientID},
		"client_secret": {clientSecret}, "refresh_token": {refreshToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthGrant{}, fmt.Errorf("construct Google refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var grant OAuthGrant
	body, err := c.do(req)
	if err != nil {
		return OAuthGrant{}, err
	}
	if err := json.Unmarshal(body, &grant); err != nil {
		return OAuthGrant{}, errors.New("google returned an invalid OAuth response")
	}
	// Defends the upstream response: an incomplete successful response is not a credential.
	if grant.AccessToken == "" || grant.ExpiresIn <= 0 || !strings.EqualFold(grant.TokenType, "Bearer") {
		return OAuthGrant{}, errors.New("google returned an incomplete OAuth grant")
	}
	if grant.RefreshToken == "" {
		// Google does not send a replacement refresh token on every successful refresh.
		grant.RefreshToken = refreshToken
	}
	return grant, nil
}

// Impersonate requests the identity already authorized by hubd. The caller must
// resolve the account from a pinned grant, not accept an arbitrary guest account.
func (c Client) Impersonate(ctx context.Context, operatorToken, account string, lifetime time.Duration) (Token, error) {
	// Defends the caller contract: only complete account identities and supported durations reach Google.
	if !strings.HasSuffix(account, ".gserviceaccount.com") || strings.ContainsAny(account, "/?#\r\n \t") ||
		!strings.Contains(account, "@") || lifetime < time.Second || lifetime > time.Hour {
		return Token{}, errors.New("invalid Google service account or token lifetime")
	}
	body, err := json.Marshal(struct {
		Scope    []string `json:"scope"`
		Lifetime string   `json:"lifetime"`
	}{[]string{CloudScope}, fmt.Sprintf("%ds", int64(lifetime/time.Second))})
	if err != nil {
		return Token{}, fmt.Errorf("encode impersonation request: %w", err)
	}
	endpoint := "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + url.PathEscape(account) + ":generateAccessToken"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return Token{}, fmt.Errorf("construct impersonation request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+operatorToken)
	req.Header.Set("Content-Type", "application/json")
	var token Token
	response, err := c.do(req)
	if err != nil {
		return Token{}, err
	}
	if err := json.Unmarshal(response, &token); err != nil {
		return Token{}, errors.New("google returned an invalid impersonation response")
	}
	// Defends the upstream response: never deliver an empty or already expired credential.
	if token.AccessToken == "" || !token.ExpiresAt.After(time.Now()) {
		return Token{}, errors.New("google returned an empty or expired service-account token")
	}
	return token, nil
}

// APIError contains only status and stable provider codes. Upstream bodies can
// echo submitted credentials, so they must not become operator errors or logs.
type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Google credential request failed: HTTP %d (%s)", e.Status, e.Code)
}

func (c Client) do(req *http.Request) ([]byte, error) {
	response, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach Google credential API: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		// Defends the upstream boundary: do not include untrusted error text or echoed secrets.
		code := "provider_error"
		switch response.StatusCode {
		case http.StatusUnauthorized:
			code = "authorization_required"
		case http.StatusForbidden:
			code = "permission_denied"
		case http.StatusBadRequest:
			var failure struct {
				Error string `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(response.Body, maxResponseBytes)).Decode(&failure) == nil && failure.Error == "invalid_grant" {
				code = "authorization_required"
			}
		}
		return nil, &APIError{Status: response.StatusCode, Code: code}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Google credential response: %w", err)
	}
	// Defends the upstream boundary from an unbounded credential response.
	if len(body) > maxResponseBytes {
		return nil, errors.New("google credential response exceeds its size limit")
	}
	return body, nil
}
