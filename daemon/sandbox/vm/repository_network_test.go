//go:build sandboxvm

package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func TestRepositoryEndpointRequiresExplicitExactPortNetworkAuthorization(t *testing.T) {
	for _, endpoint := range []protocol.SSHEndpoint{
		{Host: "ssh.enterprise.example", User: "deploy", Port: 2222},
		{Host: "github.com", User: "git", Port: 22},
		{Host: "2001:db8::1", User: "git", Port: 2222},
	} {
		t.Run(endpoint.Address(), func(t *testing.T) {
			cfg := &sandbox.Config{}
			denied, _ := networkPolicy(cfg, nil, nil, nil, nil)
			if len(denied.Rules) != 1 || denied.DefaultEgress != microsandbox.PolicyActionDeny {
				t.Fatalf("empty project allowlist authorized repository egress: %+v", denied)
			}
			cfg.Network.Allow = []string{endpoint.Address()}
			policy, _ := networkPolicy(cfg, nil, nil, nil, nil)
			if len(policy.Rules) != 2 || policy.DefaultEgress != microsandbox.PolicyActionDeny || policy.DefaultIngress != microsandbox.PolicyActionDeny {
				t.Fatalf("endpoint broadened default policy: %+v", policy)
			}
			rule := policy.Rules[1]
			host, port := sandbox.SplitHost(endpoint.Address())
			if rule.Destination != host || rule.Port != port || rule.Action != microsandbox.PolicyActionAllow || rule.Direction != microsandbox.PolicyDirectionEgress || len(rule.Protocols) != 1 || rule.Protocols[0] != microsandbox.PolicyProtocolTCP {
				t.Fatalf("wrong repository rule: %+v", rule)
			}
			// Removing or denying the approval returns to DNS-only deny-by-default;
			// source metadata and authentication selection cannot preserve a grant.
			cfg.Network.Allow = nil
			revoked, _ := networkPolicy(cfg, nil, nil, nil, nil)
			if len(revoked.Rules) != 1 || revoked.DefaultEgress != microsandbox.PolicyActionDeny {
				t.Fatalf("denied SSH approval retained egress: %+v", revoked)
			}
		})
	}
}
