package vault

import (
	"fmt"
	"strconv"
	"strings"
)

// NormalizeNetworkRule uses the firewall's destination grammar and default port.
func NormalizeNetworkRule(rule string) (string, error) {
	parsed, err := ParseNetworkRule(rule)
	if err != nil {
		return "", err
	}
	return parsed.host + ":" + parsed.port, nil
}

// NetworkRule is a validated destination. Its zero value matches nothing.
type NetworkRule struct{ host, port string }

func ParseNetworkRule(rule string) (NetworkRule, error) {
	if err := ValidateDestination(rule); err != nil {
		return NetworkRule{}, err
	}
	host, port := SplitDestination(strings.ToLower(rule))
	if port == "" {
		port = "443"
	}
	n, _ := strconv.Atoi(port) // ValidateDestination already checked the port.
	return NetworkRule{host: host, port: strconv.Itoa(n)}, nil
}

// NetworkRuleCovers answers containment, including leading-dot suffix rules.
func NetworkRuleCovers(rule, target string) bool {
	parsed, err := ParseNetworkRule(rule)
	if err != nil {
		// Untrusted declarations never match.
		return false
	}
	wanted, err := ParseNetworkRule(target)
	if err != nil {
		// Incomplete runtime evidence never matches.
		return false
	}
	return parsed.Covers(wanted)
}

func (r NetworkRule) Covers(target NetworkRule) bool {
	if r.host == "" || target.host == "" || r.port != target.port {
		// Invalid or missing hostname evidence cannot match a declaration.
		return false
	}
	if strings.HasPrefix(r.host, ".") {
		return strings.TrimPrefix(target.host, ".") == r.host[1:] || strings.HasSuffix(target.host, r.host)
	}
	return r.host == target.host
}

func (r NetworkRule) Overlaps(other NetworkRule) bool {
	return r.Covers(other) || other.Covers(r)
}

// NetworkRulesOverlap is true when two declarations permit any common destination.
func NetworkRulesOverlap(a, b string) bool {
	left, err := ParseNetworkRule(a)
	if err != nil {
		return false
	} // Untrusted declarations never overlap.
	right, err := ParseNetworkRule(b)
	if err != nil {
		return false
	}
	return left.Overlaps(right)
}

// NetworkDestination is the runtime's evidence, shared by allow and silence.
type NetworkDestination struct {
	Direction string
	Protocol  string
	PeerKind  string
	Peer      string
	Port      string
	Hostname  string
}

// NetworkRule returns an exact actionable hostname, never an IP or UDP rule.
func (d NetworkDestination) NetworkRule() (string, string) {
	rule, reason := d.networkEvidence()
	if reason != "" {
		return "", reason
	}
	if _, err := ParseNetworkRule(rule); err != nil {
		return "", "No valid hostname and port were observed."
	}
	return rule, ""
}

// ParsedNetworkRule validates a destination once for repeated classification.
func (d NetworkDestination) ParsedNetworkRule() NetworkRule {
	rule, reason := d.networkEvidence()
	if reason != "" {
		return NetworkRule{}
	} // Evidence cannot authorize a hostname rule.
	parsed, err := ParseNetworkRule(rule)
	if err != nil {
		return NetworkRule{}
	} // Malformed evidence matches nothing.
	return parsed
}

func (d NetworkDestination) networkEvidence() (string, string) {
	if d.Direction == "" || d.Protocol == "" || d.PeerKind == "" {
		return "", "This older denial has no source evidence, so it cannot be allowed safely."
	}
	if d.Direction != "egress" {
		return "", "Only egress denials can become outbound allow rules."
	}
	if d.Protocol != "tcp" {
		return "", fmt.Sprintf("No %s allow rule is available.", strings.ToUpper(d.Protocol))
	}
	host := d.Hostname
	if host == "" && d.PeerKind == "domain" {
		host = d.Peer
	}
	if host == "" {
		if d.PeerKind == "address" {
			return "", "No hostname was observed, so no safe allow rule can be created."
		}
		return "", fmt.Sprintf("No allow rule is available for %s evidence.", d.PeerKind)
	}
	if strings.HasPrefix(host, ".") {
		return "", "No exact hostname was observed."
	}
	if d.Port != "" {
		host += ":" + d.Port
	}
	return host, ""
}
