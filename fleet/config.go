// Package fleet builds public-only configuration for ordinary OpenSSH clients.
// Fleet private keys and authentication decisions belong to hubd.
package fleet

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

const (
	maxIdentifierBytes = 128
	maxHostnameBytes   = 253
	maxDNSLabelBytes   = 63
	agentNameBytes     = 16
)

// Target contains public connection and discovery facts for a shared machine.
// ID determines the stable alias; renaming a machine does not retarget that alias.
type Target struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases"`
	Description string   `json:"description"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Account     string   `json:"account"`
	PublicKey   string   `json:"publicKey"`
	HostKey     string   `json:"hostKey"`
}

// SameSSHConfig compares the fields used for SSH publication on host and guest.
// Discovery labels do not require a new public generation or listener changes.
func SameSSHConfig(a, b []Target) bool {
	return slices.EqualFunc(a, b, func(a, b Target) bool {
		return a.ID == b.ID && a.Name == b.Name && a.Host == b.Host && a.Port == b.Port && a.Account == b.Account && a.PublicKey == b.PublicKey && a.HostKey == b.HostKey
	})
}

// Files is a complete public generation. Callers publish all files together before
// returning the corresponding discovery entries, and retire previous generations.
// The returned paths are relative to the supplied managed directory.
func Files(directory, agentDirectory string, targets []Target) (map[string]string, error) {
	// These local paths become OpenSSH configuration, not shell commands. Percent
	// and dollar expansions must not redirect identities or agent/known-host paths.
	for _, value := range []string{directory, agentDirectory} {
		if !filepath.IsAbs(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.ContainsAny(value, "%$") {
			return nil, errors.New("fleet configuration paths must be absolute and contain no control characters or expansions")
		}
	}
	files := make(map[string]string)
	var config, hosts strings.Builder
	seen := make(map[string]bool)
	for _, target := range targets {
		// IDs are used as path components and Host patterns; reject syntax that
		// could escape the managed directory or match a different target.
		if !validID(target.ID) || seen[target.ID] {
			return nil, errors.New("fleet target IDs must be unique ASCII identifiers")
		}
		seen[target.ID] = true
		if err := ValidateEndpoint(target.Host, target.Port); err != nil {
			return nil, err
		}
		if err := ValidateAccount(target.Account); err != nil {
			return nil, err
		}
		identity, err := sshkeys.PublicKey(target.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("fleet public identity: %w", err)
		}
		host, err := sshkeys.PublicKey(target.HostKey)
		if err != nil {
			return nil, fmt.Errorf("fleet host identity: %w", err)
		}
		alias := Alias(target.ID)
		identityName := target.ID + ".pub"
		files[identityName] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(identity))) + "\n"
		fmt.Fprintf(&hosts, "%s %s\n", alias, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(host))))
		fmt.Fprintf(&config, "Host %s\n  HostName %s\n  Port %d\n  User %s\n  IdentityAgent %s\n  IdentityFile %s\n  HostKeyAlias %s\n  HostKeyAlgorithms %s\n  PubkeyAuthentication yes\n", alias, target.Host, target.Port, target.Account, quote(TargetAgentPath(agentDirectory, target.ID)), quote(filepath.Join(directory, identityName)), alias, hostAlgorithms(host.Type()))
	}
	// Specific stanzas precede defaults because OpenSSH takes the first value.
	// Unknown aliases receive no signing agent or ambient authentication fallback.
	// Restrict the authentication method list without optional build-specific
	// directives such as GSSAPIAuthentication, which unsupported builds warn about.
	fmt.Fprintf(&config, "Host *\n  IdentityAgent none\n  IdentityFile none\n  PubkeyAuthentication no\n  PreferredAuthentications publickey\n  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  GlobalKnownHostsFile /dev/null\n  KnownHostsCommand none\n  StrictHostKeyChecking yes\n  VerifyHostKeyDNS no\n  UpdateHostKeys no\n  NoHostAuthenticationForLocalhost no\n  PasswordAuthentication no\n  KbdInteractiveAuthentication no\n  HostbasedAuthentication no\n  BatchMode yes\n  ForwardAgent no\n  ForwardX11 no\n  ClearAllForwardings yes\n  ProxyCommand none\n  ProxyJump none\n", quote(filepath.Join(directory, "known_hosts")))
	files["ssh_config"] = config.String()
	files["known_hosts"] = hosts.String()
	return files, nil
}

// Alias is stable across display-name changes and is not a DNS name.
func Alias(id string) string { return "fleet-" + id }

// TargetAgentPath disambiguates machines sharing the same credential. The
// standard agent sign packet contains a key, but no machine selector.
func TargetAgentPath(directory, id string) string {
	// Unix socket paths are limited to 104 bytes on macOS. A deterministic
	// 128-bit name leaves space for the OS's per-user temporary directory.
	digest := sha256.Sum256([]byte(id))
	return filepath.Join(directory, base64.RawURLEncoding.EncodeToString(digest[:agentNameBytes])+".sock")
}

// ValidateEndpoint accepts an exact DNS name or unscoped IP, never a runtime
// destination group, wildcard, suffix rule, CIDR or combined host:port string.
func ValidateEndpoint(host string, port int) error {
	// The caller's port is written as a single TCP rule and SSH Port directive.
	if port < 1 || port > 65535 {
		return errors.New("fleet SSH port must be between 1 and 65535")
	}
	if address, err := netip.ParseAddr(host); err == nil {
		// Runtime address rules cannot route interface-scoped IPv6 destinations.
		if address.Zone() != "" {
			return errors.New("fleet SSH host must not contain an IPv6 interface zone")
		}
		return nil
	}
	// Malformed dotted numeric IPs must not turn into DNS rules after parsing fails.
	if strings.Contains(host, ".") && strings.Trim(host, "0123456789.") == "" {
		return errors.New("fleet SSH host must be a valid IP address")
	}
	// Microsandbox interprets bare labels as destination groups, not DNS names.
	if len(host) > maxHostnameBytes || !strings.Contains(host, ".") {
		return errors.New("fleet SSH host must be an IP address or a fully qualified hostname")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > maxDNSLabelBytes || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("fleet SSH host must be an IP address or a fully qualified hostname")
		}
		for _, c := range label {
			if !asciiAlphanumeric(c) && c != '-' {
				return errors.New("fleet SSH host must be an IP address or a fully qualified hostname")
			}
		}
	}
	return nil
}

// ValidateAccount prevents OpenSSH configuration injection in a remote user name.
func ValidateAccount(account string) error {
	if len(account) == 0 || len(account) > maxIdentifierBytes || account[0] == '-' {
		return errors.New("fleet SSH account must be a nonempty ASCII user name of at most 128 characters")
	}
	for _, c := range account {
		if !asciiAlphanumeric(c) && c != '_' && c != '-' && c != '.' {
			return errors.New("fleet SSH account must contain only ASCII letters, digits, underscores, hyphens or periods")
		}
	}
	return nil
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > maxIdentifierBytes {
		return false
	}
	for _, c := range id {
		if !asciiAlphanumeric(c) && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func asciiAlphanumeric(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func hostAlgorithms(keyType string) string {
	if keyType == "ssh-rsa" {
		return "rsa-sha2-512,rsa-sha2-256"
	}
	return keyType
}

func quote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

// ClientSupported reads ordinary ssh -V output. Server support is separately
// enforced by requiring an actual verified host-bound authentication payload.
func ClientSupported(output string) bool {
	version, ok := strings.CutPrefix(strings.TrimSpace(output), "OpenSSH_")
	if !ok {
		return false
	}
	majorText, rest, ok := strings.Cut(version, ".")
	if !ok {
		return false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(rest[:end])
	return majorErr == nil && minorErr == nil && (major > 8 || major == 8 && minor >= 9)
}
