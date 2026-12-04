package store

import (
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

type fleetSigningFixture struct {
	s         *Store
	now       *time.Time
	authority FleetAuthority
	machine   FleetMachine
	binding   sshkeys.FleetSessionBinding
	data      []byte
}

// Store fixtures without a retiring HTTP socket keep their attempts live.
func fleetSigningLive() bool { return true }

func newFleetSigningFixture(t *testing.T) fleetSigningFixture {
	t.Helper()
	s, now := open(t)
	return fleetSigningOn(t, s, now)
}

func fleetSigningOn(t *testing.T, s *Store, now *time.Time) fleetSigningFixture {
	t.Helper()
	node := enrol(t, s, "Fleet owner").Node.ID
	material := sshTestMaterial(t)
	credential, err := ssh.ParsePrivateKey(material)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.ParsePrivateKey(sshTestMaterial(t))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.ImportFleetCredential(t.Context(), 0, "Fleet", material, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv, err = s.SaveFleetMachine(t.Context(), inv.Revision, "", FleetMachineSettings{Name: "production", Endpoint: "db.example.com", Port: 2222, Account: "deploy", CredentialID: inv.Credentials[0].ID, HostKey: string(ssh.MarshalAuthorizedKey(host.PublicKey())), NodeIDs: []string{node}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: "fleet-signing", NodeID: node, Name: "Fleet", ProjectID: testProject(t, s, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetTopicFleetShare(t.Context(), inv.Revision, "fleet-signing", inv.Machines[0].ID, FleetApproval); err != nil {
		t.Fatal(err)
	}
	// Fleet signing is bound to the topic's applied guest boot.
	boot := sshkeys.Binding{Generation: 1, OperationID: "prepare", Epoch: 1, BootID: "fleet-boot"}
	if _, err := s.AcknowledgeTopicSSH(t.Context(), node, "fleet-signing", boot); err != nil {
		t.Fatal(err)
	}
	sid := []byte("real-host-proof")
	proof, err := host.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := sshkeys.ValidateFleetSessionBind(ssh.Marshal(struct {
		Host, Session, Signature []byte
		Forward                  byte
	}{host.PublicKey().Marshal(), sid, ssh.Marshal(proof), 0}))
	if err != nil {
		t.Fatal(err)
	}
	data := ssh.Marshal(struct {
		Session               []byte
		Type                  byte
		User, Service, Method string
		Signed                byte
		Algorithm             string
		Key, Host             []byte
	}{sid, 50, "deploy", "ssh-connection", "publickey-hostbound-v00@openssh.com", 1, credential.PublicKey().Type(), credential.PublicKey().Marshal(), host.PublicKey().Marshal()})
	return fleetSigningFixture{s: s, now: now, authority: FleetAuthority{NodeID: node, TopicID: "fleet-signing", ConnectionID: "connection-1", Generation: 1, Binding: boot}, machine: inv.Machines[0], binding: binding, data: data}
}

func (f fleetSigningFixture) pending(t *testing.T) *FleetRequest {
	t.Helper()
	signature, pending, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, "", f.binding, f.data, 0)
	if err != nil || signature != nil || pending == nil {
		t.Fatalf("create request: signature=%v pending=%v err=%v", signature, pending, err)
	}
	return pending
}

func TestFleetSigningOnceAtomicNoReplay(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	pending := f.pending(t)
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "once", fleetSigningLive); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "topic", fleetSigningLive); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("second decision: %v", err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var sequence int
	var database, path string
	if err := f.s.writer.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &database, &path); err != nil {
		t.Fatal(err)
	}
	other := openAt(t, path)
	other.now = f.s.now
	var workers sync.WaitGroup
	for _, signingStore := range []*Store{f.s, other} {
		workers.Go(func() {
			<-start
			sig, _, err := signingStore.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0)
			if err == nil {
				inv, readErr := f.s.FleetInventory(t.Context())
				if readErr != nil {
					results <- readErr
					return
				}
				key, keyErr := sshkeys.PublicKey(inv.Credentials[0].PublicKey)
				if keyErr != nil {
					results <- keyErr
					return
				}
				err = key.Verify(f.data, sig)
			}
			results <- err
		})
	}
	close(start)
	workers.Wait()
	close(results)
	issued, gone := 0, 0
	for err := range results {
		switch {
		case err == nil:
			issued++
		case errors.Is(err, ErrFleetRequestGone):
			gone++
		default:
			t.Fatal(err)
		}
	}
	if issued != 1 || gone != 1 {
		t.Fatalf("issued=%d gone=%d", issued, gone)
	}
	// Simulate a lost response: the consumed ID still cannot issue or be refunded.
	if _, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("replay: %v", err)
	}
	f.pending(t)
}

