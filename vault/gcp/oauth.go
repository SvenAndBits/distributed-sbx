package gcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// AuthorizationURL starts a confidential-client authorization-code flow. hubd
// keeps the verifier and client secret; only this URL is handed to the operator.
func AuthorizationURL(clientID, redirectURI, state, verifier string) string {
	challenge := sha256.Sum256([]byte(verifier))
	return "https://accounts.google.com/o/oauth2/v2/auth?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {redirectURI}, "response_type": {"code"},
		"scope":       {"openid email https://www.googleapis.com/auth/iam"},
		"access_type": {"offline"}, "prompt": {"consent"}, "state": {state},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}.Encode()
}

// ExchangeCode completes the operator's authorization. The broker decides whether
// an omitted refresh token can be retained from a verified same-human connection.
func (c Client) ExchangeCode(ctx context.Context, clientID, clientSecret, redirectURI, code, verifier string) (OAuthGrant, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "client_secret": {clientSecret},
		"redirect_uri": {redirectURI}, "code": {code}, "code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthGrant{}, fmt.Errorf("construct Google code exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := c.do(req)
	if err != nil {
		return OAuthGrant{}, err
	}
	var grant OAuthGrant
	if json.Unmarshal(body, &grant) != nil || grant.AccessToken == "" || grant.ExpiresIn <= 0 || !strings.EqualFold(grant.TokenType, "Bearer") {
		// Defends the upstream contract: malformed replies cannot identify an operator.
		return OAuthGrant{}, errors.New("google did not return a complete authorization response")
	}
	return grant, nil
}

// Identity is read from Google's authenticated userinfo endpoint, not an
// unverified ID-token payload or a name supplied by the browser.
type Identity struct {
	Subject       string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
}

func (c Client) Identity(ctx context.Context, accessToken string) (Identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://openidconnect.googleapis.com/v1/userinfo", nil)
	if err != nil {
		return Identity{}, fmt.Errorf("construct Google identity request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	body, err := c.do(req)
	if err != nil {
		return Identity{}, err
	}
	var identity Identity
	if json.Unmarshal(body, &identity) != nil || identity.Subject == "" || identity.Email == "" || !identity.EmailVerified {
		// Defends caller identity: only Google's verified human identity can name the connection.
		return Identity{}, errors.New("google did not return a verified operator identity")
	}
	return identity, nil
}
