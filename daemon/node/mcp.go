package node

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
)

const (
	MCPTokenEnv        = "DISTRIBUTED_MCP_TOKEN"
	mcpCredentialBytes = 32
)

var ErrMCPUnauthorized = errors.New("invalid topic MCP credential")

// MCPForwarder carries opaque MCP requests over the node's existing hub tunnel.
// The topic is authenticated locally.
type MCPForwarder func(context.Context, string, string, json.RawMessage) (json.RawMessage, error)

func (n *Node) UseMCP(forward MCPForwarder) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mcpForward = forward
}

func newMCPCredential() string {
	var secret [mcpCredentialBytes]byte
	_, _ = rand.Read(secret[:])
	return "mcp_" + hex.EncodeToString(secret[:])
}

// MCP authenticates only VM-scoped topic credentials.
// An empty name lists tools; every other request is forwarded without interpreting
// its tool or target. Hubd owns enablement, placement and tool access checks.
func (n *Node) MCP(ctx context.Context, bearer, name string, arguments json.RawMessage) (json.RawMessage, error) {
	n.prepMu.Lock()
	var topic string
	if !n.vaultStopped && bearer != "" { // Stopped nodes and absent credentials have no caller.
		for id, p := range n.prep {
			if p.status == prepReady && p.mcpCredential != "" && subtle.ConstantTimeCompare([]byte(p.mcpCredential), []byte(bearer)) == 1 {
				topic = id
				break
			}
		}
	}
	n.prepMu.Unlock()
	if topic == "" { // Caller validation: only a current prepared VM may reach hubd.
		return nil, ErrMCPUnauthorized
	}
	n.mu.Lock()
	forward := n.mcpForward
	n.mu.Unlock()
	if forward == nil { // A disconnected node cannot execute an MCP call locally.
		return nil, errors.New("MCP hub connection is unavailable")
	}
	return forward(ctx, topic, name, arguments)
}
