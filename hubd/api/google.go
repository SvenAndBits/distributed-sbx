package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

const googleLoginLifetime = 5 * time.Minute

// googlePendingLimit bounds memory retained by authenticated callers across the
// hub. Full capacity rejects new attempts instead of evicting an existing login.
const googlePendingLimit = 32

var errGoogleDisconnected = errors.New("google is not connected; reconnect in Settings")

type pendingGoogle struct {
	verifier    string
	redirectURI string
	owner       [32]byte
	credentials store.GoogleCredentials
	expires     time.Time
}

type cachedGoogleAccess struct {
	token    string
	expires  time.Time
	revision int64
}

type GoogleAuthorization struct {
	URL       string `json:"url"`
	State     string `json:"state"`
	ExpiresAt string `json:"expiresAt"`
}

func (a *API) googleClient() gcp.Client {
	client := a.GoogleHTTP
	if client == nil {
		client = a.upstream()
	}
	return gcp.Client{HTTP: client}
}

func (a *API) showGoogle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	status, err := a.Store.GoogleStatus(r.Context())
	if err != nil {
		a.fail(w, r, "could not read Google status", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, status)
}

type configureGoogleRequest struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
}

// configureGoogle replaces the operator's OAuth client. This intentionally
// disconnects the old Google authorization; no source secret is returned.
func (a *API) configureGoogle(w http.ResponseWriter, r *http.Request) {
	var asked configureGoogleRequest
	if !read(w, r, &asked) {
		return
	}
	if strings.TrimSpace(asked.ClientID) == "" || strings.TrimSpace(asked.ClientSecret) == "" {
		// Defends caller input before an invalid request could abandon a valid login attempt.
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Google client ID and secret are required"})
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	status, err := a.Store.ConfigureGoogle(r.Context(), strings.TrimSpace(asked.ClientID), strings.TrimSpace(asked.ClientSecret))
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	a.googlePending = nil
	a.googleAccess = cachedGoogleAccess{}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

func (a *API) disconnectGoogle(w http.ResponseWriter, r *http.Request) {
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	status, err := a.Store.DisconnectGoogle(r.Context())
	if err != nil {
		a.fail(w, r, "could not disconnect Google", err)
		return
	}
	a.googlePending = nil
	a.googleAccess = cachedGoogleAccess{}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

type startGoogleRequest struct {
	RedirectURI string `json:"redirectUri"`
}

// startGoogle hands the client a public authorization URL, never the PKCE
// verifier. The browser or desktop loopback bridge returns the code through
// completeGoogle using the original operator's authenticated hub connection.
// Starts never replace another live attempt, regardless of request arrival order.
func (a *API) startGoogle(w http.ResponseWriter, r *http.Request) {
	var asked startGoogleRequest
	if !read(w, r, &asked) {
		return
	}
	if !googleRedirect(asked.RedirectURI) {
		// Defends the callback contract: no credential-bearing URLs, fragments or executable schemes.
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Google callback must be HTTPS or HTTP on loopback, with no userinfo or fragment"})
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	credentials, err := a.Store.GoogleCredentials(r.Context())
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if !credentials.Configured {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "Configure the Google OAuth client first"})
		return
	}
	for state, pending := range a.googlePending {
		// Defends the source version and lifetime: obsolete attempts cannot reserve capacity.
		if pending.credentials.Revision != credentials.Revision || !pending.expires.After(a.now()) {
			delete(a.googlePending, state)
		}
	}
	if len(a.googlePending) >= googlePendingLimit {
		// Defends hub memory from authenticated callers without abandoning anyone else's attempt.
		auth.WriteJSON(w, http.StatusTooManyRequests, auth.Problem{Error: "Too many pending Google logins; complete one or wait for expiry"})
		return
	}
	state, err := googleNonce()
	if err != nil {
		a.fail(w, r, "could not start Google authorization", err)
		return
	}
	verifier, err := googleNonce()
	if err != nil {
		a.fail(w, r, "could not start Google authorization", err)
		return
	}
	pending := &pendingGoogle{
		verifier: verifier, redirectURI: asked.RedirectURI,
		owner: sha256.Sum256([]byte(auth.Presented(r))), credentials: credentials, expires: a.now().Add(googleLoginLifetime),
	}
	// API's zero value is usable by callers; allocate attempt storage on first start.
	if a.googlePending == nil {
		a.googlePending = make(map[string]*pendingGoogle)
	}
	a.googlePending[state] = pending
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, GoogleAuthorization{URL: gcp.AuthorizationURL(credentials.ClientID, asked.RedirectURI, state, verifier), State: state, ExpiresAt: store.Stamp(pending.expires)})
}

func googleRedirect(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	address, err := netip.ParseAddr(parsed.Hostname())
	return parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || err == nil && address.IsLoopback())
}

