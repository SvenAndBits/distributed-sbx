package hublink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func (c *Control) FleetConfig(ctx context.Context, topic string, generation uint64) ([]fleet.Target, error) {
	var response fleet.ConfigResponse
	err := c.do(ctx, http.MethodPost, "/fleet-agent/config", fleet.ConfigRequest{TopicID: topic, Generation: generation}, http.StatusOK, &response)
	return response.Targets, err
}

func (c *Control) FleetOpen(ctx context.Context, topic string, generation uint64, binding sshkeys.Binding) (string, error) {
	var response fleet.OpenResponse
	err := c.do(ctx, http.MethodPost, "/fleet-agent/open", fleet.OpenRequest{TopicID: topic, Generation: generation, Binding: binding}, http.StatusOK, &response)
	return response.SocketID, err
}

func (c *Control) FleetBind(ctx context.Context, socket string, data []byte) error {
	return c.do(ctx, http.MethodPost, "/fleet-agent/bind", fleet.BindRequest{SocketID: socket, Data: data}, http.StatusNoContent, nil)
}

func (c *Control) FleetIdentities(ctx context.Context, socket string) ([]fleet.Identity, error) {
	var response fleet.IdentitiesResponse
	err := c.do(ctx, http.MethodPost, "/fleet-agent/identities", fleet.SocketRequest{SocketID: socket}, http.StatusOK, &response)
	return response.Identities, err
}

func (c *Control) FleetSign(ctx context.Context, socket, machine string, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	var response sshkeys.SignResponse
	// Approval waits are bounded by the caller and hub, not the metadata client's
	// 15-second timeout. Never retry a lost signature response.
	body, err := json.Marshal(fleet.SignRequest{SocketID: socket, MachineID: machine, Data: data, Flags: flags})
	if err != nil {
		return nil, fmt.Errorf("encode Fleet signing request: %w", err)
	}
	err = c.send(ctx, c.transfer, http.MethodPost, "/fleet-agent/sign", "application/json", bytes.NewReader(body), http.StatusOK, &response)
	return &ssh.Signature{Format: response.Format, Blob: response.Blob}, err
}

func (c *Control) FleetClose(ctx context.Context, socket string) error {
	return c.do(ctx, http.MethodPost, "/fleet-agent/close", fleet.SocketRequest{SocketID: socket}, http.StatusNoContent, nil)
}
