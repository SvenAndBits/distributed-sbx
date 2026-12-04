package node

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestAdhocSandboxGuestHomePlacement(t *testing.T) {
	t.Parallel()
	for _, reaim := range []func(string, string, string) (string, string){reaimed, rehomed} {
		root, file := reaim("", "", "")
		if root != "." || file != "." {
			t.Fatalf("empty file root = (%q, %q), want guest home", root, file)
		}
		root, file = reaim("/home/guest", "/home/guest/file", "")
		if root != "/home/guest" || file != "/home/guest/file" {
			t.Fatalf("reported guest paths changed: (%q, %q)", root, file)
		}
	}
}

func TestAdhocSandboxLaunchEnvironmentReadsNoHostFiles(t *testing.T) {
	t.Parallel()
	n := &Node{prep: map[string]*sandboxPrep{"adhoc": {}}}
	stamp := &protocol.EffectiveSandboxConfig{YAML: []byte(`
env:
  vars: {ADMIN_TOPIC: enabled}
  files: [{path: missing/environment}]
`)}
	env, err := n.guestEnvFromStamp("adhoc", "", stamp)
	if err != nil || env["ADMIN_TOPIC"] != "enabled" {
		t.Fatalf("ad-hoc launch environment = %v, %v", env, err)
	}
}

func TestAdhocSandboxProvenanceDoesNotReadTheNodesCheckout(t *testing.T) {
	t.Parallel()
	n := &Node{}
	p := &sandboxPrep{effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "adhoc-config"}}
	provenance := n.stampedProvenance(t.Context(), "adhoc", "", p)
	if provenance.HostCommit != "" || provenance.RuntimeConfigHash != "adhoc-config" {
		t.Fatalf("ad-hoc provenance included a host checkout: %+v", provenance)
	}
}
