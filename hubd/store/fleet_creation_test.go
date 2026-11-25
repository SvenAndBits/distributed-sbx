package store

import (
	"errors"
	"testing"
)

func TestFleetTopicCreationIsAtomicAndRetryDoesNotRegrant(t *testing.T) {
	for _, placement := range []string{"ad-hoc", "project"} {
		t.Run(placement, func(t *testing.T) {
			t.Parallel()
			s, _ := open(t)
			snapshot, settings, nodeID := fleetFixture(t, s)
			firstMachine := snapshot.Machines[0].ID
			settings.Name = "staging"
			snapshot, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, "", settings)
			if err != nil {
				t.Fatal(err)
			}
			var secondMachine string
			for _, machine := range snapshot.Machines {
				if machine.Name == "staging" {
					secondMachine = machine.ID
				}
			}
			if secondMachine == "" {
				t.Fatal("fixture requires second machine")
			}
			topic := Topic{ID: "created", CreateRequestID: "create-request", NodeID: nodeID, Name: "incident", NameSource: NameUser, Fleet: []string{firstMachine, secondMachine}}
			if placement == "project" {
				topic.Dir = "/work"
				topic.Repo = "owner/repo"
				topic.ProjectID = testProject(t, s, "owner/repo")
			}
			create := func(input Topic) error {
				_, err := s.CreateTopicLifecycle(t.Context(), input, "create-operation", ExecutionProfile{})
				return err
			}
			if err := create(topic); err != nil {
				t.Fatal(err)
			}
			revision, shares, err := s.TopicFleetShares(t.Context(), topic.ID)
			if err != nil || len(shares) != 2 || shares[0].Policy != FleetApproval || shares[1].Policy != FleetApproval {
				t.Fatalf("selected machines require approval: %+v %v", shares, err)
			}
			if _, err := s.SetTopicFleetShare(t.Context(), revision, topic.ID, firstMachine, FleetDeny); err != nil {
				t.Fatal(err)
			}
			// Retrying creation must recover the topic, not overwrite later share edits.
			topic.ID = "retry-candidate"
			topic.Fleet = []string{secondMachine, firstMachine}
			if err := create(topic); err != nil {
				t.Fatalf("equivalent retry: %v", err)
			}
			_, shares, err = s.TopicFleetShares(t.Context(), "created")
			if err != nil {
				t.Fatal(err)
			}
			for _, share := range shares {
				if share.MachineID == firstMachine && share.Policy != FleetDeny {
					t.Fatal("creation retry restored a withdrawn share")
				}
			}
			topic.Fleet = nil
			if err := create(topic); !errors.Is(err, ErrCreateRequestConflict) {
				t.Fatalf("changed selection must conflict: %v", err)
			}
		})
	}
}

func TestFleetTopicCreationRejectsUnownedSelectionWithoutPartialTopic(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, _, nodeID := fleetFixture(t, s)
	otherNode := enrol(t, s, "Not eligible").Node.ID
	for _, test := range []struct {
		name  string
		node  string
		fleet []string
		want  error
	}{
		{"missing", nodeID, []string{snapshot.Machines[0].ID, "missing"}, ErrFleetNotFound},
		{"ineligible", otherNode, []string{snapshot.Machines[0].ID}, ErrFleetTopicAccess},
		{"duplicate", nodeID, []string{snapshot.Machines[0].ID, snapshot.Machines[0].ID}, ErrFleetSelection},
		{"empty", nodeID, []string{""}, ErrFleetSelection},
	} {
		t.Run(test.name, func(t *testing.T) {
			topic := Topic{ID: test.name, NodeID: test.node, Name: test.name, Fleet: test.fleet}
			if _, err := createTestTopic(t.Context(), s, topic); !errors.Is(err, test.want) {
				t.Fatalf("creation error: %v, want %v", err, test.want)
			}
			if _, found, err := s.FindTopic(t.Context(), topic.ID); err != nil || found {
				t.Fatalf("rejected create left a partial topic: found=%v err=%v", found, err)
			}
			current, err := s.FleetInventory(t.Context())
			if err != nil || current.Revision != snapshot.Revision {
				t.Fatalf("rejected create changed revision: %+v %v", current, err)
			}
		})
	}
}
