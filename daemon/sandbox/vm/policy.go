package vm

import (
	"net"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// defaultAllowPort is the port an allowlist entry means when it names none.
// The allowlist is a list of hostnames a VM may reach, and reaching one means
// HTTPS.
const defaultAllowPort = "443"

// splitAllow separates a `network.allow` entry into the destination the
// firewall matches on and the port it applies to.
//
// The reading of the entry is the config package's own, so a firewall rule and
// the validation error an operator gets can never disagree about where the host
// ends. The leading dot of a suffix entry is kept — the runtime reads it as a
// suffix match, which is what the config file means by it.
func splitAllow(entry string) (destination, port string) {
	destination, port = sandbox.SplitHost(entry)
	if port == "" {
		port = defaultAllowPort
	}
	return destination, port
}

// RuntimeHostAlias is the hostname the runtime's own DNS answers with the
// sandbox gateway, landing the connection on the host machine's loopback.
// Substitution treats it as a provable destination the way a DNS-resolved
// hostname is, so a secret may be declared toward it; the firewall cannot,
// which is what egressDestination below is for. Here rather than beside the
// clone secret that used to be its only reader, because what the alias means to
// this package is now a policy fact.
const RuntimeHostAlias = "host.microsandbox.internal"

// hostGroup is the runtime's destination group the alias becomes: the
// per-sandbox gateway addresses, matched as addresses and never as a name.
const hostGroup = "host"

// egressDestination is the network-policy entry a declared destination becomes.
// Every hostname is itself, lowercased so two spellings of one destination are
// one rule; the runtime's own host alias becomes the policy's "host" group,
// port intact.
//
// The alias is the exception because the runtime synthesizes its DNS answer
// without recording a binding, so a domain rule naming it matches nothing, ever
// — a route declared and silently never opened. Substitution is unaffected: it
// matches the alias by name, which is why the alias stays legal wherever a
// destination is declared and only the firewall side is rewritten.
//
// Applied once, in addNetworkAllow. It used to live inside NewCloneSecret,
// which is how the paths came to disagree: a repository on the alias got its
// route, and a project secret, an inject domain or a `network.allow` line
// naming the same place got a rule that never fired.
func egressDestination(entry string) string {
	entry = strings.ToLower(entry)
	host, port := sandbox.SplitHost(entry)
	if host != RuntimeHostAlias {
		return entry
	}
	if port == "" {
		return hostGroup
	}
	return hostGroup + ":" + port
}

// interceptClaim is one destination a registered secret may be substituted
// into: an exact hostname, or the subdomains a leading-dot entry stands for.
//
// Interception exists for that substitution and for the trace capture, and for
// nothing else. The firewall decides an allowed destination from the runtime's
// own DNS bindings, before the proxy reads an SNI at all, so a connection the
// proxy splices is exactly as allowed or denied as one it terminates. What
// terminating costs is every client inside the VM that carries a trust store
// of its own: a `docker build` step, whose container holds the base image's
// roots and never the guest's, a Go or Rust binary with roots compiled in, a
// JVM. Each of those is handed the runtime's certificate and refuses it.
//
// So a destination no secret can be substituted into is bypassed. The claim
// side is deliberately wide — anything a registered secret could match,
// including a suffix that overlaps the entry in either direction, stays
// intercepted — because a secret that is not substituted is a request that
// fails authentication with nothing on the wire to say why.
type interceptClaim struct {
	name   string
	suffix bool
}

// claimOf reads one declared destination as a claim. The port goes: the proxy
// matches a name. Both spellings of a suffix — the config file's
// `.example.com` and the runtime's own `*.example.com` — are one claim.
func claimOf(destination string) (interceptClaim, bool) {
	host, _ := sandbox.SplitHost(strings.ToLower(strings.TrimSpace(destination)))
	if suffix, cut := strings.CutPrefix(host, "*."); cut {
		host = suffix
	} else if suffix, cut := strings.CutPrefix(host, "."); cut {
		host = suffix
	} else if host != "" {
		return interceptClaim{name: host}, true
	}
	if host == "" {
		return interceptClaim{}, false
	}
	return interceptClaim{name: host, suffix: true}, true
}

// touches reports whether this claim could reach any name the target stands
// for. Equality counts on both sides of a suffix, and on one of them it has to:
// the runtime reads `*.example.com` as matching the bare `example.com` as well,
// so a bare claim that left `*.example.com` bypassed would splice a connection
// the secret travels on. The other direction is the product's own reading —
// `.example.com` is the domain and its subdomains everywhere else here — and a
// claim wider than the substitution turns out to be costs one intercepted
// host.
func (c interceptClaim) touches(target interceptClaim) bool {
	switch {
	case !c.suffix && !target.suffix:
		return c.name == target.name
	case !c.suffix:
		return under(c.name, target.name)
	case !target.suffix:
		return under(target.name, c.name)
	default:
		return under(c.name, target.name) || under(target.name, c.name)
	}
}

// under reports whether name is root itself or one of its subdomains.
func under(name, root string) bool {
	return name == root || strings.HasSuffix(name, "."+root)
}

// tlsBypass is the declared destinations, in the runtime's pattern form, that
// no claim can be substituted into. A suffix entry yields both patterns the
// runtime needs — the bare domain and `*.domain` — and each is dropped on its
// own, so a secret bound to one subdomain leaves the rest bypassed.
//
// The names are the ones addNetworkAllow recorded: lowercased, portless, the
// leading dot of a suffix intact, and the runtime's host alias still itself
// rather than the group its rule became. The proxy matches an SNI, so the
// alias is a name there like any other; an address literal is not, and no
// handshake can carry one, so it contributes nothing.
func tlsBypass(declared []string, claims []interceptClaim) []string {
	claimed := func(target interceptClaim) bool {
		return slices.ContainsFunc(claims, func(claim interceptClaim) bool { return claim.touches(target) })
	}
	seen := map[string]struct{}{}
	var bypass []string
	add := func(pattern string) {
		if _, dup := seen[pattern]; dup {
			return
		}
		seen[pattern] = struct{}{}
		bypass = append(bypass, pattern)
	}
	for _, destination := range declared {
		name := strings.TrimPrefix(destination, ".")
		if name == "" || net.ParseIP(name) != nil {
			continue
		}
		if !claimed(interceptClaim{name: name}) {
			add(name)
		}
		if strings.HasPrefix(destination, ".") && !claimed(interceptClaim{name: name, suffix: true}) {
			add("*." + name)
		}
	}
	slices.Sort(bypass)
	return bypass
}
