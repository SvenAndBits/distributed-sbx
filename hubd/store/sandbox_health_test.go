package store

import (
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/sandboxhealth"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSandboxHealthReadsUnselectedTopicsAndFencesOldObservations(t *testing.T) {
	s, clock := open(t)
	ctx := t.Context()
	const topic = "tpc_0123456789abcdef"
	created := createSandboxTopic(t, s, topic)
	if _, err := pinTestRelay(t, s, topic, created.Op.ID, &protocol.RelayAuthority{Authority: "relay.localhost:31000", Scheme: "http"}, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.TopicSandboxStorage(ctx, topic)
	if err != nil {
		t.Fatal(err)
	}
	observation := storageObservation(s, topic, 1, settings.VolumeIncarnation)
	used := int64(0)
	observation.Root.GuestUsedBytes = &used
	observation.Root.Unavailable = "runtime root allocation measurement unavailable"
	observation.Working.GuestUsedBytes = &used
	observation.Volumes.GuestUsedBytes = &used
	observation.Docker = &protocol.SandboxDockerObservation{Applied: settings.Desired, Health: "ready", At: s.now()}
	ready, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, SandboxStorage: &observation, RelayProxy: &protocol.RelayProxyStatus{Up: true, Port: 31000}}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	read := func() sandboxhealth.Facts {
		t.Helper()
		records, err := s.LifecycleRecords(ctx)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := s.SandboxHealthFacts(ctx, records)
		if err != nil {
			t.Fatal(err)
		}
		return facts[topic]
	}
	if got := sandboxhealth.Summarize(read(), false, true); got.Status != "healthy" {
		t.Fatalf("fresh health: %+v", got)
	}
	if err := s.ObserveRelayProxy(ctx, topic, 1, ready.Revision, protocol.RelayProxyStatus{Error: "port conflict"}); err != nil {
		t.Fatal(err)
	}
	if got := sandboxhealth.Summarize(read(), false, true); got.Status != "limited" || len(got.Issues) != 1 || got.Issues[0].Key != "relay" {
		t.Fatalf("unselected failure: %+v", got)
	}
	if err := s.ObserveRelayProxy(ctx, topic, 1, ready.Revision, protocol.RelayProxyStatus{Up: true}); err != nil {
		t.Fatal(err)
	}
	if got := sandboxhealth.Summarize(read(), false, true); got.Status != "limited" {
		t.Fatalf("stale healthy observation cleared failure: %+v", got)
	}
	*clock = clock.Add(4 * time.Minute)
	if got := read(); !got.RelayStale || !got.Storage.Stale {
		t.Fatalf("expired evidence remained current: %+v", got)
	}
}
