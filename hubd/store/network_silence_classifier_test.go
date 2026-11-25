package store

import (
	"fmt"
	"testing"
)

func silenceFleet(topics int) NetworkSilenceRules {
	rules := NetworkSilenceRules{Global: []string{".global.example.com"}}
	for i := range topics {
		rules.Projects = append(rules.Projects, NetworkSilenceSnapshot{TopicID: fmt.Sprintf("topic-%d", i), Rules: []string{".other.example.com"}})
	}
	rules.Projects = append(rules.Projects, NetworkSilenceSnapshot{TopicID: "target", Rules: []string{".example.com:0443", "api.example.com"}})
	return rules
}

func TestNetworkSilenceIndexedFleetPreservesAttributionWithoutReparsing(t *testing.T) {
	c, err := silenceFleet(10000).Classifier()
	if err != nil {
		t.Fatal(err)
	}
	dest := DenialDestination{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.example.com", Port: "443"}
	matches := c.Matches("target", dest)
	if len(matches) != 2 || matches[0].Source != "project" || matches[0].Rule != ".example.com:0443" || matches[1].Rule != "api.example.com" {
		t.Fatalf("lost overlapping attribution: %+v", matches)
	}
	if c.Silenced("topic-1", dest) {
		t.Fatal("another checkout inherited the target's defaults")
	}
	if allocations := testing.AllocsPerRun(100, func() {
		if !c.Silenced("target", dest) {
			t.Fatal("lost classification")
		}
	}); allocations != 0 {
		t.Fatalf("cached classification allocates/reparses: %v", allocations)
	}
	dest.Protocol = "udp"
	if c.Silenced("target", dest) {
		t.Fatal("UDP hostname evidence matched")
	}
	dest.Protocol = "tcp"
	dest.Port = "8443"
	if c.Silenced("target", dest) {
		t.Fatal("port isolation lost")
	}
}

func BenchmarkNetworkSilenceIndexedFleet(b *testing.B) {
	for _, topics := range []int{10, 10000} {
		b.Run(fmt.Sprint(topics), func(b *testing.B) {
			c, err := silenceFleet(topics).Classifier()
			if err != nil {
				b.Fatal(err)
			}
			dest := DenialDestination{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.example.com", Port: "443"}
			if !c.Silenced("target", dest) {
				b.Fatal("precondition: target must be silenced")
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if !c.Silenced("target", dest) {
					b.Fatal("lost classification")
				}
			}
		})
	}
}
