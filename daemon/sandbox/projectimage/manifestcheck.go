package projectimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// manifestCheckDeadline bounds the whole ask, token dance included. A
// registry that cannot answer in this is a registry the preparation should
// fail on rather than sit behind.
const manifestCheckDeadline = 30 * time.Second

// RegistryHasManifest asks ref's registry whether it serves the manifest —
// the pull-first decision, made on the host before a VM exists and before a
// build is committed to. true is "pull it", false is the registry's own
// not-found, and an error is everything else: an auth failure or an
// unreachable registry must fail the preparation, never quietly become a
// build.
//
// It speaks the OCI distribution API: HEAD /v2/<name>/manifests/<reference>,
// answering a Bearer challenge through the challenge's own token endpoint
// with the operator's exact-host credential (or anonymously without one),
// and a Basic challenge with the credential directly.
func RegistryHasManifest(ctx context.Context, ref string, auth *dockerbuild.Auth) (bool, error) {
	host, name, reference := splitReference(ref)
	ctx, cancel := context.WithTimeout(ctx, manifestCheckDeadline)
	defer cancel()

	// The check dials on a transport of its own — the default's settings,
	// proxy included, but not its connection pool. The process-wide pool is
	// one anything in the process can empty out from under an in-flight
	// request (httptest's Server.Close calls CloseIdleConnections on it), and
	// a connection torn out mid-request reads here as a registry that could
	// not be reached. Three asks at most, so the pool dies with the call.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	manifest := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", scheme(host), apiHost(host), name, reference)
	status, header, err := headManifest(ctx, client, manifest, "")
	if err != nil {
		return false, err
	}
	if status == http.StatusUnauthorized {
		authorization, err := answerChallenge(ctx, client, header.Get("Www-Authenticate"), name, auth)
		if err != nil {
			return false, err
		}
		status, _, err = headManifest(ctx, client, manifest, authorization)
		if err != nil {
			return false, err
		}
	}
	switch status {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, fmt.Errorf("the registry refused the credential (HTTP %d)", status)
	default:
		return false, fmt.Errorf("the registry answered HTTP %d", status)
	}
}

// headManifest is one HEAD with the manifest media types a runtime pull
// accepts, answering the status and headers alone; the body is closed unread
// because HEAD has none worth reading.
func headManifest(ctx context.Context, client *http.Client, manifest, authorization string) (int, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, manifest, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build the manifest request: %w", err)
	}
	request.Header.Set("Accept", strings.Join([]string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, ", "))
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("ask the registry: %w", err)
	}
	_ = response.Body.Close()
	return response.StatusCode, response.Header, nil
}

// answerChallenge turns a 401's WWW-Authenticate into the Authorization value
// a retry sends: the Bearer flow's token, fetched from the challenge's realm
// with pull scope, or the credential as Basic when that is what was asked.
func answerChallenge(ctx context.Context, client *http.Client, challenge, name string, auth *dockerbuild.Auth) (string, error) {
	authScheme, params := parseChallenge(challenge)
	switch authScheme {
	case "bearer":
		endpoint, err := url.Parse(params["realm"])
		// https always, http only toward loopback — so a registry cannot
		// redirect the credential onto plaintext.
		secure := err == nil && (endpoint.Scheme == "https" ||
			(endpoint.Scheme == "http" && scheme(endpoint.Host) == "http"))
		if !secure {
			return "", fmt.Errorf("the registry's token realm %q is not an https URL", params["realm"])
		}
		query := endpoint.Query()
		if service := params["service"]; service != "" {
			query.Set("service", service)
		}
		query.Set("scope", "repository:"+name+":pull")
		endpoint.RawQuery = query.Encode()

		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return "", fmt.Errorf("build the token request: %w", err)
		}
		if auth != nil {
			request.SetBasicAuth(auth.Username, auth.Token)
		}
		response, err := client.Do(request)
		if err != nil {
			return "", fmt.Errorf("fetch a registry token: %w", err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return "", fmt.Errorf("the token endpoint refused the credential (HTTP %d)", response.StatusCode)
		}
		var token struct {
			Token       string `json:"token"`
			AccessToken string `json:"access_token"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token); err != nil {
			return "", fmt.Errorf("decode the registry token: %w", err)
		}
		if token.Token == "" {
			token.Token = token.AccessToken
		}
		if token.Token == "" {
			return "", errors.New("the token endpoint answered without a token")
		}
		return "Bearer " + token.Token, nil
	case "basic":
		if auth == nil {
			return "", errors.New("the registry wants a credential and the operator stored none for its host")
		}
		basic := http.Request{Header: http.Header{}}
		basic.SetBasicAuth(auth.Username, auth.Token)
		return basic.Header.Get("Authorization"), nil
	default:
		return "", fmt.Errorf("the registry asked for %q authentication, which this check does not speak", authScheme)
	}
}

// parseChallenge reads a WWW-Authenticate header's scheme and key="value"
// parameters — the two-scheme subset registries actually send.
func parseChallenge(header string) (scheme string, params map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(header), " ")
	params = map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			continue
		}
		params[strings.ToLower(key)] = strings.Trim(value, `"`)
	}
	return strings.ToLower(scheme), params
}

// splitReference takes an image reference apart into the registry host, the
// repository name the API path wants, and the tag or digest to ask for —
// with Docker's own defaults: a missing tag is `latest`, and a Hub
// repository without a namespace lives under `library/`.
func splitReference(ref string) (host, name, reference string) {
	host = RegistryHost(ref)
	rest := ref
	if first, remainder, found := strings.Cut(ref, "/"); found &&
		(strings.ContainsAny(first, ".:") || first == "localhost") {
		rest = remainder
	}
	// A digest pins the ask and outranks a tag beside it (name:tag@digest is
	// valid grammar); either way the name still gets Docker Hub's library/
	// namespace below, so alpine@sha256:… asks the path Docker asks.
	reference = "latest"
	if bare, digest, found := strings.Cut(rest, "@"); found {
		rest, reference = bare, digest
		if lastColon := strings.LastIndex(rest, ":"); lastColon >= 0 && !strings.Contains(rest[lastColon:], "/") {
			rest = rest[:lastColon]
		}
	} else if lastColon := strings.LastIndex(rest, ":"); lastColon >= 0 && !strings.Contains(rest[lastColon:], "/") {
		rest, reference = rest[:lastColon], rest[lastColon+1:]
	}
	if host == vault.DockerHubHost && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	return host, rest, reference
}

// apiHost is the host the distribution API lives on, which for Docker Hub is
// not the host references name.
func apiHost(host string) string {
	if host == vault.DockerHubHost {
		return "registry-1.docker.io"
	}
	return host
}

// scheme is https for the world and http for the machine's own loopback —
// the same insecure-registry allowance Docker itself makes for localhost,
// and what lets a test stand up a real registry on 127.0.0.1. Loopback only:
// any other host gets TLS or nothing.
func scheme(host string) string {
	bare, _ := sandbox.SplitHost(host)
	if bare == "localhost" {
		return "http"
	}
	if ip, err := netip.ParseAddr(bare); err == nil && ip.IsLoopback() {
		return "http"
	}
	return "https"
}