func googleNonce() (string, error) {
	const nonceBytes = 32
	raw := make([]byte, nonceBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("create Google authorization nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

type completeGoogleRequest struct {
	State string `json:"state"`
	Code  string `json:"code"`
}

// completeGoogle is operator-authenticated rather than a public callback. This
// preserves the owner cookie jar across a system-browser login in the desktop app.
// It consumes only the named attempt before network I/O. The durable source
// revision arbitrates concurrent completions and configuration changes.
func (a *API) completeGoogle(w http.ResponseWriter, r *http.Request) {
	var asked completeGoogleRequest
	if !read(w, r, &asked) {
		return
	}
	a.googleMu.Lock()
	pending := a.googlePending[asked.State]
	owner := sha256.Sum256([]byte(auth.Presented(r)))
	if pending == nil || !pending.expires.After(a.now()) || pending.owner != owner || asked.Code == "" {
		// Defends the caller/attempt: expired, replayed and cross-session flows cannot complete.
		a.googleMu.Unlock()
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "Start Google authorization again"})
		return
	}
	delete(a.googlePending, asked.State)
	a.googleMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), upstreamTimeout)
	defer cancel()
	client := a.googleClient()
	grant, err := client.ExchangeCode(ctx, pending.credentials.ClientID, pending.credentials.ClientSecret, pending.redirectURI, asked.Code, pending.verifier)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	identity, err := client.Identity(ctx, grant.AccessToken)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if pending.credentials.Subject != "" && pending.credentials.Subject != identity.Subject {
		// Defends the existing operator identity: reconnect cannot silently replace it with another human.
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "Disconnect Google before connecting a different account"})
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	if !pending.expires.After(a.now()) {
		// Defends the attempt lifetime after network I/O; source changes are fenced by the store revision.
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "Google authorization changed; start again"})
		return
	}
	if grant.RefreshToken == "" {
		// Defends offline authority: only the latest, same-human stored grant
		// can be retained, and it must still refresh successfully.
		current, err := a.Store.GoogleCredentials(ctx)
		if err != nil {
			a.googleFailure(w, r, err)
			return
		}
		if current.Revision != pending.credentials.Revision || current.Subject != identity.Subject || current.RefreshToken == "" {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "Google did not return offline authorization; authorize again"})
			return
		}
		grant, err = a.refreshGoogle(ctx, current)
		if err != nil {
			a.googleFailure(w, r, err)
			return
		}
	}
	status, err := a.Store.AuthorizeGoogle(ctx, pending.credentials.Revision, identity.Subject, identity.Email, grant.RefreshToken)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	// A committed authorization changes the one Google source. Other completions
	// already in flight lose the durable revision comparison; unconsumed attempts go now.
	clear(a.googlePending)
	a.googleAccess = cachedGoogleAccess{token: grant.AccessToken, expires: a.now().Add(time.Duration(grant.ExpiresIn) * time.Second), revision: status.Revision}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

// googleAccessToken runs under googleMu, serializing refresh with disconnect and
// client replacement. The cache is invalidated by the durable connection revision.
func (a *API) googleAccessToken(ctx context.Context) (string, error) {
	credentials, err := a.Store.GoogleCredentials(ctx)
	if err != nil {
		return "", fmt.Errorf("read Google source credentials: %w", err)
	}
	if !credentials.Connected {
		return "", errGoogleDisconnected
	}
	const refreshMargin = time.Minute
	if a.googleAccess.revision == credentials.Revision && a.googleAccess.expires.After(a.now().Add(refreshMargin)) {
		return a.googleAccess.token, nil
	}
	grant, err := a.refreshGoogle(ctx, credentials)
	if err != nil {
		return "", err
	}
	a.googleAccess = cachedGoogleAccess{token: grant.AccessToken, expires: a.now().Add(time.Duration(grant.ExpiresIn) * time.Second), revision: credentials.Revision}
	return grant.AccessToken, nil
}

