package vault

import "testing"

func TestNetworkRulesNormalizeMatchAndOverlap(t *testing.T) {
	for _, input := range []string{"API.Example.COM", "api.example.com:0443"} {
		got, err := NormalizeNetworkRule(input)
		if err != nil || got != "api.example.com:443" {
			t.Fatalf("normalize %q = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"127.0.0.1", "[::1]:443", "host", "*.example.com", "https://example.com", "example.com:0", "example.com:65536"} {
		if _, err := NormalizeNetworkRule(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	for _, tc := range []struct {
		rule, exact string
		want        bool
	}{
		{".Example.com", "example.com:443", true},
		{".example.com:0443", "api.example.com", true},
		{".example.com", "badexample.com", false},
		{".example.com", "api.example.com:8443", false},
		{"example.com", "api.example.com", false},
	} {
		if got := NetworkRuleCovers(tc.rule, tc.exact); got != tc.want {
			t.Fatalf("covers %+v = %v", tc, got)
		}
	}
	if !NetworkRulesOverlap(".example.com", "api.example.com") || NetworkRulesOverlap(".example.com", "api.example.com:8443") {
		t.Fatal("incorrect overlap")
	}
	for _, d := range []NetworkDestination{
		{Direction: "egress", Protocol: "udp", PeerKind: "domain", Peer: "example.com"},
		{Direction: "egress", Protocol: "tcp", PeerKind: "address", Peer: "1.2.3.4"},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "1.2.3.4"},
	} {
		if rule, _ := d.NetworkRule(); rule != "" {
			t.Fatalf("unsafe evidence: %+v -> %s", d, rule)
		}
	}
}
