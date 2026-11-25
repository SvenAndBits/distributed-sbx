package gcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	ExchangeGrantType = "urn:ietf:params:oauth:grant-type:token-exchange"
	AccessTokenType   = "urn:ietf:params:oauth:token-type:access_token"
)

// Exchange is an RFC 8693 credential endpoint for one exec invocation. Google
// ADC clients exchange an invocation-local capability for the already approved
// service-account token. No fictitious Google workload pool or service-account
// key is involved: the exchange is local, and Google still issues the final token.
type Exchange struct {
	Audience string
	Subject  string
	Account  string
	Source   func(context.Context) (Token, error)
	mu       sync.Mutex
	issued   map[[32]byte]time.Time
}

func (e *Exchange) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(struct {
			Error string `json:"error"`
		}{code})
	}
	if r.Method != http.MethodPost {
		// Defends the caller contract: credentials are exchanged, never read by a navigable GET.
		w.Header().Set("Allow", http.MethodPost)
		fail(http.StatusMethodNotAllowed, "invalid_request")
		return
	}
	const maxExchangeBody = 16 << 10
	r.Body = http.MaxBytesReader(w, r.Body, maxExchangeBody)
	if r.ParseForm() != nil || r.PostForm.Get("grant_type") != ExchangeGrantType ||
		r.PostForm.Get("subject_token_type") != AccessTokenType || r.PostForm.Get("requested_token_type") != AccessTokenType {
		// Defends the local credential-provider protocol from malformed or unrelated grants.
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	if e.Subject == "" || e.Audience == "" || r.PostForm.Get("audience") != e.Audience ||
		subtle.ConstantTimeCompare([]byte(r.PostForm.Get("subject_token")), []byte(e.Subject)) != 1 {
		// Defends the invocation: another local process cannot obtain tokens by guessing a URL.
		fail(http.StatusForbidden, "invalid_grant")
		return
	}
	token, err := e.Source(r.Context())
	remaining := int64(time.Until(token.ExpiresAt).Seconds())
	if err != nil || token.AccessToken == "" || remaining <= 0 {
		// Source errors can contain provider secrets; expose only an actionable stable code.
		fail(http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	e.mu.Lock()
	if e.issued == nil {
		e.issued = make(map[[32]byte]time.Time)
	}
	for key, expiry := range e.issued {
		if !expiry.After(time.Now()) {
			delete(e.issued, key)
		}
	}
	e.issued[sha256.Sum256([]byte(token.AccessToken))] = token.ExpiresAt
	e.mu.Unlock()
	_ = json.NewEncoder(w).Encode(struct {
		AccessToken     string `json:"access_token"`
		IssuedTokenType string `json:"issued_token_type"`
		TokenType       string `json:"token_type"`
		ExpiresIn       int64  `json:"expires_in"`
		Scope           string `json:"scope"`
	}{token.AccessToken, AccessTokenType, "Bearer", remaining, CloudScope})
}

// Introspect implements the RFC 7662 lookup gcloud uses to label external
// credentials. It recognizes only still-live tokens issued by this invocation.
func (e *Exchange) Introspect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		// Introspection is a POST contract, not a token-bearing query string.
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	const maxIntrospectionBody = 16 << 10
	r.Body = http.MaxBytesReader(w, r.Body, maxIntrospectionBody)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	expiry := e.issued[sha256.Sum256([]byte(r.PostForm.Get("token")))]
	e.mu.Unlock()
	if !expiry.After(time.Now()) {
		_ = json.NewEncoder(w).Encode(struct {
			Active bool `json:"active"`
		}{})
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		Active   bool   `json:"active"`
		Username string `json:"username"`
		Expires  int64  `json:"exp"`
		Scope    string `json:"scope"`
	}{true, e.Account, expiry.Unix(), CloudScope})
}

// ADCConfig points supported Google clients at the local exchange explicitly,
// ahead of ambient well-known ADC files, without changing the command's HOME.
func ADCConfig(endpoint, introspection, audience, subjectFile string) ([]byte, error) {
	body, err := json.Marshal(struct {
		Type             string `json:"type"`
		Audience         string `json:"audience"`
		SubjectTokenType string `json:"subject_token_type"`
		TokenURL         string `json:"token_url"`
		TokenInfoURL     string `json:"token_info_url"`
		CredentialSource struct {
			File string `json:"file"`
		} `json:"credential_source"`
	}{
		Type: "external_account", Audience: audience, SubjectTokenType: AccessTokenType, TokenURL: endpoint, TokenInfoURL: introspection,
		CredentialSource: struct {
			File string `json:"file"`
		}{File: subjectFile},
	})
	if err != nil {
		return nil, fmt.Errorf("encode explicit ADC configuration: %w", err)
	}
	return body, nil
}
