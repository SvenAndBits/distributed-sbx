package hublink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// VaultProfiles asks for approved metadata over the owning node's tunnel.
func (c *Control) VaultProfiles(ctx context.Context, topic string) (vault.Status, error) {
	var status vault.Status
	err := c.do(ctx, http.MethodGet, "/vault-profiles?topic="+url.QueryEscape(topic), nil, http.StatusOK, &status)
	return status, err
}

// VaultTerraform asks hubd to render the IAM Terraform for one of this node's
// topics from the topic's current effective configuration. A refusal is a
// *ResponseError carrying hubd's status and message.
func (c *Control) VaultTerraform(ctx context.Context, topic string) ([]vault.TerraformFile, error) {
	var result vault.TerraformResult
	err := c.do(ctx, http.MethodPost, "/vault-terraform", vault.TerraformRequest{TopicID: topic}, http.StatusOK, &result)
	return result.Files, err
}

// VaultToken names an immutable grant, never a caller-selected Google identity.
func (c *Control) VaultToken(ctx context.Context, topic, grant string, accessEpoch uint64) (gcp.Token, error) {
	body := struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, grant, accessEpoch}
	var token gcp.Token
	err := c.do(ctx, http.MethodPost, "/vault-token", body, http.StatusOK, &token)
	return token, err
}

// SecretToken mints the value behind one approved minted secret. A hub that
// answers 404 is saying the approval is no longer current — withdrawn, retired
// or never this node's — which the caller acts on; every other refusal is
// transient and leaves whatever value is already serving in place.
func (c *Control) SecretToken(ctx context.Context, topic, grant string, accessEpoch uint64) (gcp.Token, error) {
	body := struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, grant, accessEpoch}
	var token gcp.Token
	err := c.do(ctx, http.MethodPost, "/secret-token", body, http.StatusOK, &token)
	var refusal *ResponseError
	if errors.As(err, &refusal) && refusal.StatusCode == http.StatusNotFound {
		return gcp.Token{}, fmt.Errorf("%w: %w", vault.ErrSecretWithdrawn, err)
	}
	return token, err
}

// RegistryToken mints the credential behind one guest Docker pull, from the
// approved registry mapping for that exact authority. Like SecretToken, a 404
// is the hub saying the approval is not current — never granted to the guest,
// withdrawn or retired — and every other refusal is transient.
func (c *Control) RegistryToken(ctx context.Context, topic, host string, accessEpoch uint64) (gcp.Token, error) {
	body := struct {
		TopicID     string `json:"topicId"`
		Host        string `json:"host"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, host, accessEpoch}
	var token gcp.Token
	err := c.do(ctx, http.MethodPost, "/registry-token", body, http.StatusOK, &token)
	var refusal *ResponseError
	if errors.As(err, &refusal) && refusal.StatusCode == http.StatusNotFound {
		return gcp.Token{}, fmt.Errorf("%w: %w", vault.ErrRegistryWithdrawn, err)
	}
	return token, err
}

// GoldenRegistryToken requests a pull credential for a node-owned project builder.
func (c *Control) GoldenRegistryToken(ctx context.Context, project int64, host string) (gcp.Token, error) {
	body := struct {
		ProjectID int64  `json:"projectId"`
		Host      string `json:"host"`
	}{project, host}
	var token gcp.Token
	err := c.do(ctx, http.MethodPost, "/golden-registry-token", body, http.StatusOK, &token)
	var refusal *ResponseError
	if errors.As(err, &refusal) && refusal.StatusCode == http.StatusNotFound {
		return gcp.Token{}, fmt.Errorf("%w: %w", vault.ErrRegistryWithdrawn, err)
	}
	return token, err
}

// VaultNetworkApplied reports the vault contribution actually passed to the VM.
func (c *Control) VaultNetworkApplied(ctx context.Context, topic string, generation uint64, operationID, incarnation string, hosts []string) error {
	if hosts == nil { // The wire represents an empty applied set as [], never null.
		hosts = []string{}
	}
	body := struct {
		TopicID     string   `json:"topicId"`
		Generation  uint64   `json:"generation"`
		OperationID string   `json:"operationId"`
		Incarnation string   `json:"incarnation"`
		Hosts       []string `json:"hosts"`
	}{topic, generation, operationID, incarnation, hosts}
	return c.do(ctx, http.MethodPost, "/vault-network-applied", body, http.StatusNoContent, nil)
}