// refreshGoogle runs under googleMu for both normal renewal and verified
// same-human retention during a code exchange that omitted a replacement grant.
func (a *API) refreshGoogle(ctx context.Context, credentials store.GoogleCredentials) (gcp.OAuthGrant, error) {
	grant, err := a.googleClient().Refresh(ctx, credentials.ClientID, credentials.ClientSecret, credentials.RefreshToken)
	if err != nil {
		var failure *gcp.APIError
		if errors.As(err, &failure) && failure.Code == "authorization_required" {
			a.googleAccess = cachedGoogleAccess{}
			if recordErr := a.Store.RequireGoogleReauthentication(ctx, credentials.Revision); recordErr != nil {
				return gcp.OAuthGrant{}, fmt.Errorf("record invalid Google grant: %w", recordErr)
			}
		}
		return gcp.OAuthGrant{}, fmt.Errorf("refresh Google authorization: %w", err)
	}
	if err := a.Store.RefreshGoogle(ctx, credentials.Revision, grant.RefreshToken); err != nil {
		return gcp.OAuthGrant{}, fmt.Errorf("keep Google refresh: %w", err)
	}
	return grant, nil
}

type checkGoogleRequest struct {
	ServiceAccount string `json:"serviceAccount"`
}

// checkGoogle proves source refresh and, if named, one service-account
// impersonation. It returns only what was checked, never the resulting token.
func (a *API) checkGoogle(w http.ResponseWriter, r *http.Request) {
	var asked checkGoogleRequest
	if !read(w, r, &asked) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), upstreamTimeout)
	defer cancel()
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	a.googleAccess = cachedGoogleAccess{}
	status, err := a.Store.GoogleStatus(ctx)
	if err != nil {
		a.fail(w, r, "could not read Google check scope", err)
		return
	}
	stage := "refresh"
	record := func(failure error) bool {
		if err := a.Store.RecordGoogleCheck(ctx, status.Revision, asked.ServiceAccount, stage, googleCheckCode(failure)); err != nil {
			a.fail(w, r, "could not keep Google credential check", err)
			return false
		}
		if failure != nil {
			a.googleFailure(w, r, failure)
			return false
		}
		return true
	}
	access, err := a.googleAccessToken(ctx)
	if err != nil {
		record(err)
		return
	}
	var expires string
	if asked.ServiceAccount != "" {
		stage = "impersonation"
		token, err := a.googleClient().Impersonate(ctx, access, asked.ServiceAccount, gcp.RuntimeLifetime)
		if err != nil {
			record(err)
			return
		}
		expires = store.Stamp(token.ExpiresAt)
	}
	if !record(nil) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, struct {
		CheckedAt      string `json:"checkedAt"`
		ServiceAccount string `json:"serviceAccount"`
		ExpiresAt      string `json:"expiresAt,omitempty"`
	}{store.Stamp(a.now()), asked.ServiceAccount, expires})
}

func googleCheckCode(err error) string {
	var provider *gcp.APIError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &provider):
		return provider.Code
	case errors.Is(err, errGoogleDisconnected):
		return "authorization_required"
	case errors.Is(err, store.ErrSecretsUnavailable):
		return "secrets_unavailable"
	case errors.Is(err, store.ErrGoogleChanged):
		return "connection_changed"
	default:
		return "check_failed"
	}
}

func (a *API) googleFailure(w http.ResponseWriter, r *http.Request, err error) {
	var provider *gcp.APIError
	switch {
	case errors.Is(err, store.ErrGoogleClient):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: store.ErrGoogleClient.Error()})
	case errors.Is(err, errGoogleDisconnected):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: errGoogleDisconnected.Error()})
	case errors.Is(err, store.ErrSecretsUnavailable):
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: store.ErrSecretsUnavailable.Error()})
	case errors.Is(err, store.ErrGoogleChanged):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: store.ErrGoogleChanged.Error()})
	case errors.As(err, &provider):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: provider.Error()})
	default:
		a.fail(w, r, "Google authorization could not be completed", err)
	}
}
