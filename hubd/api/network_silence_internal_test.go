package api

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestNetworkSilenceBatchRuleAvoidsBroadOverlap(t *testing.T) {
	known := []string{"Node"}
	compile := func(r store.NetworkSilenceRules) *store.NetworkSilenceClassifier {
		t.Helper()
		c, err := r.Classifier()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	rules := compile(store.NetworkSilenceRules{Global: []string{"telemetry.npmjs.org"}})
	if got := safeBatchRule("registry.npmjs.org:443", known, rules); got != "registry.npmjs.org:443" {
		t.Fatalf("not narrowed: %q", got)
	}
	if got := safeBatchRule("telemetry.npmjs.org:443", known, rules); got != "" {
		t.Fatalf("silenced exact entered batch: %q", got)
	}
	rules = compile(store.NetworkSilenceRules{Projects: []store.NetworkSilenceSnapshot{{TopicID: "another-checkout", Rules: []string{".npmjs.org"}}}})
	if got := safeBatchRule("registry.npmjs.org:443", known, rules); got != "" {
		t.Fatalf("batch ignored another checkout: %q", got)
	}
	if got := safeBatchRule("registry.npmjs.org:8443", known, rules); got != ".npmjs.org:8443" {
		t.Fatalf("port isolation: %q", got)
	}
	if got := safeBatchRule("unknown.example.com:443", nil, compile(store.NetworkSilenceRules{})); got != "" {
		t.Fatalf("unknown domain entered batch: %q", got)
	}
	if got := suggestedSilenceRule("registry.npmjs.org"); got != ".npmjs.org:443" {
		t.Fatalf("suggested default port: %q", got)
	}
}
