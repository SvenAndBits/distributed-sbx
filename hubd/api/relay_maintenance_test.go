package api

import (
	"maps"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRelayMaintenanceRenewsArmedBootWithoutChangingRunningState(t *testing.T) {
	ctx := t.Context()
	s := storetest.Open(t)
	const topic = "tpc_0123456789abcdef"
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	a := &API{Store: s, Now: func() time.Time { return now }}
	created, err := s.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: "nod_relay", Name: "relay", ProjectID: testProjectID(t, s, "owner/repo"), Repo: "owner/repo", Dir: "/work/relay", NameSource: store.NameDefault}, "op_prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	command := protocol.LifecycleCommand{TopicID: topic, OperationID: created.Op.ID, Generation: 1, Kind: protocol.OperationPrepare, Relay: &protocol.RelayAuthority{Scheme: "https", Authority: "relay.example:31000"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}}
	_, err = s.PinLifecycleCommand(ctx, command, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000, Env: []string{"PUBLIC_URL"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, RelayLeafExpiresAt: store.Stamp(now.Add(90 * 24 * time.Hour))}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	original, err := s.GuestRelayEnv(ctx, topic)
	if err != nil {
		t.Fatal(err)
	}
	if queued, err := a.queueRelayRearm(ctx, topic, false); err != nil || queued {
		t.Fatalf("fresh leaf: queued=%v, %v", queued, err)
	}
	now = now.Add(46 * 24 * time.Hour)
	if queued, err := a.queueRelayRearm(ctx, topic, false); err != nil || !queued {
		t.Fatalf("renew due leaf: queued=%v, %v", queued, err)
	}
	if queued, err := a.queueRelayRearm(ctx, topic, true); err != nil || queued {
		t.Fatalf("duplicate maintenance: queued=%v, %v", queued, err)
	}
	snapshot, found, err := s.Lifecycle(ctx, topic)
	if err != nil || !found || snapshot.State != lifecycle.StateReady || snapshot.Generation != 1 || snapshot.Op.Kind != lifecycle.KindRearmRelay {
		t.Fatalf("maintenance altered environment: %+v, %v", snapshot, err)
	}
	// There is no connected checkout or current relay configuration to consult.
	delivery, err := a.lifecycleCommand(ctx, store.PendingOperation{TopicID: topic, OperationID: snapshot.Op.ID, Generation: 1, Kind: lifecycle.KindRearmRelay})
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Relay.Authority != "relay.example:31000" || len(delivery.RelayLeases) != 1 || delivery.EffectiveSandboxConfig != nil || delivery.RelayTLS != nil {
		t.Fatalf("re-arm did not preserve boot authority: %+v", delivery)
	}
	expiry := store.Stamp(now.Add(90 * 24 * time.Hour))
	updated, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: snapshot.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, RelayLeafExpiresAt: expiry, RelayProxy: &protocol.RelayProxyStatus{Up: true, Port: 31000}}, "daemon")
	if err != nil || updated.ArmedRelay.LeafExpiresAt != expiry || updated.State != lifecycle.StateReady {
		t.Fatalf("renewal evidence: %+v, %v", updated, err)
	}
	if env, err := s.GuestRelayEnv(ctx, topic); err != nil || !maps.Equal(env, original) {
		t.Fatalf("renewal changed exported environment: %v, %v", env, err)
	}
	if queued, err := a.queueRelayRearm(ctx, topic, true); err != nil || !queued {
		t.Fatalf("reconnect re-arm: queued=%v, %v", queued, err)
	}
	snapshot, _, err = s.Lifecycle(ctx, topic)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: snapshot.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusFailed, Retained: lifecycle.StateReady, RelayProxy: &protocol.RelayProxyStatus{Error: "port conflict"}, Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "relay_proxy_down", Message: "port conflict"}}, "daemon")
	if err != nil || failed.State != lifecycle.StateReady || failed.ArmedRelay.LeafExpiresAt != expiry {
		t.Fatalf("failed maintenance forfeited boot: %+v, %v", failed, err)
	}
	if _, err := s.ApplyLifecycleIdleStop(ctx, topic, "daemon", failed.Op.ID, 1, 1); err != nil {
		t.Fatal(err)
	}
	if queued, err := a.queueRelayRearm(ctx, topic, true); err != nil || queued {
		t.Fatalf("maintenance woke stopped topic: queued=%v, %v", queued, err)
	}
}
