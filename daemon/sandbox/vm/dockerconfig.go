package vm

import "github.com/SvenAndBits/distributed-sbx/v2/vault"

// The guest Docker CLI's own configuration, for the registries the operator
// approved this topic's guest to pull from.
//
// The CLI resolves a `credHelpers` entry by execing `docker-credential-<value>`
// off the PATH, so the entry is a host mapped to this release's helper name and
// the link beside the vault command is what makes the name resolve. There is
// nothing else in the document: no auths, no stored credential, nothing an
// image or a project put there that this takes over.

// dockerConfigPath is where the Docker CLI reads its configuration, in the home
// of whichever user the image runs as. Root's copy is deliberately left alone:
// harnesses and terminals run as the image user, and an entry in root's config
// would be an authority nothing here needs.
const dockerConfigPath = "~/.docker/config.json"

// dockerCredentialHelper is the `credHelpers` value naming this release's
// helper, which the CLI turns into the binary guestDockerCredentialCommand
// links onto the PATH.
const dockerCredentialHelper = "distributed"

// mergeDockerCredentialHelpers points the guest's Docker CLI at our helper for
// each approved host, and takes our entry away again from every host that is no
// longer approved — so a withdrawn approval stops being configured rather than
// leaving a helper the node will refuse to answer.
//
// On an approved host the approval is authoritative: our entry replaces
// whatever helper the image or the project configured there, because the
// operator said this topic's guest pulls from that host through us. Elsewhere
// somebody else's entry is left alone — only our own is removed — since taking
// it away would be this release quietly claiming a registry it was not given.
func mergeDockerCredentialHelpers(document map[string]any, hosts []string) {
	helpers, _ := document["credHelpers"].(map[string]any)
	if helpers == nil {
		helpers = map[string]any{}
	}
	approved := make(map[string]struct{}, len(hosts))
	for _, host := range hosts {
		// The CLI looks an entry up under the name it resolved the reference to,
		// which for Docker Hub is one of several and never the one the approval
		// is written under — so every name of an approved registry gets an entry.
		for _, name := range vault.RegistryHostNames(host) {
			approved[name] = struct{}{}
		}
	}
	for host, helper := range helpers {
		if _, keep := approved[host]; !keep && helper == dockerCredentialHelper {
			delete(helpers, host)
		}
	}
	for host := range approved {
		helpers[host] = dockerCredentialHelper
	}
	if len(helpers) == 0 {
		// An empty object would be this release leaving a mark on a document it
		// has nothing to say about any more.
		delete(document, "credHelpers")
		return
	}
	document["credHelpers"] = helpers
}
