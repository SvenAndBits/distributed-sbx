package store

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestFleetNetworkAppliedFencesEnvironmentAndOrdersBootFacts(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	created := createSandboxTopic(t, s, "topic")
	ready := makeReady(t, s, "topic", created.Op.ID)
	first := protocol.TopicNetworkApplied{TopicID: "topic", EnvironmentGeneration: ready.Generation, Generation: 5000, AppliedAt: epoch, Allow: []string{"vault.example.test:443"}, FleetAllow: []string{"127.0.0.1:22", "[2001:db8::1]:2222"}}
	if err := s.RecordTopicNetworkApplied(ctx, "topic", first); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.TopicNetworkApplied(ctx, "topic")
	if err != nil || !found || got.EnvironmentGeneration != 1 || !slices.Equal(got.FleetAllow, first.FleetAllow) {
		t.Fatalf("applied: %+v found=%v %v", got, found, err)
	}
	for _, generation := range []uint64{0, 2} {
		stale := first
		stale.EnvironmentGeneration, stale.Generation, stale.AppliedAt, stale.FleetAllow = generation, 6000, epoch.Add(time.Minute), []string{}
		if err := s.RecordTopicNetworkApplied(ctx, "topic", stale); err != nil {
			t.Fatal(err)
		}
		actual, _, err := s.TopicNetworkApplied(ctx, "topic")
		if err != nil || !reflect.DeepEqual(actual, got) {
			t.Fatalf("wrong environment replaced facts: %+v %v", actual, err)
		}
	}
	newBoot := first
	newBoot.Generation, newBoot.AppliedAt, newBoot.FleetAllow = 4000, epoch.Add(time.Minute), []string{}
	if err := s.RecordTopicNetworkApplied(ctx, "topic", newBoot); err != nil {
		t.Fatal(err)
	}
	actual, _, err := s.TopicNetworkApplied(ctx, "topic")
	if err != nil || actual.FleetAllow == nil || len(actual.FleetAllow) != 0 || actual.Generation != 5000 || !slices.Equal(actual.Allow, first.Allow) {
		t.Fatalf("independent ordering changed vault/network facts: %+v %v", actual, err)
	}
	late := first
	late.Generation = 10000
	if err := s.RecordTopicNetworkApplied(ctx, "topic", late); err != nil {
		t.Fatal(err)
	}
	stale, _, err := s.TopicNetworkApplied(ctx, "topic")
	if err != nil || !reflect.DeepEqual(stale, actual) {
		t.Fatalf("late boot replaced newer fact: %+v %v", stale, err)
	}
	unknown := newBoot
	unknown.AppliedAt, unknown.FleetAllow = epoch.Add(2*time.Minute), nil
	if err := s.RecordTopicNetworkApplied(ctx, "topic", unknown); err != nil {
		t.Fatal(err)
	}
	actual, _, err = s.TopicNetworkApplied(ctx, "topic")
	if err != nil || actual.FleetAllow != nil {
		t.Fatalf("unknown boot became empty grants: %+v %v", actual, err)
	}
	if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRecreate, "recreate", ready.Revision); err != nil {
		t.Fatal(err)
	}
	newBoot.EnvironmentGeneration, newBoot.AppliedAt = 2, epoch.Add(3*time.Minute)
	if err := s.RecordTopicNetworkApplied(ctx, "topic", newBoot); err != nil {
		t.Fatal(err)
	}
	actual, _, err = s.TopicNetworkApplied(ctx, "topic")
	if err != nil || actual.EnvironmentGeneration != 2 || actual.FleetAllow == nil {
		t.Fatalf("new environment report: %+v %v", actual, err)
	}
}

func TestFleetNetworkDesiredUsesSharesAndEligibility(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, settings, owner := fleetFixture(t, s)
	createUserTopic(t, s, owner, "topic")
	read := func(want []string) {
		t.Helper()
		actual, err := s.TopicFleetNetworkAllow(ctx, "topic")
		if err != nil || !slices.Equal(actual, want) {
			t.Fatalf("desired=%v want=%v %v", actual, want, err)
		}
	}
	read([]string{})
	var err error
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", snapshot.Machines[0].ID, FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	read([]string{"[2001:db8::1]:22"})
	settings.Endpoint, settings.Port = "10.20.30.40", 2222
	snapshot, err = s.SaveFleetMachine(ctx, snapshot.Revision, snapshot.Machines[0].ID, settings)
	if err != nil {
		t.Fatal(err)
	}
	read([]string{"10.20.30.40:2222"})
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", snapshot.Machines[0].ID, FleetDeny)
	if err != nil {
		t.Fatal(err)
	}
	read([]string{})
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", snapshot.Machines[0].ID, FleetAllow)
	if err != nil {
		t.Fatal(err)
	}
	settings.NodeIDs = nil
	if _, err := s.SaveFleetMachine(ctx, snapshot.Revision, snapshot.Machines[0].ID, settings); err != nil {
		t.Fatal(err)
	}
	read([]string{})
}

func TestFleetNetworkRulesValidateExactIPsWithoutVaultChanges(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"127.0.0.1:22", "[2001:db8::1]:2222", "machine.example.test:65535"} {
		if err := ValidateFleetNetworkAllow([]string{rule}); err != nil {
			t.Fatalf("valid %s: %v", rule, err)
		}
	}
	for _, rule := range []string{"10.0.0.0/8:22", "[fe80::1%eth0]:22", "*.example.test:22", "machine.example.test", "machine.example.test:0", "machine.example.test:65536"} {
		if err := ValidateFleetNetworkAllow([]string{rule}); err == nil {
			t.Fatalf("invalid %s accepted", rule)
		}
	}
}
