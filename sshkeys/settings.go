package sshkeys

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"golang.org/x/crypto/ssh"
)

//go:embed github_known_hosts
var githubKnownHosts string

//go:embed gitlab_known_hosts
var gitlabKnownHosts string

const (
	MaxKnownHostsBytes = 256 << 10
	MaxLabelBytes      = 256
	MaxIdentityBytes   = 320
	MaxBootIDBytes     = 256
	// Keep the existing user-data budget independent of provider trust/source
	// additions. Two complete snapshots plus bindings still fit the 1 MiB cap.
	MaxPublicSettingsBytes = 256 << 10
	MaxSnapshotBytes       = MaxPublicSettingsBytes + (80 << 10)
)

var ErrInvalidSettings = errors.New("invalid SSH settings")

var ErrSnapshotTooLarge = errors.New("public SSH configuration is too large")

// BundledKnownHosts returns authenticated, source-controlled provider host keys.
func BundledKnownHosts() string { return githubKnownHosts + gitlabKnownHosts }

// ValidateLabel checks metadata without ever treating a key comment as identity.
func ValidateLabel(label string) error {
	// The caller's label is a single display line, not configuration syntax.
	if !singleLine(label, MaxLabelBytes) || strings.TrimSpace(label) == "" {
		return fmt.Errorf("%w: key label must be a nonempty single line", ErrInvalidSettings)
	}
	return nil
}

// ValidateSettings validates explicit identity and live selections. Retained
// identity fields do not enable signing: the selected signer is the sole switch.
func ValidateSettings(settings Settings, keys []Key) error {
	live := make(map[string]bool, len(keys))
	for _, key := range keys {
		live[key.ID] = true
	}
	// Selections belong to the current collection; imports cannot select themselves.
	if settings.AuthenticationKeyID != "" && !live[settings.AuthenticationKeyID] || settings.SigningKeyID != "" && !live[settings.SigningKeyID] {
		return fmt.Errorf("%w: selected key does not exist", ErrInvalidSettings)
	}
	if settings.SigningKeyID != "" || settings.CommitterName != "" {
		if !singleLine(settings.CommitterName, MaxIdentityBytes) || strings.TrimSpace(settings.CommitterName) == "" || strings.ContainsAny(settings.CommitterName, "<>") {
			return fmt.Errorf("%w: signing requires an explicit committer name", ErrInvalidSettings)
		}
	}
	if settings.SigningKeyID != "" || settings.CommitterEmail != "" {
		address, err := mail.ParseAddress(settings.CommitterEmail)
		if !singleLine(settings.CommitterEmail, MaxIdentityBytes) || err != nil || address.Address != settings.CommitterEmail || strings.ContainsAny(settings.CommitterEmail, " \t,<>\"\\") {
			return fmt.Errorf("%w: signing requires an explicit email address", ErrInvalidSettings)
		}
	}
	return ValidateKnownHosts(settings.AdditionalKnownHosts)
}

