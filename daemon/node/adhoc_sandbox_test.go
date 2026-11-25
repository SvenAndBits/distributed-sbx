package node_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

func TestAdhocSandboxLifecyclePreparesAndRestartsWithoutAHostCheckout(t *testing.T) {
	t.Parallel()
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), func(context.Context, string) (node.CloneCredential, error) {
		t.Error("ad-hoc sandbox requested a repository credential")
		return node.CloneCredential{}, nil
	}, registryFor("dckr_pat_test"))
	sink := &lifecycleSink{}
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(store, sink.announce)
	preparedMarks(t, n)
	sandboxStores(t, n)

	// These required paths do not exist. Even a malformed stamp must never
	// resolve checkout-relative declarations against the node's working directory.
	stamp := &protocol.EffectiveSandboxConfig{YAML: []byte(`
image: example.org/admin:latest
build:
  dockerfile: missing/Dockerfile
host:
  expose: [missing/host-file]
env:
  vars: {ADMIN_TOPIC: enabled}
  files: [{path: missing/environment}]
secrets:
  sources: [missing/secrets]
docker:
  cache:
    compose: [{file: missing/compose.yaml}]
`), RuntimeConfigHash: "adhoc-config"}
	for i, kind := range []protocol.OperationKind{protocol.OperationPrepare, protocol.OperationRestart} {
		command := protocol.LifecycleCommand{
			TopicID: "tpc_adhoc", OperationID: "opn_" + string(kind), Kind: kind,
			Generation: 1, Revision: uint64(i + 1), ImageTag: testImageTag,
			ProfileHash: "adhoc", EffectiveSandboxConfig: stamp,
			// The topic's MCP setting reaches the guest preparation as the
			// lifecycle command carries it: on for the prepare, off for the restart.
			MCP: kind == protocol.OperationPrepare,
		}
		if err := n.AcceptLifecycleCommand(command); err != nil {
			t.Fatalf("accept %s without project or directory: %v", kind, err)
		}
		report := awaitTerminalLifecycleReport(t, sink)
		if report.Status != protocol.OperationSucceeded {
			t.Fatalf("%s: %+v", kind, report)
		}
		if token := <-fake.tokens; token != "" {
			t.Fatalf("ad-hoc clone token = %q", token)
		}
		if service := <-fake.statics; service != nil {
			t.Fatalf("ad-hoc repository grant = %+v", service)
		}
		if secrets := <-fake.secrets; len(secrets) != 0 {
			t.Fatalf("ad-hoc host secrets = %+v", secrets)
		}
		if hubMCP := <-fake.hubMCP; hubMCP != command.MCP {
			t.Fatalf("%s hub MCP = %t, want %t", kind, hubMCP, command.MCP)
		}
	}
}
