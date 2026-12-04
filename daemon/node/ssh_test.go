package node

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// The fixture authority performs real cryptography with keys held outside Node.
// Hub/tunnel authorization is covered at that process boundary by hublink tests.
type sshFixtureAuthority struct {
	SSHAuthority
	application  sshkeys.Application
	signers      map[string]ssh.AlgorithmSigner
	live         map[string]bool
	calls        int
	downgradeRSA bool
}

func (a *sshFixtureAuthority) SSHIdentities(_ context.Context, topic string, binding sshkeys.Binding) ([]sshkeys.Key, error) {
	if topic != "topic" || binding != a.application.Binding {
		return nil, errors.New("foreign binding")
	}
	var keys []sshkeys.Key
	for _, key := range a.application.Snapshot.Keys {
		if a.live[key.ID] {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (a *sshFixtureAuthority) SignSSH(_ context.Context, topic string, binding sshkeys.Binding, id string, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	a.calls++
	if topic != "topic" || binding != a.application.Binding || !a.live[id] {
		return nil, errors.New("retired key or binding")
	}
	algorithm := a.signers[id].PublicKey().Type()
	if flags == agent.SignatureFlagRsaSha256 {
		algorithm = ssh.KeyAlgoRSASHA256
	}
	if flags == agent.SignatureFlagRsaSha512 {
		algorithm = ssh.KeyAlgoRSASHA512
	}
	if a.downgradeRSA && a.signers[id].PublicKey().Type() == ssh.KeyAlgoRSA {
		algorithm = ssh.KeyAlgoRSA
	}
	return a.signers[id].SignWithAlgorithm(rand.Reader, data, algorithm)
}

func TestSSHAgentNodeFramingFlagsAndRevocation(t *testing.T) {
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edSigner, err := ssh.NewSignerFromKey(ed)
	if err != nil {
		t.Fatal(err)
	}
	rsaSigner, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecSigner, err := ssh.NewSignerFromKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	a := &sshFixtureAuthority{application: sshkeys.Application{Binding: sshkeys.Binding{OperationID: "op", Generation: 7, Epoch: 12, BootID: "boot", Revision: 4}}, signers: map[string]ssh.AlgorithmSigner{"ed": edSigner.(ssh.AlgorithmSigner), "rsa": rsaSigner.(ssh.AlgorithmSigner)}, live: map[string]bool{"ed": true, "rsa": true}}
	a.signers["ec"] = ecSigner.(ssh.AlgorithmSigner)
	a.live["ec"] = true
	for _, id := range []string{"ed", "rsa", "ec"} {
		public := a.signers[id].PublicKey()
		a.application.Snapshot.Keys = append(a.application.Snapshot.Keys, sshkeys.Key{ID: id, PublicKey: string(ssh.MarshalAuthorizedKey(public)), Label: id})
	}
	response, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, []byte{11})
	if err != nil || response[0] != 12 || binary.BigEndian.Uint32(response[1:5]) != 3 {
		t.Fatalf("list: %x %v", response, err)
	}
	for _, tc := range []struct {
		id        string
		flags     agent.SignatureFlags
		algorithm string
	}{{"ed", 0, ssh.KeyAlgoED25519}, {"rsa", agent.SignatureFlagRsaSha256, ssh.KeyAlgoRSASHA256}, {"rsa", agent.SignatureFlagRsaSha512, ssh.KeyAlgoRSASHA512}, {"ec", 0, ssh.KeyAlgoECDSA256}} {
		data := []byte("SSH node framing proof")
		request := append([]byte{13}, ssh.Marshal(struct {
			Key, Data []byte
			Flags     uint32
		}{a.signers[tc.id].PublicKey().Marshal(), data, uint32(tc.flags)})...)
		response, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, request)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct{ Signature []byte }
		if response[0] != 14 || ssh.Unmarshal(response[1:], &envelope) != nil {
			t.Fatal("invalid signature envelope")
		}
		var signature ssh.Signature
		if err := ssh.Unmarshal(envelope.Signature, &signature); err != nil {
			t.Fatal(err)
		}
		if signature.Format != tc.algorithm {
			t.Fatalf("flags lost: %q", signature.Format)
		}
		if err := a.signers[tc.id].PublicKey().Verify(data, &signature); err != nil {
			t.Fatal(err)
		}
	}
	calls := a.calls
	for _, request := range [][]byte{{17}, {13}, append([]byte{13}, ssh.Marshal(struct {
		Key, Data []byte
		Flags     uint32
	}{rsaSigner.PublicKey().Marshal(), []byte("SHA1"), 0})...)} {
		if _, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, request); err == nil {
			t.Fatal("unsupported request accepted")
		}
	}
	if a.calls != calls {
		t.Fatal("invalid request reached authority")
	}
	a.downgradeRSA = true
	downgrade := append([]byte{13}, ssh.Marshal(struct {
		Key, Data []byte
		Flags     uint32
	}{rsaSigner.PublicKey().Marshal(), []byte("reject downgrade"), uint32(agent.SignatureFlagRsaSha512)})...)
	if _, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, downgrade); err == nil {
		t.Fatal("hub silently downgraded RSA SHA-2 to SHA-1")
	}
	a.downgradeRSA = false
	delete(a.live, "ed")
	response, err = HandleSSHAgentRequest(t.Context(), a, "topic", a.application, []byte{11})
	if err != nil || binary.BigEndian.Uint32(response[1:5]) != 2 {
		t.Fatal("removal did not change identities on existing binding")
	}
	request := append([]byte{13}, ssh.Marshal(struct {
		Key, Data []byte
		Flags     uint32
	}{edSigner.PublicKey().Marshal(), []byte("after deletion"), 0})...)
	if _, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, request); err == nil {
		t.Fatal("deleted key signed from retained snapshot")
	}
	a.live["reimported"] = true
	a.signers["reimported"] = a.signers["ed"]
	if _, err := HandleSSHAgentRequest(t.Context(), a, "topic", a.application, request); err == nil {
		t.Fatal("reimport reactivated old immutable key id")
	}
}

