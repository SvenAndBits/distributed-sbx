package node_test

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestLifecycleCustodyNeverPersistsRelayCredentials(t *testing.T) {
	n := nodeWith(t, node.Config{})
	n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	ledger := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "custody")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(ledger, sink.announce)
	ca, err := relayca.New("relay.example", "guest", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue("t0123456789abcdef", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	private := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	checkout := sandboxedCheckout(t)
	command := protocol.LifecycleCommand{
		TopicID: "tpc_0123456789abcdef", OperationID: "op_transient", Kind: protocol.OperationPrepare,
		Generation: 1, Revision: 1, Project: testProject("acme/api"), Repo: "acme/api", Dir: checkout,
		ImageTag: testImageTag, EffectiveSandboxConfig: testSandboxStamp(t, checkout),
		RelayTLS: &protocol.RelayGuestTLS{CA: string(ca.CertificatePEM), Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})), PrivateKey: private, ExpiresAt: leaf.Leaf.NotAfter.Format(time.RFC3339Nano)},
	}
	// Custody is recorded before execution, and durably completed after it,
	// while real key material travels through the shared path.
	if err := n.AcceptLifecycleCommand(command); err != nil {
		t.Fatal(err)
	}
	awaitTerminalLifecycleReport(t, sink)
	data, err := os.ReadFile(filepath.Join(ledger.Dir, command.TopicID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), command.OperationID) || strings.Contains(string(data), "privateKey") || strings.Contains(string(data), private) {
		t.Fatal("custody is absent or contains transient relay credentials")
	}
}
