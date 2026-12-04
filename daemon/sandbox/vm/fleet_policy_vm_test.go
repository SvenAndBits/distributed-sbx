//go:build sandboxvm

package vm

import (
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func TestFleetNetworkUsesExactTCPDestinations(t *testing.T) {
	cfg := &sandbox.Config{}
	cfg.Network.Allow = []string{"10.20.30.40:22", "[2001:db8::2]:2222", "db.example.com:22"}
	policy, _ := networkPolicy(cfg, nil, nil, nil, nil)
	for _, want := range []struct{ host, port string }{{"10.20.30.40", "22"}, {"2001:db8::2", "2222"}, {"db.example.com", "22"}} {
		if !slices.ContainsFunc(policy.Rules, func(rule microsandbox.PolicyRule) bool {
			return rule.Destination == want.host && rule.Port == want.port && rule.Action == microsandbox.PolicyActionAllow && rule.Direction == microsandbox.PolicyDirectionEgress && slices.Equal(rule.Protocols, []microsandbox.PolicyProtocol{microsandbox.PolicyProtocolTCP})
		}) {
			t.Fatalf("missing exact TCP rule for %s:%s in %+v", want.host, want.port, policy.Rules)
		}
	}
}
