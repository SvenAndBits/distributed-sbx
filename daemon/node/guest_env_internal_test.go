package node

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A project declaring two injections, so the environment can be read against a
// VM that holds one of them.
const twoInjectionCheckout = `
secrets:
  allow:
    NPM_TOKEN: [europe-npm.pkg.dev]
    MAVEN_TOKEN: [europe-maven.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
    - name: MAVEN_TOKEN
      gcp:
        serviceAccount: maven-reader@artifacts-home.iam.gserviceaccount.com
`

func injectionCheckout(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// TestAGuestEnvironmentHasAVariablePerRegisteredInjection: which injections a
// terminal sees is a fact about the VM it runs in, not about the hub's current
// approvals — so it is read from this node, and a hub that cannot be reached
// changes nothing. A name approved after the boot has no value in the running
// VM, and a name a sweep has taken off it no longer has one, so neither gets a
// placeholder standing for nothing.
func TestAGuestEnvironmentHasAVariablePerRegisteredInjection(t *testing.T) {
	t.Parallel()

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	checkout := injectionCheckout(t)

	for _, tc := range []struct {
		name string
		prep *sandboxPrep
		want []string
		gone []string
	}{
		{
			// The boot registered one of the two: the other was not selected,
			// or was selected after this VM booted. Either way it is not in it.
			name: "one registered",
			prep: &sandboxPrep{
				effective:     &protocol.EffectiveSandboxConfig{YAML: []byte(twoInjectionCheckout)},
				status:        prepReady,
				mintedRead:    true,
				mintedSecrets: map[string]mintedSecret{"NPM_TOKEN": {}},
			},
			want: []string{"NPM_TOKEN"},
			gone: []string{"MAVEN_TOKEN"},
		},
		{
			// A sweep withdrew the last one it held: new terminals stop getting
			// a variable for it.
			name: "swept away",
			prep: &sandboxPrep{status: prepReady, effective: &protocol.EffectiveSandboxConfig{YAML: []byte(twoInjectionCheckout)}, mintedRead: true, mintedSecrets: map[string]mintedSecret{}},
			gone: []string{"NPM_TOKEN", "MAVEN_TOKEN"},
		},
		{
			// A VM this node has not read the approvals for yet holds whatever
			// its boot registered, and a boot from before the record registered
			// every declared name.
			name: "not yet read",
			prep: &sandboxPrep{status: prepReady, effective: &protocol.EffectiveSandboxConfig{YAML: []byte(twoInjectionCheckout)}},
			want: []string{"NPM_TOKEN", "MAVEN_TOKEN"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := &Node{prep: map[string]*sandboxPrep{"tpc_env": tc.prep}}
			n.UseSandbox(nil, catalog, nil, nil)
			// No hub wired at all: the environment is this node's to compose.
			env, err := n.topicGuestEnv("tpc_env", checkout)
			if err != nil {
				t.Fatalf("compose the guest environment: %v", err)
			}
			for _, name := range tc.want {
				if env[name] == "" {
					t.Errorf("%s has no placeholder in %v", name, env)
				}
			}
			for _, name := range tc.gone {
				if _, set := env[name]; set {
					t.Errorf("%s has a variable for an injection this VM does not hold", name)
				}
			}
		})
	}
}

// A topic without a hub stamp cannot infer its environment from a checkout.
func TestAGuestEnvironmentWithoutAPreparationIsRefused(t *testing.T) {
	t.Parallel()

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{prep: map[string]*sandboxPrep{}}
	n.UseSandbox(nil, catalog, nil, nil)
	if _, err := n.topicGuestEnv("tpc_absent", injectionCheckout(t)); err == nil {
		t.Fatal("topic without a hub stamp supplied an environment")
	}
}
