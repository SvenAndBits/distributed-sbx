// Package vaultexec runs a sandbox guest command with invocation-local, renewable Google credentials.
package vaultexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

const maxNodeResponse = 1 << 20

// ErrGrantUnavailable is the node saying this caller has no such grant or
// mapping — never approved, withdrawn, or retired. It is told apart from a
// transient failure by the node's status rather than by its words, so a caller
// that has an answer for "there is no credential" — the Docker credential
// helper — can give that answer instead of reporting the node as broken.
var ErrGrantUnavailable = errors.New("grant is unavailable; check topic approval and Google connection, then start a new exec")

// Client authenticates only with the node's distinct sandbox-topic-scoped vault bearer.
// It never sends a caller-selected topic or service account as authority.
type Client struct {
	endpoint string
	bearer   string
	http     *http.Client
}

func NewClient(endpoint, bearer string) (*Client, error) {
	u, err := url.Parse(endpoint)
	// Defends the caller's bearer from ambiguous URLs and accidental URL credentials.
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("DISTRIBUTED_ENDPOINT must be an HTTP(S) node base URL without credentials, query or fragment")
	}
	// Defends the HTTP header contract without reproducing a supplied secret.
	if strings.TrimSpace(bearer) == "" || strings.ContainsAny(bearer, "\r\n") {
		return nil, errors.New("DISTRIBUTED_VAULT_TOKEN must contain the topic-scoped vault bearer")
	}
	return &Client{endpoint: strings.TrimRight(u.String(), "/"), bearer: bearer, http: &http.Client{
		Timeout: 30 * time.Second,
		// Defends the topic bearer: node routes must answer directly, not redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Profiles reads live approvals once; retired, build or malformed grants are
// protocol errors rather than alternate identities to try.
func (c *Client) Profiles(ctx context.Context) ([]vault.Grant, error) {
	body, err := c.request(ctx, http.MethodGet, "/vault/profiles", nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Profiles []vault.Grant `json:"profiles"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Profiles == nil {
		return nil, errors.New("node returned an invalid vault profile response")
	}
	names, ids := make(map[string]bool), make(map[string]bool)
	for _, grant := range response.Profiles {
		// Defends selection against ambiguous or non-agent node responses.
		if grant.ID == "" || names[grant.Name] || ids[grant.ID] || grant.Kind != vault.AgentGrant || grant.Retired {
			return nil, errors.New("node returned invalid or ambiguous vault profiles")
		}
		identity := vault.GCPIdentity{ServiceAccount: grant.GCP.ServiceAccount, DefaultProject: grant.GCP.DefaultProject}
		if err := (vault.Config{Profiles: map[string]vault.Profile{grant.Name: {GCP: identity}}}).Validate(); err != nil {
			// Defends output and identity selection; validation text may contain untrusted data.
			return nil, errors.New("node returned invalid vault profile metadata")
		}
		names[grant.Name], ids[grant.ID] = true, true
	}
	slices.SortFunc(response.Profiles, func(a, b vault.Grant) int { return strings.Compare(a.Name, b.Name) })
	return response.Profiles, nil
}

// Token refreshes the immutable grant, never re-resolving its profile name.
func (c *Client) Token(ctx context.Context, grantID string) (gcp.Token, error) {
	request, err := json.Marshal(struct {
		GrantID string `json:"grantId"`
	}{grantID})
	if err != nil {
		return gcp.Token{}, errors.New("encode vault token request")
	}
	body, err := c.request(ctx, http.MethodPost, "/vault/token", request)
	if err != nil {
		return gcp.Token{}, err
	}
	var token gcp.Token
	// Defends credential consumers from malformed, empty or already expired node tokens.
	if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" || !token.ExpiresAt.After(time.Now()) {
		return gcp.Token{}, errors.New("node returned an invalid or expired vault token")
	}
	return token, nil
}

// RegistryToken obtains the credential behind one guest Docker pull from an
// approved registry mapping. The caller names only the registry authority: the
// topic is the bearer's and the cloud identity the operator's approval. A host
// with no guest-approved mapping answers ErrGrantUnavailable, which is not a
// failure — it is "Docker should try its next credential source".
func (c *Client) RegistryToken(ctx context.Context, host string) (gcp.Token, error) {
	request, err := json.Marshal(struct {
		Host string `json:"host"`
	}{host})
	if err != nil {
		return gcp.Token{}, errors.New("encode registry token request")
	}
	body, err := c.request(ctx, http.MethodPost, "/vault/registry-token", request)
	if err != nil {
		return gcp.Token{}, err
	}
	var token gcp.Token
	// Defends credential consumers from malformed, empty or already expired node tokens.
	if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" || !token.ExpiresAt.After(time.Now()) {
		return gcp.Token{}, errors.New("node returned an invalid or expired registry token")
	}
	return token, nil
}

// Terraform asks the node for the IAM Terraform hubd renders from the topic's
// current configuration. hubd's refusal states a requirement of the topic's
// configuration and carries no credential, so its message is returned as is.
func (c *Client) Terraform(ctx context.Context) ([]vault.TerraformFile, error) {
	status, body, err := c.send(ctx, http.MethodPost, "/vault/terraform", nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized {
		return nil, errors.New("topic vault bearer was rejected; check DISTRIBUTED_VAULT_TOKEN")
	}
	if status != http.StatusOK {
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &problem) == nil && problem.Error != "" {
			return nil, errors.New(problem.Error)
		}
		return nil, fmt.Errorf("vault node returned HTTP %d", status)
	}
	var result vault.TerraformResult
	if err := json.Unmarshal(body, &result); err != nil || result.Files == nil {
		return nil, errors.New("node returned an invalid Terraform response")
	}
	return result.Files, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	status, data, err := c.send(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		// Node/provider {error:string} text is untrusted and can contain credentials.
		// Status gives useful guidance without printing any part of that text.
		var help string
		switch status {
		case http.StatusUnauthorized:
			help = "topic vault bearer was rejected; check DISTRIBUTED_VAULT_TOKEN"
		case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return nil, fmt.Errorf("vault node returned HTTP %d: %w", status, ErrGrantUnavailable)
		case http.StatusTooManyRequests:
			help = "vault issuance is rate limited"
		default:
			help = "check node availability and the operator's Google connection"
		}
		return nil, fmt.Errorf("vault node returned HTTP %d: %s", status, help)
	}
	return data, nil
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) (status int, response []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, errors.New("create vault node request")
	}
	req.Header.Set("Authorization", "Bearer "+c.bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		// Defends secrets in URLs, transport errors and provider response text.
		if ctx.Err() != nil {
			return 0, nil, fmt.Errorf("vault node request: %w", ctx.Err())
		}
		return 0, nil, errors.New("vault node request failed; check DISTRIBUTED_ENDPOINT and node connectivity")
	}
	defer func() {
		if closeErr := res.Body.Close(); closeErr != nil {
			err = errors.Join(err, errors.New("close vault node response"))
		}
	}()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxNodeResponse+1))
	// Defends process memory and avoids reflecting secret-bearing response content.
	if err != nil || len(data) > maxNodeResponse {
		return 0, nil, errors.New("vault node response could not be read within the 1 MiB limit")
	}
	return res.StatusCode, data, nil
}
