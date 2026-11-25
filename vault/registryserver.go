package vault

import (
	"fmt"
	"slices"
	"strings"
)

// DockerHubHost is the one authority every name of Docker Hub collapses to,
// and the only one an approval, a credential or a mapping is filed under.
const DockerHubHost = "docker.io"

// dockerHubAliases are the other names of the one registry an approval calls
// `docker.io`. An image reference states that authority and the node's build
// path looks a credential up under it, while the Docker CLI asks its credential
// helper under the endpoint it actually talks to — so the names collapse before
// anything resolves a grant, or `docker.io` mappings would answer nothing.
var dockerHubAliases = []string{"index.docker.io", "registry-1.docker.io", "registry.hub.docker.com"}

// CanonicalRegistryHost collapses every name of Docker Hub, with or without the
// implicit HTTPS port, onto DockerHubHost, and returns any other authority
// unchanged. It takes an authority — a host with an optional port, no scheme
// and no path — and is the one rule both sides of every registry lookup apply:
// the mapping or grant a host is stored under, and the host a pull asks for.
func CanonicalRegistryHost(authority string) string {
	host, port := SplitDestination(strings.ToLower(authority))
	if port != "" && strings.TrimLeft(port, "0") != "443" {
		return authority
	}
	if host != DockerHubHost && !slices.Contains(dockerHubAliases, host) {
		return authority
	}
	return DockerHubHost
}

// RegistryHostNames returns every authority that names the same registry as
// host, canonical spelling first. A grant, a credential or a `credHelpers`
// entry written before the names collapsed is still stored under one of the
// others, and the Docker CLI asks for Hub under a name of its own choosing.
func RegistryHostNames(host string) []string {
	canonical := CanonicalRegistryHost(host)
	if canonical != DockerHubHost {
		return []string{canonical}
	}
	return append([]string{DockerHubHost}, dockerHubAliases...)
}

// CanonicalRegistryServer turns what the Docker CLI hands a credential helper
// on stdin — a bare host, a host and port, or a full endpoint URL such as
// `https://index.docker.io/v1/` — into the exact authority a build grant is
// approved under. It is the guest half of the rule the node's build path
// applies with ExactGrantHost, so one mapping answers both.
func CanonicalRegistryServer(server string) (string, error) {
	authority := strings.TrimSpace(server)
	if scheme, rest, found := strings.Cut(authority, "://"); found {
		if scheme != "http" && scheme != "https" {
			return "", fmt.Errorf("registry server %q names no HTTP(S) endpoint", server)
		}
		authority = rest
	}
	authority, _, _ = strings.Cut(authority, "/")
	return ExactGrantHost(authority)
}