func TestSSHLocalBindingNeverUpgradesAcrossPreparation(t *testing.T) {
	p := &sandboxPrep{generation: 7, status: prepPreparing}
	held := &topicSSH{preparation: p}
	n := &Node{prep: map[string]*sandboxPrep{"topic": p}, sshBindings: map[string]*topicSSH{"topic-g7": held}}
	if err := n.validateSSHBinding("topic", "topic-g7", held); err != nil {
		t.Fatal(err)
	}
	p.status = prepReady
	if err := n.validateSSHBinding("topic", "topic-g7", held); err != nil {
		t.Fatal(err)
	}
	n.prep["topic"] = &sandboxPrep{generation: 7, status: prepReady}
	if err := n.validateSSHBinding("topic", "topic-g7", held); err == nil {
		t.Fatal("same-generation replacement accepted old response")
	}
	n.prep["topic"] = p
	held.retired.Store(true)
	if err := n.validateSSHBinding("topic", "topic-g7", held); err == nil {
		t.Fatal("retained readiness revived retired authority")
	}
}

func TestSSHReconnectionOnlyReusesAppliedSnapshot(t *testing.T) {
	snapshot := sshkeys.Snapshot{Revision: 3, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()}
	applied := sshkeys.Application{Binding: sshkeys.Binding{OperationID: "original", Generation: 7, Epoch: 12, BootID: "boot", Revision: 3}, Snapshot: snapshot}
	state := sshkeys.TopicState{Epoch: 12, Applied: &applied}
	got, err := selectSSHApplication(state, 7, "original", true)
	if err != nil || got.Binding != applied.Binding || got.Snapshot.Revision != 3 {
		t.Fatalf("reconcile changed applied evidence: %+v %v", got, err)
	}
	state.Pending = &sshkeys.Application{Binding: sshkeys.Binding{OperationID: "restart", Generation: 7, Epoch: 13, Revision: 8}, Snapshot: sshkeys.Snapshot{Revision: 8, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()}}
	state.Epoch = 13
	if _, err := selectSSHApplication(state, 7, "restart", true); err == nil {
		t.Fatal("same-generation restart reactivated retired Applied or captured Pending")
	}
	got, err = selectSSHApplication(state, 7, "restart", false)
	if err != nil || got.Snapshot.Revision != 8 {
		t.Fatalf("accepted restart did not use its captured snapshot: %+v %v", got, err)
	}
	if _, err := selectSSHApplication(state, 7, "superseded", false); err == nil {
		t.Fatal("foreign operation accepted pending snapshot")
	}
	if _, err := selectSSHApplication(state, 8, "restart", false); err == nil {
		t.Fatal("foreign generation accepted pending snapshot")
	}
	state.Applied = nil
	if _, err := selectSSHApplication(state, 7, "restart", true); err == nil {
		t.Fatal("missing Applied degraded to new global/pending settings")
	}
}

