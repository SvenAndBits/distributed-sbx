package protocol

import (
	"strings"
	"testing"
	"time"
)

func TestParseTopicResourceIdentity(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		identity   string
		topic      string
		generation uint64
		ok         bool
	}{
		{identity: "tpc_alpha-g1", topic: "tpc_alpha", generation: 1, ok: true},
		{identity: "topic-with-g-in-name-g23", topic: "topic-with-g-in-name", generation: 23, ok: true},
		{identity: "tpc_alpha", topic: "tpc_alpha", generation: 0, ok: true},
		{identity: "tpc_alpha-g0", ok: false},
		{identity: "tpc_alpha-g01", ok: false},
		{identity: "tpc_alpha-g+1", ok: false},
		{identity: "tpc_alpha-g 1", ok: false},
		{identity: "tpc_alpha-g1 ", ok: false},
		{identity: "tpc_alpha-g18446744073709551616", ok: false},
		{identity: "tpc_alpha-g", ok: false},
		{identity: "tpc_alpha-gx", ok: false},
		{identity: "-g1", ok: false},
	} {
		t.Run(test.identity, func(t *testing.T) {
			t.Parallel()
			topic, generation, ok := ParseTopicResourceIdentity(test.identity)
			if topic != test.topic || generation != test.generation || ok != test.ok {
				t.Fatalf("ParseTopicResourceIdentity(%q) = %q, %d, %v", test.identity, topic, generation, ok)
			}
		})
	}
}

func TestGenerationZeroUsesExactLegacyResourceNames(t *testing.T) {
	t.Parallel()

	if got := TopicResourceIdentity("tpc_legacy", 0); got != "tpc_legacy" {
		t.Errorf("topic identity = %q", got)
	}
	if got := SandboxResourceIdentity("tpc_legacy", 0); got != "distributed-topic-tpc_legacy" {
		t.Errorf("sandbox identity = %q", got)
	}
}

// A failed category names only what the hub asked for. The terminals category
// also names any terminal, which the hub keeps no record of; no other category
// does, and an id that is not a terminal's is refused there.
func TestValidateCleanupAckAcceptsOnlyRequestedLeftovers(t *testing.T) {
	t.Parallel()

	manifest := TopicResources{VMs: []string{"distributed-topic-top_1-g1"}}
	ack := func(terminals, vms []string) CleanupAck {
		result := func(leftovers []string) CleanupResult {
			if len(leftovers) == 0 {
				return CleanupResult{Outcome: CleanupRemoved}
			}
			return CleanupResult{Outcome: CleanupFailed, Code: "process_end_failed", Message: "still running", Leftovers: leftovers}
		}
		absent := CleanupResult{Outcome: CleanupAbsent}
		return CleanupAck{
			CompletedAt: time.Now(), Terminals: result(terminals), VMs: result(vms),
			Snapshots: absent, Prepared: absent, Output: absent, Signing: absent, Sentinels: absent,
			Minted: absent, DockerWorking: absent, DockerVolumes: absent,
		}
	}
	for _, tc := range []struct {
		name           string
		terminals, vms []string
		trusted        bool
		want           string
	}{
		{"a requested VM", nil, []string{"distributed-topic-top_1-g1"}, true, "the node left VMs"},
		{"a terminal", []string{"trm_0123456789abcdef"}, nil, true, "the node left terminals"},
		{"an id that is not a terminal", []string{"top_1"}, nil, false, `unrequested terminals cleanup leftover "top_1"`},
		{"a terminal as a VM", nil, []string{"trm_0123456789abcdef"}, false, `unrequested VMs cleanup leftover "trm_0123456789abcdef"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trusted, err := ValidateCleanupAck(ack(tc.terminals, tc.vms), manifest)
			if trusted != tc.trusted || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateCleanupAck = %v, %v; want %v and %q", trusted, err, tc.trusted, tc.want)
			}
		})
	}
}
