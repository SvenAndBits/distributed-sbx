package api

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

	"github.com/SvenAndBits/distributed-sbx/hubd/auth"
)

const realDHIRegistry = "https://dhi.io"

// Docker Hub is one registry with three names: `docker.io` is what an image
// reference and the stored credential say, `registry-1.docker.io` is where
// the registry API actually answers — the bare host serves a website and
// answers the /v2/ ping with a redirect to it — and `auth.docker.io` is its
// token service, a realm on a third host. A docker.io credential is validated
// against that real topology, pinned here by name rather than discovered from
// a redirect the validation deliberately refuses to follow.
const (
	dockerHubHost      = "docker.io"
	dockerHubAPIHost   = "registry-1.docker.io"
	dockerHubRealmHost = "auth.docker.io"
)

// dhiHost is the one registry whose validation resolves the retired
// per-harness template manifests rather than pinging. The combined default
// image retired what this path proves; it is deleted with the private-base
// work the ledger's SBX-24.2 row records, and until then a dhi.io credential
// is still validated the way it was stored.
func (a *API) dhiHost() string {
	base := a.DHIRegistry
	if base == "" {
		base = realDHIRegistry
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return "dhi.io"
	}
	return parsed.Host
}

// registryOrigin is where a host's registry API lives: an override for tests,
// otherwise https on the host itself.
func (a *API) registryOrigin(host string) string {
	if origin, ok := a.RegistryOrigins[host]; ok {
		return origin
	}
	if host == a.dhiHost() && a.DHIRegistry != "" {
		return a.DHIRegistry
	}
	if host == dockerHubHost {
		return a.registryOrigin(dockerHubAPIHost)
	}
	return "https://" + host
}

// validateRegistryCredential proves the pair authenticates against exactly
// this host before Settings stores it. The DHI host resolves the default
// image manifests; every other host answers an authenticated /v2/ ping
// through the ordinary token challenge. Neither downloads a layer.
func (a *API) validateRegistryCredential(ctx context.Context, host, username, token string) error {
	if host == a.dhiHost() {
		return a.validateDHIRegistryCredential(ctx, username, token)
	}

	ctx, cancel := context.WithTimeout(ctx, dhiValidationTimeout)
	defer cancel()

	origin, err := url.Parse(a.registryOrigin(host))
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return errors.New("the registry origin is invalid")
	}

	ping := origin.JoinPath("v2").String() + "/"
	response, err := a.registryRequest(ctx, ping, username, token, "")
	if err != nil {
		return fmt.Errorf("ping the %s registry: %w", host, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK {
		// Basic auth was enough — or the registry needs none, which still
		// proves the host answers the registry API.
		return nil
	}
	if response.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("ping the %s registry: registry returned HTTP %d", host, response.StatusCode)
	}

	realm, service, scope, err := registryPingChallenge(response.Header.Get("WWW-Authenticate"))
	if err != nil {
		return fmt.Errorf("ping the %s registry: %w", host, err)
	}
	if !a.realmAllowed(host, origin, realm) {
		// The credential authenticates against exactly this host; a challenge
		// pointing anywhere else is a place it must never be sent.
		return fmt.Errorf("ping the %s registry: registry auth realm changed origin", host)
	}
	query := realm.Query()
	if service != "" {
		query.Set("service", service)
	}
	if scope != "" {
		query.Set("scope", scope)
	}
	realm.RawQuery = query.Encode()

	authResponse, err := a.registryRequest(ctx, realm.String(), username, token, "")
	if err != nil {
		return fmt.Errorf("authorize against the %s registry: %w", host, err)
	}
	defer func() { _ = authResponse.Body.Close() }()
	if authResponse.StatusCode == http.StatusUnauthorized || authResponse.StatusCode == http.StatusForbidden {
		return errRegistryUnauthorized
	}
	if authResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("authorize against the %s registry: registry returned HTTP %d", host, authResponse.StatusCode)
	}

	encoded, err := io.ReadAll(io.LimitReader(authResponse.Body, dhiTokenResponseMaxBytes+1))
	if err != nil || len(encoded) > dhiTokenResponseMaxBytes {
		return fmt.Errorf("authorize against the %s registry: invalid registry response", host)
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(encoded, &answer); err != nil {
		return fmt.Errorf("authorize against the %s registry: invalid registry response", host)
	}
	bearer := answer.Token
	if bearer == "" {
		bearer = answer.AccessToken
	}
	if bearer == "" {
		return fmt.Errorf("authorize against the %s registry: registry returned no bearer token", host)
	}

	// The issued bearer has to actually open the door it was issued for —
	// authorization alone proves the account, this proves the registry.
	verified, err := a.registryRequest(ctx, ping, "", "", bearer)
	if err != nil {
		return fmt.Errorf("verify the %s registry ping: %w", host, err)
	}
	defer func() { _ = verified.Body.Close() }()
	if verified.StatusCode == http.StatusUnauthorized || verified.StatusCode == http.StatusForbidden {
		return errRegistryUnauthorized
	}
	if verified.StatusCode != http.StatusOK {
		return fmt.Errorf("verify the %s registry ping: registry returned HTTP %d", host, verified.StatusCode)
	}

	return nil
}

