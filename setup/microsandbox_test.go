package setup_test

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The node's Go SDK and the runtime it boots come from one fork release: the
// FFI the SDK is compiled against and the msb it spawns must share an ABI. So
// the go.mod replacement names the same tag the runtime tarballs are fetched
// from, and a bump that moves one without the other fails here.
func TestGoModReplacesTheSDKWithTheRuntimeTag(t *testing.T) {
	const sdk = "github.com/superradcompany/microsandbox/sdk/go"
	const fork = "github.com/gitii-labs/microsandbox/sdk/go"

	data, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatal(err)
	}

	baseVersion, _, _ := strings.Cut(setup.MicrosandboxRuntimeTag, "-gitii.")
	var requirementFound bool
	for _, r := range mod.Require {
		if r.Mod.Path != sdk {
			continue
		}
		requirementFound = true
		if r.Mod.Version != baseVersion {
			t.Errorf("go.mod requires %s@%s, want runtime base %s", sdk, r.Mod.Version, baseVersion)
		}
	}
	if !requirementFound {
		t.Errorf("go.mod has no requirement for %s", sdk)
	}

	var found bool
	for _, r := range mod.Replace {
		if r.Old.Path != sdk {
			continue
		}
		found = true
		if r.New.Path != fork {
			t.Errorf("go.mod replaces %s with %s, want %s", sdk, r.New.Path, fork)
		}
		if r.New.Version != setup.MicrosandboxRuntimeTag {
			t.Errorf("go.mod replaces %s with %s@%s, want %s (setup.MicrosandboxRuntimeTag)",
				sdk, r.New.Path, r.New.Version, setup.MicrosandboxRuntimeTag)
		}
	}
	if !found {
		t.Fatalf("go.mod has no replace for %s", sdk)
	}
}