func TestRenameFleetCredentialPreservesSigningPermit(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	pending := f.pending(t)
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "topic", fleetSigningLive); err != nil {
		t.Fatal(err)
	}
	before, err := f.s.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	after, err := f.s.RenameFleetCredential(t.Context(), before.Revision, f.machine.CredentialID, "Renamed signing identity")
	if err != nil {
		t.Fatal(err)
	}
	if after.Credentials[0].PublicKey != before.Credentials[0].PublicKey {
		t.Fatal("public identity changed")
	}
	key, err := sshkeys.PublicKey(before.Credentials[0].PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, requestID := range []string{pending.ID, ""} {
		signature, waiting, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, requestID, f.binding, f.data, 0)
		if err != nil || signature == nil || waiting != nil {
			t.Fatalf("sign after rename: %v %v %v", signature, waiting, err)
		}
		if err := key.Verify(f.data, signature); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFleetSigningPermitExpiryAndDenial(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"timed", "topic", "deny"} {
		t.Run(decision, func(t *testing.T) {
			f := newFleetSigningFixture(t)
			pending := f.pending(t)
			if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, decision, fleetSigningLive); err != nil {
				t.Fatal(err)
			}
			sig, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0)
			if decision == "deny" {
				if sig != nil || !errors.Is(err, ErrFleetRequestGone) {
					t.Fatalf("denied issue: %v %v", sig, err)
				}
				f.pending(t)
				return
			}
			if err != nil || sig == nil {
				t.Fatalf("approved issue: %v %v", sig, err)
			}
			for range 2 {
				if sig, pending, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, "", f.binding, f.data, 0); err != nil || sig == nil || pending != nil {
					t.Fatalf("reuse: %v %v %v", sig, pending, err)
				}
			}
			*f.now = f.now.Add(15 * time.Minute)
			sig, pending, err = f.s.FleetSign(t.Context(), f.authority, f.machine.ID, "", f.binding, f.data, 0)
			if err != nil {
				t.Fatal(err)
			}
			if decision == "timed" && (sig != nil || pending == nil) {
				t.Fatalf("expired timed permit issued: %v %v", sig, pending)
			}
			if decision == "topic" && (sig == nil || pending != nil) {
				t.Fatalf("topic permit expired: %v %v", sig, pending)
			}
			inv, err := f.s.FleetInventory(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.SetTopicFleetShare(t.Context(), inv.Revision, f.authority.TopicID, f.machine.ID, FleetDeny); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, "", f.binding, f.data, 0); !errors.Is(err, ErrFleetDenied) {
				t.Fatalf("deny override: %v", err)
			}
		})
	}
}

func TestFleetSigningDeadlineConnectionAndMachineInvalidation(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	pending := f.pending(t)
	wrong := f.authority
	wrong.ConnectionID = "connection-2"
	if err := f.s.DecideFleetRequest(t.Context(), wrong, pending.ID, "once", fleetSigningLive); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("foreign connection: %v", err)
	}
	wrong = f.authority
	wrong.Generation++
	if err := f.s.ValidateFleetAuthority(t.Context(), wrong); !errors.Is(err, ErrFleetTopicAccess) {
		t.Fatalf("old generation: %v", err)
	}
	*f.now = f.now.Add(DefaultFleetApprovalLifetime)
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "once", fleetSigningLive); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("expired decision: %v", err)
	}
	if _, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("expired issue: %v", err)
	}
	requests, err := f.s.FleetRequests(t.Context())
	if err != nil || len(requests) != 0 {
		t.Fatalf("expired attention: %v %v", requests, err)
	}
	pending = f.pending(t)
	inv, err := f.s.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings := f.machine.FleetMachineSettings
	settings.Endpoint = "db-new.example.com"
	if _, err := f.s.SaveFleetMachine(t.Context(), inv.Revision, f.machine.ID, settings); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "topic", fleetSigningLive); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("machine edit did not cancel: %v", err)
	}
}

func TestFleetSigningPermitRevokedBeforeIssuance(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"timed", "topic"} {
		t.Run(decision, func(t *testing.T) {
			f := newFleetSigningFixture(t)
			pending := f.pending(t)
			if err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, decision, fleetSigningLive); err != nil {
				t.Fatal(err)
			}
			inv, err := f.s.FleetInventory(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			inv, err = f.s.SetTopicFleetShare(t.Context(), inv.Revision, f.authority.TopicID, f.machine.ID, FleetDeny)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.SetTopicFleetShare(t.Context(), inv.Revision, f.authority.TopicID, f.machine.ID, FleetApproval); err != nil {
				t.Fatal(err)
			}
			if sig, _, err := f.s.FleetSign(t.Context(), f.authority, f.machine.ID, pending.ID, f.binding, f.data, 0); sig != nil || !errors.Is(err, ErrFleetRequestGone) {
				t.Fatalf("revoked permit issued or waited: %v %v", sig, err)
			}
		})
	}
}

