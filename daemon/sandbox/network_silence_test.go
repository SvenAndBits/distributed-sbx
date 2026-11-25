package sandbox

import (
	"strings"
	"testing"
)

func TestNetworkSilenceUsesAllowGrammarWithoutAddingEgress(t *testing.T) {
	catalog := testCatalog(t)
	for _, rule := range []string{"EXAMPLE.com", ".example.com:8443", "example.com:0443"} {
		cfg, err := Load(write(t, "network:\n  silence: ["+rule+"]\n"), catalog)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Network.Allow) != 0 || len(cfg.Network.Silence) != 1 || cfg.Network.Silence[0] != rule {
			t.Fatalf("silence affected egress: %+v", cfg.Network)
		}
	}
	for _, rule := range []string{"1.2.3.4", "example.com:0", "*.example.com", "host"} {
		if _, err := Load(write(t, "network:\n  silence: [\""+rule+"\"]\n"), catalog); err == nil || !strings.Contains(err.Error(), "network.silence") {
			t.Fatalf("invalid rule %q: %v", rule, err)
		}
	}
}
