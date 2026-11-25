package vm

import (
	"fmt"
	"strings"
)

// LayerMount is where the /opt/distributed additive layer is mounted in the
// guest: a raw filesystem image, built at the node's build time and attached as
// a read-only block device, carrying what distributed-sbx adds to a base image and
// nothing more.
//
// It is a mount rather than a copy so the agent — guest root — cannot replace
// the binary its own attention reports run through: the guest's own kernel
// refuses the write, and a copy the guest owned would be its to chmod. It is an
// image rather than a share of a host directory because the bytes are decided
// once, by the package, so there is no host-side tree for a running node to
// have written into.
const LayerMount = "/opt/distributed"

// LayerBinary is the guest Linux build of distributed-node inside the layer,
// providing stats, the relay proxy and the other guest helper verbs.
const LayerBinary = LayerMount + "/bin/distributed-node"

// LayerMCP is the shared hub-control stdio server for every sandbox harness.
const LayerMCP = LayerMount + "/bin/distributed-mcp"

// LayerBrowser forwards launch requests from the guest to the operator's hub.
const LayerBrowser = LayerMount + "/bin/distributed-browser"

// LayerVault is the cloud credential CLI on the read-only guest layer.
const LayerVault = LayerMount + "/bin/distributed-vault"

// LayerDockerCredential is Docker's credential helper for guest pulls from
// approved registry mappings. The filename is Docker's to choose — a
// `credHelpers` entry naming `distributed` execs exactly this off the PATH —
// so it is a binary of its own rather than a verb of the vault CLI beside it.
const LayerDockerCredential = LayerMount + "/bin/docker-credential-distributed"

// requiredTools is the userland the strict image contract insists a base image
// provides. distributed-sbx's additive layer goes on top of this; it never installs
// it.
//
//   - sh: every setup command runs through /bin/sh, and so does this very probe.
//   - git and gh: the repository service the whole feature is built on — the
//     clone rides git, and an agent that cannot open a pull request has done
//     half a job.
//
// A missing git or gh fails preparation at PhaseChecking with the contract's
// specific message. A missing sh is the one that cannot be named that way — the
// probe itself runs through the guest shell, so its absence surfaces as the
// probe's own infra error instead. Either way preparation fails loudly at
// PhaseChecking, and nothing is auto-installed or silently accommodated.
var requiredTools = []string{"sh", "git", "gh"}

// checkRequirements reports which required tools the image is missing, given a
// probe that answers whether one is on the guest's PATH. It names every absent
// tool at once rather than the first, so an operator fixing an image fixes it in
// one pass rather than one round trip per tool.
func checkRequirements(present func(tool string) bool) error {
	var missing []string
	for _, tool := range requiredTools {
		if !present(tool) {
			missing = append(missing, "`"+tool+"`")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("base image is missing %s on PATH", strings.Join(missing, ", "))
}

// checkDeclaredHarnesses holds a custom image to its own declaration: every
// harness the project's sandbox.yaml names must have its executable on the
// guest's PATH, or the declaration is a lie an operator would only discover
// when starting it. Same shape as checkRequirements — every absent one named at once —
// and an empty declaration checks nothing, because the default image's
// contents are the release's to guarantee, not this probe's.
func checkDeclaredHarnesses(
	declared []string, binaryOf func(name string) (string, bool), present func(tool string) bool,
) error {
	var missing []string
	for _, name := range declared {
		binary, known := binaryOf(name)
		if !known {
			// The config validated the name against the shipped list before
			// any VM existed; a name without an adapter here is a release
			// whose two lists disagree, and that is its own loud finding.
			return fmt.Errorf("declared harness %q has no adapter in this release", name)
		}
		if !present(binary) {
			missing = append(missing, fmt.Sprintf("`%s` (for the declared %s harness)", binary, name))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the image does not carry what it declares: missing %s on PATH",
		strings.Join(missing, ", "))
}
