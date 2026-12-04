package node

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestMCPCredentialBelongsToPreparedVM(t *testing.T) {
	first, other := newMCPCredential(), newMCPCredential()
	if first == other {
		t.Fatal("credentials repeated")
	}
	n := &Node{prep: map[string]*sandboxPrep{
		"caller": {status: prepReady, mcpCredential: first},
		"other":  {status: prepReady, mcpCredential: other},
	}}
	var gotTopic string
	n.UseMCP(func(_ context.Context, topic, name string, arguments json.RawMessage) (json.RawMessage, error) {
		gotTopic = topic
		return json.RawMessage(`{"tools":[]}`), nil
	})
	for token, topic := range map[string]string{first: "caller", other: "other"} {
		if _, err := n.MCP(t.Context(), token, "", nil); err != nil || gotTopic != topic {
			t.Fatalf("topic=%s err=%v", gotTopic, err)
		}
	}
	for _, token := range []string{"", "sst_retired", "host-credential", "incorrect"} {
		if _, err := n.MCP(t.Context(), token, "", nil); !errors.Is(err, ErrMCPUnauthorized) {
			t.Fatalf("accepted %q: %v", token, err)
		}
	}
	p := n.prep["caller"]
	p.status = prepStopping
	if !n.finishIdleStop("caller", p, true) || p.mcpCredential != "" {
		t.Fatal("idle stop retained the VM credential")
	}
	if _, err := n.MCP(t.Context(), first, "", nil); !errors.Is(err, ErrMCPUnauthorized) {
		t.Fatal("accepted stopped VM")
	}
	n.prep["other"] = &sandboxPrep{status: prepReady, mcpCredential: newMCPCredential()}
	if _, err := n.MCP(t.Context(), other, "", nil); !errors.Is(err, ErrMCPUnauthorized) {
		t.Fatal("accepted replaced VM")
	}
	n.setManagedRetained("other", 0, protocol.LifecycleStopped)
	if n.prep["other"].mcpCredential != "" {
		t.Fatal("managed stop retained the VM credential")
	}
	n.prep["other"] = &sandboxPrep{status: prepReady, mcpCredential: newMCPCredential()}
	n.vaultStopped = true
	if _, err := n.MCP(t.Context(), n.prep["other"].mcpCredential, "", nil); !errors.Is(err, ErrMCPUnauthorized) {
		t.Fatal("accepted stopped node")
	}
}

func TestMCPNodeShutdownRetiresCredentials(t *testing.T) {
	n := internalNode(t)
	_, cancel := context.WithCancel(t.Context())
	p := &sandboxPrep{status: prepReady, generation: 1, cancel: cancel, mcpCredential: newMCPCredential()}
	n.prep["topic"] = p
	bearer := p.mcpCredential
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if p.mcpCredential != "" {
		t.Fatal("node shutdown retained the VM credential")
	}
	if _, err := n.MCP(t.Context(), bearer, "", nil); !errors.Is(err, ErrMCPUnauthorized) {
		t.Fatalf("closed node accepted MCP caller: %v", err)
	}
}
