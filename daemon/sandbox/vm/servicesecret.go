package vm

import (
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// ServiceSecret is the explicit repo-service grant, shaped for the same wire
// substitution the clone rides: Create registers the per-repo PAT a second
// time, behind the guest's GITHUB_TOKEN placeholder, substituted only on
// traffic toward the catalog entry's inject domains. It is what turns the
// placeholder every guest already holds into a live credential for in-guest
// fetch, push and gh — and it exists only when the project's sandbox.yaml
// explicitly lists the service.
//
// The fields are unexported for the reason CloneSecret's are: once constructed,
// the PAT is readable by nothing outside this package.
type ServiceSecret struct {
	// token is the same per-repo PAT the clone secret carries. Only
	// createOptions reads it, to hand it to the runtime host-side.
	token string
	// envVar is the catalog entry's env name — the variable the runtime
	// injects into the guest holding the placeholder, and the one the durable
	// credential helper reads.
	envVar string
	// hosts are the catalog entry's inject domains, lowercased: the only
	// destinations substitution happens toward, and the egress the grant opens.
	hosts []string
	// placeholder is GuestGitHubTokenPlaceholder — fixed, not random like the
	// clone's, because GuestEnv already hands every guest terminal GH_TOKEN with
	// exactly this value, granted or not. The grant has the runtime inject
	// envVar holding the same string, and the wire substitutes the string
	// wherever it travels — so the GH_TOKEN a terminal already carries becomes
	// live along with it.
	placeholder string
	// requireTLS mirrors the clone secret's, which mirrored the repository
	// URL's scheme: the grant is the same credential toward the same service,
	// so it rides the same transport doctrine — https in production, plain
	// HTTP only for the vm suite's loopback fixture.
	requireTLS bool
}

// ServiceSecret shapes the clone credential and a granted catalog entry into
// the second wire-substituted secret Create registers. It hangs off the
// CloneSecret deliberately: the grant is the same PAT, so there is no way to
// construct one without the credential the clone already established.
func (s *CloneSecret) ServiceSecret(svc sandbox.StaticService) *ServiceSecret {
	placeholder := GuestGitHubTokenPlaceholder
	if svc.Env == "GITLAB_TOKEN" {
		placeholder = GuestGitLabTokenPlaceholder
	}
	hosts := make([]string, 0, len(svc.Inject))
	for _, in := range svc.Inject {
		hosts = append(hosts, strings.ToLower(in.Domain))
	}
	return &ServiceSecret{
		token:       s.token,
		envVar:      svc.Env,
		hosts:       hosts,
		placeholder: placeholder,
		requireTLS:  s.requireTLS,
	}
}

// String keeps the PAT out of anything that formats the secret, exactly as
// CloneSecret.String does and for the same reason. Value receiver, so the
// redaction holds for a dereferenced secret too.
func (s ServiceSecret) String() string {
	return fmt.Sprintf("ServiceSecret{env: %s, hosts: %s, token: REDACTED}",
		s.envVar, strings.Join(s.hosts, " "))
}

// GoString covers %#v with the same redaction as String.
func (s ServiceSecret) GoString() string { return s.String() }
