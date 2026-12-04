package store

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func pinTestRelay(t *testing.T, s *Store, topic, op string, authority *protocol.RelayAuthority, leases []protocol.RelayLeaseDeclaration) (RelayArmed, error) {
	t.Helper()
	snap, found, err := s.Lifecycle(t.Context(), topic)
	if err != nil || !found {
		t.Fatalf("read lifecycle: found=%v err=%v", found, err)
	}
	command := protocol.LifecycleCommand{TopicID: topic, OperationID: op, Generation: snap.Generation, Relay: authority, Kind: protocol.OperationPrepare}
	if authority != nil {
		for _, lease := range leases {
			command.RelayLeases = append(command.RelayLeases, protocol.RelayLeaseBoot{Key: lease.Key, Subdomain: lease.Subdomain, Port: lease.Port, Address: lease.Address})
		}
	}
	saved, err := s.PinLifecycleCommand(t.Context(), command, leases)
	if err != nil {
		return RelayArmed{}, err
	}
	snap, found, err = s.Lifecycle(t.Context(), topic)
	if err != nil || !found {
		t.Fatalf("read pinned lifecycle: found=%v err=%v", found, err)
	}
	armed := RelayArmed{Generation: saved.Generation, Relay: saved.Relay}
	if saved.Relay != nil {
		armed.Leases = snap.RelayDeclarations
	}
	return armed, nil
}

