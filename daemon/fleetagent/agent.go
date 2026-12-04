// Package fleetagent relays ordinary OpenSSH agent packets to hubd. Each local
// client owns a hub socket; neither credentials nor approvals are cached here.
package fleetagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const (
	OperationTimeout = 100 * time.Second // Hub approvals wait at most 90 seconds, plus transport.
	MetadataTimeout  = 10 * time.Second
	FrameTimeout     = 10 * time.Second
	MaxClients       = 64
	SessionBind      = "session-bind@openssh.com"
)

type Authority interface {
	FleetOpen(context.Context, string, uint64, sshkeys.Binding) (string, error)
	FleetBind(context.Context, string, []byte) error
	FleetIdentities(context.Context, string) ([]fleet.Identity, error)
	FleetSign(context.Context, string, string, []byte, agent.SignatureFlags) (*ssh.Signature, error)
	FleetClose(context.Context, string) error
}

// Client's Machine is captured by the listener, never by an agent packet.
// Validate supplies local lifecycle custody; hubd checks independent authority.
type Client struct {
	Authority Authority
	Socket    string
	Machine   string
	Validate  func(context.Context) error
}

func (c *Client) Close(ctx context.Context) error {
	return transportError(c.Authority.FleetClose(ctx, c.Socket))
}

func (c *Client) Handle(ctx context.Context, payload []byte) ([]byte, error) {
	// Defend bounded parsing before any hub call.
	if len(payload) == 0 || len(payload) > sshagent.MaxFrame {
		return nil, errors.New("fleet agent frame exceeds bounds")
	}
	ctx, cancel := context.WithTimeout(ctx, OperationTimeout)
	defer cancel()
	if err := c.Validate(ctx); err != nil {
		return nil, err
	}
	response, err := c.handle(ctx, payload)
	if err != nil {
		return nil, err
	}
	if err := c.Validate(ctx); err != nil {
		return nil, err
	}
	return response, nil
}

func (c *Client) identity(ctx context.Context) (ssh.PublicKey, string, error) {
	identities, err := c.Authority.FleetIdentities(ctx, c.Socket)
	if err != nil {
		return nil, "", transportError(err)
	}
	for _, identity := range identities {
		if identity.MachineID == c.Machine {
			key, err := sshkeys.PublicKey(identity.Key.PublicKey)
			return key, identity.Key.Label, transportError(err)
		}
	}
	return nil, "", errors.New("fleet machine is not available to this topic")
}

func (c *Client) handle(ctx context.Context, payload []byte) ([]byte, error) {
	switch payload[0] {
	case 27: // SSH_AGENTC_EXTENSION
		var extension struct {
			Name string
			Rest []byte `ssh:"rest"`
		}
		// Caller validation: no extension other than session-bind reaches hubd.
		if ssh.Unmarshal(payload[1:], &extension) != nil {
			return nil, errors.New("invalid fleet agent extension")
		}
		if extension.Name != SessionBind {
			return []byte{28}, nil // SSH_AGENT_EXTENSION_FAILURE
		}
		if err := c.Authority.FleetBind(ctx, c.Socket, extension.Rest); err != nil {
			return nil, transportError(err)
		}
		return []byte{6}, nil
	case 11:
		if len(payload) != 1 {
			return nil, errors.New("invalid Fleet identity request")
		}
		key, label, err := c.identity(ctx)
		if err != nil {
			return nil, err
		}
		response := []byte{12, 0, 0, 0, 1}
		response = append(response, ssh.Marshal(struct {
			Key     []byte
			Comment string
		}{key.Marshal(), label})...)
		if len(response) > sshagent.MaxFrame {
			return nil, errors.New("fleet identity response exceeds bounds")
		}
		return response, nil
	case 13:
		if !sshagent.ValidRequest(payload) {
			return nil, errors.New("invalid Fleet sign request")
		}
		var request struct {
			Key, Data []byte
			Flags     uint32
		}
		if err := ssh.Unmarshal(payload[1:], &request); err != nil {
			return nil, errors.New("invalid Fleet sign request")
		}
		key, _, err := c.identity(ctx)
		if err != nil {
			return nil, err
		}
		// Caller validation: a per-machine socket never signs another credential.
		if !bytes.Equal(request.Key, key.Marshal()) {
			return nil, errors.New("fleet sign key does not match machine")
		}
		signature, err := c.Authority.FleetSign(ctx, c.Socket, c.Machine, request.Data, agent.SignatureFlags(request.Flags))
		if err != nil {
			return nil, transportError(err)
		}
		if signature == nil || len(signature.Rest) != 0 {
			return nil, errors.New("invalid Fleet signature")
		}
		algorithm := key.Type()
		if request.Flags == uint32(agent.SignatureFlagRsaSha256) {
			algorithm = ssh.KeyAlgoRSASHA256
		}
		if request.Flags == uint32(agent.SignatureFlagRsaSha512) {
			algorithm = ssh.KeyAlgoRSASHA512
		}
		if signature.Format != algorithm {
			return nil, errors.New("fleet signature algorithm mismatch")
		}
		if err := key.Verify(request.Data, signature); err != nil {
			return nil, fmt.Errorf("verify Fleet signature: %w", err)
		}
		response := append([]byte{14}, ssh.Marshal(struct{ Signature []byte }{ssh.Marshal(signature)})...)
		if len(response) > sshagent.MaxFrame {
			return nil, errors.New("fleet signature response exceeds bounds")
		}
		return response, nil
	default:
		return []byte{5}, nil
	}
}

func transportError(err error) error {
	if err != nil {
		return fmt.Errorf("fleet agent: %w", err)
	}
	return nil
}