// realmAllowed says whether a ping's bearer challenge may be answered with
// the credential: the registry's own origin always, and for docker.io also
// its pinned token-service host — never anywhere a challenge merely points.
func (a *API) realmAllowed(host string, origin, realm *url.URL) bool {
	if realm.Scheme == origin.Scheme && realm.Host == origin.Host {
		return true
	}
	if host != dockerHubHost {
		return false
	}
	expected, err := url.Parse(a.registryOrigin(dockerHubRealmHost))
	if err != nil {
		return false
	}
	return realm.Scheme == expected.Scheme && realm.Host == expected.Host
}

// registryPingChallenge is registryChallenge without the scope requirement: a
// /v2/ ping's challenge legitimately names none.
func registryPingChallenge(header string) (*url.URL, string, string, error) {
	kind, attributes, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(kind, "Bearer") {
		return nil, "", "", errors.New("registry returned no bearer challenge")
	}
	values := make(map[string]string)
	for attribute := range strings.SplitSeq(attributes, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(attribute), "=")
		if ok {
			values[strings.ToLower(key)] = strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	realm, err := url.Parse(values["realm"])
	if err != nil || realm.Scheme == "" || realm.Host == "" {
		return nil, "", "", errors.New("registry returned an invalid bearer challenge")
	}
	return realm, values["service"], values["scope"], nil
}

const dhiValidationTimeout = 30 * time.Second

const dhiTokenResponseMaxBytes = 64 << 10

var errRegistryUnauthorized = errors.New("the registry did not accept the credential")

// validateDHIRegistryCredential resolves the manifests but never downloads
// their layers. Both tags have to work before Settings stores the candidate.
func (a *API) validateDHIRegistryCredential(ctx context.Context, username, token string) error {
	ctx, cancel := context.WithTimeout(ctx, dhiValidationTimeout)
	defer cancel()

	base := a.DHIRegistry
	if base == "" {
		base = realDHIRegistry
	}
	registry, err := url.Parse(base)
	if err != nil || registry.Scheme == "" || registry.Host == "" {
		return errors.New("the DHI registry origin is invalid")
	}

	for _, tag := range []string{"claude-code", "opencode"} {
		if err := a.validateDHIManifest(ctx, registry, username, token, tag); err != nil {
			return err
		}
	}

	return nil
}

func (a *API) validateDHIManifest(
	ctx context.Context, registry *url.URL, username, password, tag string,
) error {
	manifest := registry.JoinPath("v2", "sbx-templates", "manifests", tag)
	response, err := a.registryRequest(ctx, manifest.String(), "", "", "")
	if err != nil {
		return fmt.Errorf("resolve the %s DHI manifest: %w", tag, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusOK {
		return fmt.Errorf("resolve the %s DHI manifest: registry did not require authentication", tag)
	}
	if response.StatusCode != http.StatusUnauthorized {
		return registryStatusError("resolve", tag, response.StatusCode)
	}

	realm, service, scope, err := registryChallenge(response.Header.Get("WWW-Authenticate"))
	if err != nil {
		return fmt.Errorf("resolve the %s DHI manifest: %w", tag, err)
	}
	if realm.Scheme != registry.Scheme || realm.Host != registry.Host {
		return fmt.Errorf("resolve the %s DHI manifest: registry auth realm changed origin", tag)
	}
	query := realm.Query()
	query.Set("service", service)
	query.Set("scope", scope)
	realm.RawQuery = query.Encode()

	authResponse, err := a.registryRequest(ctx, realm.String(), username, password, "")
	if err != nil {
		return fmt.Errorf("authorize the %s DHI manifest: %w", tag, err)
	}
	defer func() { _ = authResponse.Body.Close() }()
	if authResponse.StatusCode == http.StatusUnauthorized || authResponse.StatusCode == http.StatusForbidden {
		return errRegistryUnauthorized
	}
	if authResponse.StatusCode != http.StatusOK {
		return registryStatusError("authorize", tag, authResponse.StatusCode)
	}

	encoded, err := io.ReadAll(io.LimitReader(authResponse.Body, dhiTokenResponseMaxBytes+1))
	if err != nil || len(encoded) > dhiTokenResponseMaxBytes {
		return fmt.Errorf("authorize the %s DHI manifest: invalid registry response", tag)
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(encoded, &answer); err != nil {
		return fmt.Errorf("authorize the %s DHI manifest: invalid registry response", tag)
	}
	bearer := answer.Token
	if bearer == "" {
		bearer = answer.AccessToken
	}
	if bearer == "" {
		return fmt.Errorf("authorize the %s DHI manifest: registry returned no bearer token", tag)
	}

	verified, err := a.registryRequest(ctx, manifest.String(), "", "", bearer)
	if err != nil {
		return fmt.Errorf("verify the %s DHI manifest: %w", tag, err)
	}
	defer func() { _ = verified.Body.Close() }()
	if verified.StatusCode == http.StatusUnauthorized || verified.StatusCode == http.StatusForbidden {
		return errRegistryUnauthorized
	}
	if verified.StatusCode != http.StatusOK {
		return registryStatusError("verify", tag, verified.StatusCode)
	}

	return nil
}

func (a *API) registryRequest(
	ctx context.Context, endpoint, username, password, bearer string,
) (*http.Response, error) {
	return a.registryCall(ctx, http.MethodGet, endpoint, username, password, bearer)
}

// registryCall is registryRequest with the method named, for the manifest HEAD
// the image listing resolves a tag's digest with.
func (a *API) registryCall(
	ctx context.Context, method, endpoint, username, password, bearer string,
) (*http.Response, error) {
	// Request errors can include the endpoint. Authorization endpoints come from
	// the registry challenge, which the validation contract keeps out of logs.
	request, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, errors.New("build registry request")
	}
	request.Header.Set("Accept", strings.Join([]string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, ", "))
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	} else if username != "" || password != "" {
		request.SetBasicAuth(username, password)
	}

	client := *a.upstream()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	response, err := client.Do(request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("send registry request: %w", ctxErr)
		}

		return nil, errors.New("send registry request")
	}

	return response, nil
}

func registryChallenge(header string) (*url.URL, string, string, error) {
	kind, attributes, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(kind, "Bearer") {
		return nil, "", "", errors.New("registry returned no bearer challenge")
	}

	values := make(map[string]string)
	for attribute := range strings.SplitSeq(attributes, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(attribute), "=")
		if ok {
			values[strings.ToLower(key)] = strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	realm, err := url.Parse(values["realm"])
	if err != nil || realm.Scheme == "" || realm.Host == "" || values["service"] == "" || values["scope"] == "" {
		return nil, "", "", errors.New("registry returned an invalid bearer challenge")
	}

	return realm, values["service"], values["scope"], nil
}

func registryStatusError(step, tag string, status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return errRegistryUnauthorized
	}
	return fmt.Errorf("%s the %s DHI manifest: registry returned HTTP %d", step, tag, status)
}

func (a *API) writeRegistryValidationError(w http.ResponseWriter, r *http.Request, host string, err error) {
	if errors.Is(err, errRegistryUnauthorized) {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: host + " did not accept that username and personal access token"})

		return
	}
	a.log().Error("could not validate a registry credential",
		"host", host, "method", r.Method, "path", r.URL.Path, "error", err)
	auth.WriteJSON(w, http.StatusBadGateway,
		auth.Problem{Error: "could not validate the credential against " + host})
}