func TestSSHOldCleanupCannotRetireReplacementBinding(t *testing.T) {
	old := &topicSSH{}
	replacement := &topicSSH{}
	n := &Node{sshBindings: map[string]*topicSSH{"topic-g7": replacement}}
	if err := n.retireSSHBinding(t.Context(), "topic-g7", old); err != nil {
		t.Fatal(err)
	}
	if replacement.retired.Load() || n.sshBindings["topic-g7"] != replacement {
		t.Fatal("old cleanup retired replacement binding")
	}
}

func TestSSHFailedPreparationRetiresEvenWhenVMReadinessIsRetained(t *testing.T) {
	p := &sandboxPrep{generation: 7, status: prepPreparing}
	p.fail = func(string) { p.status = prepReady }
	started := make(chan struct{})
	close(started)
	held := &topicSSH{preparation: p, started: started}
	identity := protocol.TopicResourceIdentity("topic", 7)
	n := &Node{prep: map[string]*sandboxPrep{"topic": p}, sshBindings: map[string]*topicSSH{identity: held}}
	n.failPrep("topic", p, "project setup failed after SSH application")
	if p.status != prepReady || !held.retired.Load() {
		t.Fatal("retained VM readiness restored failed preparation's SSH authority")
	}
	if err := n.validateSSHBinding("topic", identity, held); err == nil {
		t.Fatal("failed preparation could deliver a late signature")
	}
	n.finishSSHPreparation(t.Context(), "topic", p)
	if n.sshHeld(identity) {
		t.Fatal("failed preparation retained completed helper cleanup")
	}
}

// An unobserved FFI teardown is the out-of-reach failure at this unit boundary;
// T1's real-VM test covers known EOF, crash and process-exit outcomes.
type unknownSSHCleanup struct{ done chan struct{} }

func (b *unknownSSHCleanup) Done() <-chan struct{} { return b.done }
func (*unknownSSHCleanup) Wait() error             { return errors.New("lost runtime") }
func (*unknownSSHCleanup) Close() error {
	return &vm.RemoteCleanupUnknown{Cause: errors.New("lost exec exit")}
}

func TestSSHUnknownCleanupRetainsManifestUntilVMDeletion(t *testing.T) {
	started := make(chan struct{})
	close(started)
	held := &topicSSH{started: started, bridge: &unknownSSHCleanup{done: started}}
	identity := protocol.TopicResourceIdentity("topic", 7)
	n := &Node{sshBindings: map[string]*topicSSH{identity: held}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := n.retireSSH(ctx, identity); err == nil {
		t.Fatal("unknown cleanup reported success")
	}
	if !held.retired.Load() || !n.sshHeld(identity) {
		t.Fatal("unknown cleanup lost its resource accounting")
	}
	if n.sshVMsRemoved(protocol.TopicResources{Signing: []string{identity}, VMs: []string{protocol.SandboxResourceIdentity("foreign", 7)}}) {
		t.Fatal("foreign VM deletion cleared helper custody")
	}
	if !n.sshVMsRemoved(protocol.TopicResources{Signing: []string{identity}, VMs: []string{protocol.SandboxResourceIdentity("topic", 7)}}) || n.sshHeld(identity) {
		t.Fatal("confirmed VM deletion did not settle helper custody")
	}
}
