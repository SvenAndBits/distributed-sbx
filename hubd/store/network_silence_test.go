package store

import (
	"testing"
)

func TestNetworkSilenceDoesNotReadOldSnapshots(t *testing.T) {
	s, _ := open(t)
	if _, err := s.writer.ExecContext(t.Context(), `INSERT INTO network_silence(rule) VALUES ('.global.example.com')`); err != nil {
		t.Fatal(err)
	}
	rules, err := s.NetworkSilence(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules.Global) != 1 || rules.Global[0] != ".global.example.com" || len(rules.Projects) != 0 {
		t.Fatalf("global rules without stale project snapshots: %+v", rules)
	}
}