func TestFleetApprovalFinalGateRollsBackWithoutContextCancellation(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"once", "timed", "topic"} {
		t.Run(decision, func(t *testing.T) {
			f := newFleetSigningFixture(t)
			pending := f.pending(t)
			// A decision may tentatively replace a pre-existing permit. A dead
			// attempt must roll back that replacement, not delete the prior grant.
			originalExpiry := Stamp(f.now.Add(30 * time.Minute))
			if _, err := f.s.writer.ExecContext(t.Context(), `INSERT INTO fleet_permits(topic_id,machine_id,kind,expires_at) VALUES(?,?,'timed',?)`, f.authority.TopicID, f.machine.ID, originalExpiry); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			close(done)
			checks := 0
			err := f.s.DecideFleetRequest(t.Context(), f.authority, pending.ID, decision, func() bool {
				checks++
				// The synchronous gate runs with the real writer transaction held.
				if f.s.writer.Stats().InUse != 1 {
					t.Fatal("decision gate ran outside its SQLite transaction")
				}
				select {
				case <-done:
					return false
				default:
					return true
				}
			})
			if !errors.Is(err, ErrFleetRequestGone) || checks != 1 || t.Context().Err() != nil {
				t.Fatalf("final gate: err=%v checks=%d context=%v", err, checks, t.Context().Err())
			}
			var recorded, kind, expiry string
			if err := f.s.writer.QueryRowContext(t.Context(), `SELECT r.decision,p.kind,p.expires_at FROM fleet_pending_requests r
			JOIN fleet_permits p ON p.topic_id=r.topic_id AND p.machine_id=r.machine_id WHERE r.id=?`, pending.ID).Scan(&recorded, &kind, &expiry); err != nil {
				t.Fatal(err)
			}
			if recorded != "" || kind != "timed" || expiry != originalExpiry {
				t.Fatalf("cancelled decision changed durable authority: decision=%q kind=%q expiry=%q", recorded, kind, expiry)
			}
		})
	}
}

func TestFleetAuthorityRequiresExpectedLifecycleAndSandboxBoot(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	// A lifecycle that is present remains strictly positive.
	zero := f.authority
	zero.Generation = 0
	if err := f.s.ValidateFleetAuthority(t.Context(), zero); !errors.Is(err, ErrFleetTopicAccess) {
		t.Fatalf("existing lifecycle accepted zero: %v", err)
	}
	for _, topic := range []Topic{
		{ID: "project-missing-lifecycle", NodeID: f.authority.NodeID, ProjectID: testProject(t, f.s, "owner/repo"), Repo: "owner/repo", Name: "Project", Dir: "/work"},
		{ID: "adhoc-missing-lifecycle", NodeID: f.authority.NodeID, Name: "Ad-hoc"},
	} {
		createTopicRow(t, f.s, topic)
		for _, generation := range []uint64{0, 1} {
			authority := FleetAuthority{NodeID: topic.NodeID, TopicID: topic.ID, Generation: generation}
			if _, err := f.s.FleetConfig(t.Context(), authority); !errors.Is(err, ErrNoLifecycle) {
				t.Fatalf("%s generation %d config missing lifecycle: %v", topic.ID, generation, err)
			}
			if _, _, err := f.s.FleetSign(t.Context(), authority, f.machine.ID, "", f.binding, f.data, 0); !errors.Is(err, ErrNoLifecycle) {
				t.Fatalf("%s generation %d sign missing lifecycle: %v", topic.ID, generation, err)
			}
		}
	}
	topic := "fleet-current-sandbox"
	if _, err := f.s.CreateTopicLifecycle(t.Context(), Topic{ID: topic, NodeID: f.authority.NodeID, ProjectID: testProject(t, f.s, "owner/repo"), Repo: "owner/repo", Name: "Sandbox", Dir: "/work"}, "sandbox-prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	inv, err := f.s.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetTopicFleetShare(t.Context(), inv.Revision, topic, f.machine.ID, FleetApproval); err != nil {
		t.Fatal(err)
	}
	authority := FleetAuthority{
		NodeID: f.authority.NodeID, TopicID: topic, ConnectionID: f.authority.ConnectionID, Generation: 1,
		Binding: sshkeys.Binding{Generation: 1, OperationID: "sandbox-prepare", Epoch: 1, BootID: "unapplied-boot"},
	}
	if targets, err := f.s.FleetConfig(t.Context(), authority); err != nil || len(targets) != 1 {
		t.Fatalf("sandbox prepare config: %+v %v", targets, err)
	}
	if _, _, err := f.s.FleetSign(t.Context(), authority, f.machine.ID, "", f.binding, f.data, 0); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("unapplied sandbox boot: %v", err)
	}
	authority.Binding.BootID = "actual-boot"
	if _, err := f.s.AcknowledgeTopicSSH(t.Context(), authority.NodeID, topic, authority.Binding); err != nil {
		t.Fatal(err)
	}
	if signature, pending, err := f.s.FleetSign(t.Context(), authority, f.machine.ID, "", f.binding, f.data, 0); err != nil || signature != nil || pending == nil {
		t.Fatalf("applied sandbox boot: %v %v %v", signature, pending, err)
	}
}