func singleLine(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

// ValidateSnapshot checks a complete public application independently of current
// global settings. Retired key IDs remain valid here: liveness is a hub decision.
func ValidateSnapshot(snapshot Snapshot) error {
	if snapshot.RepositoryEndpoint != nil {
		if err := snapshot.RepositoryEndpoint.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSettings, err)
		}
	}
	if snapshot.Source != nil {
		endpoint, _, err := protocol.SSHRepositoryURL(snapshot.Source.SSHCloneURL)
		if err != nil {
			return fmt.Errorf("%w: invalid repository SSH source", ErrInvalidSettings)
		}
		// Caller validation: the pinned provider identity binds deployment-prefixed
		// HTTPS URLs independently of the SSH endpoint's namespace and host.
		if snapshot.Project == nil {
			return fmt.Errorf("%w: repository source requires its project identity", ErrInvalidSettings)
		}
		if err := snapshot.Source.ValidateProject(*snapshot.Project); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSettings, err)
		}
		if snapshot.RepositoryEndpoint == nil || *snapshot.RepositoryEndpoint != endpoint {
			return fmt.Errorf("%w: repository source and SSH endpoint differ", ErrInvalidSettings)
		}
	}
	// Managed trust and repository metadata must not consume the budget an
	// installed operator already used for keys, identity and additional trust.
	public := snapshot
	public.Source, public.RepositoryEndpoint, public.Project = nil, nil, nil
	public.KnownHosts = snapshot.AdditionalKnownHosts
	settings, err := json.Marshal(public)
	if err != nil {
		return fmt.Errorf("encode SSH public settings: %w", err)
	}
	if len(settings) > MaxPublicSettingsBytes {
		return fmt.Errorf("%w: maximum %d encoded public settings bytes", ErrSnapshotTooLarge, MaxPublicSettingsBytes)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("encode SSH snapshot: %w", err)
	}
	// Bound the caller's complete collection, including both copies of host trust.
	if len(encoded) > MaxSnapshotBytes {
		return fmt.Errorf("%w: maximum %d encoded bytes", ErrSnapshotTooLarge, MaxSnapshotBytes)
	}
	// The disk or transport must supply a full collection, even when it is empty.
	if snapshot.Keys == nil || snapshot.KnownHosts == "" {
		return fmt.Errorf("%w: incomplete SSH snapshot", ErrInvalidSettings)
	}
	ids, identities := map[string]bool{}, map[string]bool{}
	for _, key := range snapshot.Keys {
		public, err := PublicKey(key.PublicKey)
		if err != nil || key.Algorithm != public.Type() || key.Fingerprint != ssh.FingerprintSHA256(public) {
			return fmt.Errorf("%w: inconsistent SSH public identity", ErrInvalidSettings)
		}
		if key.ID == "" || strings.ContainsFunc(key.ID, func(r rune) bool {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
				return false
			default:
				return true
			}
		}) || ids[key.ID] || identities[key.Fingerprint] {
			return fmt.Errorf("%w: invalid or duplicate SSH identity", ErrInvalidSettings)
		}
		if err := ValidateLabel(key.Label); err != nil {
			return err
		}
		if _, err := time.Parse(time.RFC3339Nano, key.CreatedAt); err != nil {
			return fmt.Errorf("%w: invalid SSH creation timestamp", ErrInvalidSettings)
		}
		ids[key.ID], identities[key.Fingerprint] = true, true
	}
	if err := ValidateSettings(snapshot.Settings, snapshot.Keys); err != nil {
		return err
	}
	// A snapshot holds two bounded trust sources (bundled and operator additions).
	// Its validation never consults today's bundle: a rotation is restart-only.
	if len(snapshot.KnownHosts) > 2*MaxKnownHostsBytes {
		return fmt.Errorf("%w: snapshot known_hosts is too large", ErrInvalidSettings)
	}
	return validateKnownHosts(snapshot.KnownHosts)
}

// ValidateKnownHosts accepts ordinary, hashed and marked known_hosts entries.
// All non-comment lines must parse; unsupported keys or malformed host patterns
// cannot turn strict checking into silently ignored configuration.
func ValidateKnownHosts(text string) error {
	// The caller's additions are bounded configuration, including line comments.
	if len(text) > MaxKnownHostsBytes {
		return fmt.Errorf("%w: known_hosts input is too large", ErrInvalidSettings)
	}
	return validateKnownHosts(text)
}

func validateKnownHosts(text string) error {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) {
		return fmt.Errorf("%w: invalid known_hosts input", ErrInvalidSettings)
	}
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// ParseKnownHosts limits comment words and truncates at embedded CR. Parse
		// the exact key fields, preserving arbitrary comments without ignoring data.
		fields := strings.Fields(line)
		fieldCount := 3
		if strings.HasPrefix(fields[0], "@") {
			fieldCount++
		}
		if len(fields) < fieldCount || strings.ContainsRune(line, '\r') || strings.ContainsFunc(line, func(r rune) bool { return unicode.IsSpace(r) && r != ' ' && r != '\t' }) {
			return fmt.Errorf("%w: invalid known_hosts line %d", ErrInvalidSettings, index+1)
		}
		marker, hosts, key, _, rest, err := ssh.ParseKnownHosts([]byte(strings.Join(fields[:fieldCount], " ")))
		if err != nil || len(rest) != 0 || len(hosts) == 0 || !supported(key) || (marker != "" && marker != "cert-authority" && marker != "revoked") {
			return fmt.Errorf("%w: invalid known_hosts line %d", ErrInvalidSettings, index+1)
		}
		for _, host := range hosts {
			if !validHostPattern(host) {
				return fmt.Errorf("%w: invalid host pattern on line %d", ErrInvalidSettings, index+1)
			}
		}
	}
	return nil
}

func validHostPattern(host string) bool {
	if strings.HasPrefix(host, "|") {
		parts := strings.Split(host, "|")
		if len(parts) != 4 || parts[1] != "1" {
			return false
		}
		for _, part := range parts[2:] {
			decoded, err := base64.StdEncoding.DecodeString(part)
			// OpenSSH's version-one hostname hash uses a 20-byte SHA-1 salt and MAC.
			if err != nil || len(decoded) != 20 {
				return false
			}
		}
		return true
	}
	host = strings.TrimPrefix(host, "!")
	if strings.HasPrefix(host, "[") {
		name, port, err := net.SplitHostPort(host)
		if err != nil {
			return false
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
		host = name
	}
	return host != "" && !strings.ContainsAny(host, "!|[]/\\#@,\"'\r\n\t ")
}
