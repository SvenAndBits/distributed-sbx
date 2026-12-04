package hublink

import (
	"context"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// SSHContext reads the existing public state. Reconnection does not capture settings.
func (c *Control) SSHContext(ctx context.Context, topicID string, generation uint64) (sshkeys.TopicState, error) {
	var state sshkeys.TopicState
	err := c.do(ctx, http.MethodPost, "/ssh-agent/context", sshkeys.ContextRequest{TopicID: topicID, Generation: generation}, http.StatusOK, &state)
	return state, err
}

// ApplySSH acknowledges the exact public configuration installed in this guest boot.
func (c *Control) ApplySSH(ctx context.Context, topicID string, binding sshkeys.Binding) (sshkeys.Application, error) {
	var application sshkeys.Application
	err := c.do(ctx, http.MethodPost, "/ssh-agent/applied", sshkeys.BindingRequest{TopicID: topicID, Binding: binding}, http.StatusOK, &application)
	return application, err
}

func (c *Control) SSHIdentities(ctx context.Context, topicID string, binding sshkeys.Binding) ([]sshkeys.Key, error) {
	var response sshkeys.IdentitiesResponse
	if err := c.do(ctx, http.MethodPost, "/ssh-agent/identities", sshkeys.BindingRequest{TopicID: topicID, Binding: binding}, http.StatusOK, &response); err != nil {
		return nil, err
	}
	return response.Keys, nil
}

// SignSSH carries only a payload and an SSH-encoded signature; key material stays
// in hubd. The control transport never retries an uncertain signing request.
func (c *Control) SignSSH(ctx context.Context, topicID string, binding sshkeys.Binding, keyID string, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	// The caller cannot send an agent payload larger than the hub accepts.
	if len(data) > sshkeys.MaxSignDataBytes {
		return nil, fmt.Errorf("SSH signing payload exceeds %d bytes", sshkeys.MaxSignDataBytes)
	}
	var response sshkeys.SignResponse
	if err := c.do(ctx, http.MethodPost, "/ssh-agent/sign", sshkeys.SignRequest{TopicID: topicID, Binding: binding, KeyID: keyID, Data: data, Flags: flags}, http.StatusOK, &response); err != nil {
		return nil, err
	}
	return &ssh.Signature{Format: response.Format, Blob: response.Blob}, nil
}