func TestRelayDeclarationsPinnedFromFirstBootAndUpdatedAtNextPreparation(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	const topic = "tpc_0123456789abcdef"
	created := createSandboxTopic(t, s, topic)
	authority := &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}
	firstLeases := []protocol.RelayLeaseDeclaration{{Key: "web", Subdomain: "app", Port: 3000, Env: []string{"PUBLIC_URL"}}}
	first, err := pinTestRelay(t, s, topic, created.Op.ID, authority, firstLeases)
	if err != nil || !reflect.DeepEqual(first.Leases, firstLeases) {
		t.Fatalf("first boot: %+v, %v", first, err)
	}
	changed := []protocol.RelayLeaseDeclaration{{Key: "auth", Subdomain: "login", Port: 4000, Env: []string{"AUTH_URL"}}}
	again, err := pinTestRelay(t, s, topic, created.Op.ID, nil, changed)
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("redelivery changed pin: %+v, %v", again, err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{
		OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "daemon"); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("missing installed-leaf evidence: %v", err)
	}
	first.LeafExpiresAt = "2026-12-01T00:00:00Z"
	ready, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{
		RelayLeafExpiresAt: first.LeafExpiresAt,
		OperationID:        created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "daemon")
	if err != nil || !reflect.DeepEqual(ready.RelayDeclarations, firstLeases) || !reflect.DeepEqual(ready.ArmedRelay, first) {
		t.Fatalf("first boot armed: %+v, %v", ready, err)
	}
	next, err := s.IntendLifecycle(ctx, topic, lifecycle.KindRestart, "op_2", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	second, err := pinTestRelay(t, s, topic, next.Op.ID, authority, changed)
	if err != nil || !reflect.DeepEqual(second.Leases, changed) {
		t.Fatalf("next boot: %+v, %v", second, err)
	}
	second.LeafExpiresAt = "2026-12-02T00:00:00Z"
	ready, err = s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{
		RelayLeafExpiresAt: second.LeafExpiresAt,
		OperationID:        next.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "daemon")
	if err != nil || !reflect.DeepEqual(ready.RelayDeclarations, changed) || !reflect.DeepEqual(ready.ArmedRelay, second) {
		t.Fatalf("next boot armed: %+v, %v", ready, err)
	}
	activation, err := s.IntendLifecycle(ctx, topic, lifecycle.KindActivate, "op_activate", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{
		OperationID: activation.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "daemon")
	if err != nil || !reflect.DeepEqual(ready.ArmedRelay, second) || !reflect.DeepEqual(ready.RelayDeclarations, changed) {
		t.Fatalf("activation changed boot values: %+v, %v", ready, err)
	}
	var sequence int
	var name, path string
	if err := s.writer.QueryRowContext(ctx, "PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openTest(ctx, path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	got, found, err := reopened.Lifecycle(ctx, topic)
	if err != nil || !found || !reflect.DeepEqual(got.RelayDeclarations, changed) || !reflect.DeepEqual(got.ArmedRelay, second) {
		t.Fatalf("reopened lifecycle: %+v, found=%v, err=%v", got, found, err)
	}
	third, err := reopened.IntendLifecycle(ctx, topic, lifecycle.KindRestart, "op_3", got.Revision)
	if err != nil {
		t.Fatal(err)
	}
	off, err := pinTestRelay(t, reopened, topic, third.Op.ID, nil, nil)
	if err != nil || off.Relay != nil || len(off.Leases) != 0 {
		t.Fatalf("relay-off next boot: %+v, %v", off, err)
	}
}

func TestReconcileLostTerminalBootReportArmsPinnedRelay(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	const topic = "tpc_0123456789abcdef"
	created := createSandboxTopic(t, s, topic)
	authority := &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}
	leases := []protocol.RelayLeaseDeclaration{{Key: "web", Subdomain: "app", Port: 3000, Env: []string{"PUBLIC_URL"}}}
	pinned, err := pinTestRelay(t, s, topic, created.Op.ID, authority, leases)
	if err != nil {
		t.Fatal(err)
	}
	before, found, err := s.Lifecycle(ctx, topic)
	if err != nil || !found || before.ArmedRelay.Relay != nil {
		t.Fatalf("relay armed before success: %+v, found=%v, err=%v", before, found, err)
	}
	report := lifecycle.Reconcile{
		RelayLeafExpiresAt: "2026-12-01T00:00:00Z",
		Daemon:             "replacement", Seq: 1, OperationID: created.Op.ID, Generation: 1,
		Outcome: lifecycle.StatusSucceeded, Evidence: lifecycle.EvidenceReady,
	}
	pinned.LeafExpiresAt = report.RelayLeafExpiresAt
	after, err := s.ApplyLifecycleReconcile(ctx, topic, report)
	if err != nil || after.Op.Status != lifecycle.StatusSucceeded || !reflect.DeepEqual(after.ArmedRelay, pinned) {
		t.Fatalf("recovered boot: %+v, err=%v", after, err)
	}
	again, err := s.ApplyLifecycleReconcile(ctx, topic, report)
	if err != nil || !reflect.DeepEqual(again.ArmedRelay, pinned) {
		t.Fatalf("duplicate recovery: %+v, err=%v", again, err)
	}
	stored, found, err := s.Lifecycle(ctx, topic)
	if err != nil || !found || !reflect.DeepEqual(stored.ArmedRelay, pinned) {
		t.Fatalf("durable armed relay: %+v, found=%v, err=%v", stored, found, err)
	}
}

func TestRelayCommandRejectsPublicPortAndAllowsCorrectedPrepare(t *testing.T) {
	if label, err := RelayTopicLabel("tpc_0123456789abcdef"); err != nil || label != "t0123456789abcdef" {
		t.Fatalf("topic label = %q, %v", label, err)
	}
	for _, id := range []string{"tpc_0123456789abcdeF", "tpc_0123456789abcdef0", "tpc_wrong"} {
		if _, err := RelayTopicLabel(id); !errors.Is(err, ErrRelayTopicID) {
			t.Fatalf("label for %q: %v", id, err)
		}
	}
	s, _ := open(t)
	for _, tc := range []struct {
		topic     string
		port      int
		authority protocol.RelayAuthority
		want      error
	}{
		{"tpc_0123456789abcdef", 31000, protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, ErrRelayPortClash},
		{"tpc_1123456789abcdef", 443, protocol.RelayAuthority{Authority: "relay.example", Scheme: "https"}, ErrRelayPortClash},
		{"tpc_2123456789abcdef", 80, protocol.RelayAuthority{Authority: "relay.localhost", Scheme: "http"}, ErrRelayPortClash},
		{"tpc_wrong", 3000, protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, ErrRelayTopicID},
	} {
		created := createSandboxTopic(t, s, tc.topic)
		bad := []protocol.RelayLeaseDeclaration{{Key: "web", Subdomain: "app", Port: tc.port}}
		_, err := pinTestRelay(t, s, tc.topic, created.Op.ID, &tc.authority, bad)
		if !errors.Is(err, tc.want) || (errors.Is(tc.want, ErrRelayPortClash) && !strings.Contains(err.Error(), "web")) {
			t.Fatalf("pin %s: %v, want %v with key", tc.topic, err, tc.want)
		}
		if errors.Is(tc.want, ErrRelayPortClash) {
			corrected := []protocol.RelayLeaseDeclaration{{Key: "web", Subdomain: "app", Port: 3000}}
			got, err := pinTestRelay(t, s, tc.topic, created.Op.ID, &tc.authority, corrected)
			if err != nil || !reflect.DeepEqual(got.Leases, corrected) {
				t.Fatalf("corrected prepare: %+v, %v", got, err)
			}
		}
	}
}

func TestPinnedRelayCommandNeverStoresDeliveryCredentials(t *testing.T) {
	s, _ := open(t)
	const topic = "tpc_0123456789abcdef"
	created := createSandboxTopic(t, s, topic)
	_, ca, err := s.RelayAuthorities(t.Context(), "relay.example")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue("t0123456789abcdef", s.now())
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	material := &protocol.RelayGuestTLS{
		CA:          string(ca.CertificatePEM),
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})),
		PrivateKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
		ExpiresAt:   Stamp(leaf.Leaf.NotAfter),
	}
	command := protocol.LifecycleCommand{
		TopicID: topic, OperationID: created.Op.ID, Generation: 1, Kind: protocol.OperationPrepare,
		Relay: &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, RelayTLS: material,
		RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}},
	}
	pinned, err := s.PinLifecycleCommand(t.Context(), command, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000}})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.RelayTLS != nil {
		t.Fatal("pinned command retained transient credentials")
	}
	var encoded string
	if err := s.writer.QueryRowContext(t.Context(), "SELECT relay_command_json FROM topic_operations WHERE id=?", created.Op.ID).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(encoded, created.Op.ID) || strings.Contains(encoded, "relayTls") || strings.Contains(encoded, material.PrivateKey) {
		t.Fatal("durable command is absent or contains delivery credentials")
	}
}
