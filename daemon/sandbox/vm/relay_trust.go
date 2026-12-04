package vm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const RelayCABundle = protocol.RelayCABundlePath

// ValidateRelayTrust keeps the delivered leaf scoped to this topic and proves
// its key, issuer and reported expiry agree before the node installs trust.
func ValidateRelayTrust(topicID string, authority *protocol.RelayAuthority, material *protocol.RelayGuestTLS, now time.Time) error {
	if authority == nil || authority.Scheme != "https" || material == nil {
		return errors.New("relay_guest_trust_missing: HTTPS relay requires guest TLS material")
	}
	if len(topicID) != 20 || !strings.HasPrefix(topicID, "tpc_") {
		return errors.New("relay_guest_trust_invalid: malformed topic id")
	}
	for _, c := range topicID[4:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return errors.New("relay_guest_trust_invalid: malformed topic id")
		}
	}
	label := "t" + strings.TrimPrefix(topicID, "tpc_")
	host := strings.Split(authority.Authority, ":")[0]
	pair, err := tls.X509KeyPair([]byte(material.Certificate), []byte(material.PrivateKey))
	if err != nil {
		return fmt.Errorf("relay_guest_trust_invalid: certificate/key pair: %w", err)
	}
	leaf := pair.Leaf
	// The guest receives a server key for its own topic, never a signing key or
	// a leaf that authorizes another topic, IP address or additional DNS name.
	if leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "*."+label+"."+host || len(leaf.IPAddresses) != 0 {
		return errors.New("relay_guest_trust_invalid: leaf is not restricted to this topic")
	}
	expires, err := time.Parse(time.RFC3339Nano, material.ExpiresAt)
	if err != nil || !expires.Equal(leaf.NotAfter) {
		return errors.New("relay_guest_trust_invalid: leaf expiry does not match")
	}
	block, rest := pem.Decode([]byte(material.CA))
	if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
		return errors.New("relay_guest_trust_invalid: one CA certificate is required")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("relay_guest_trust_invalid: CA: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, DNSName: "relay." + label + "." + host}); err != nil {
		return fmt.Errorf("relay_guest_trust_invalid: verify leaf: %w", err)
	}
	return nil
}

type RelayTrustShell interface {
	RunAsRoot(context.Context, string, string, map[string]string) (string, string, int, error)
}

// InstallRelayTrust installs only the public guest anchor, rebuilds the distro
// bundle (retaining its runtime interception CA), and atomically publishes the
// shared process bundle on tmpfs. The leaf and its private key never enter exec.
func InstallRelayTrust(ctx context.Context, shell RelayTrustShell, certificate string) error {
	_, stderr, status, err := shell.RunAsRoot(ctx, RelayTrustScript(certificate), "/", nil)
	if err != nil {
		return fmt.Errorf("relay_guest_trust_failed: %w", err)
	}
	if status != 0 {
		return fmt.Errorf("relay_guest_trust_failed: %s", strings.TrimSpace(stderr))
	}
	return nil
}

// RelayTrustScript contains a public certificate only. An empty certificate is
// the local-HTTP case: still publish the rebuilt system bundle for guest tools.
func RelayTrustScript(certificate string) string {
	return `set -eu
if command -v update-ca-certificates >/dev/null 2>&1; then
  anchor=/usr/local/share/ca-certificates/distributed-relay.crt
  bundle=/etc/ssl/certs/ca-certificates.crt
  refresh=update-ca-certificates
elif command -v update-ca-trust >/dev/null 2>&1; then
  anchor=/etc/pki/ca-trust/source/anchors/distributed-relay.crt
  bundle=/etc/pki/tls/certs/ca-bundle.crt
  refresh='update-ca-trust extract'
else
  printf '%s\n' 'relay_guest_trust_unsupported: update-ca-certificates or update-ca-trust is required' >&2
  exit 1
fi
mkdir -p /run/distributed
certificate=` + shellQuote(certificate) + `
if [ -n "$certificate" ]; then
  mkdir -p "$(dirname "$anchor")"
  printf '%s' "$certificate" > "$anchor"
  chmod 644 "$anchor"
fi
$refresh
# A missing rebuilt bundle is a failed trust installation, not an empty bundle.
if [ ! -s "$bundle" ]; then
  printf '%s\n' 'relay_guest_trust_bundle_missing: distro trust command produced no bundle' >&2
  exit 1
fi
temporary=$(mktemp /run/distributed/ca-bundle.XXXXXX)
trap 'rm -f "$temporary"' EXIT
cp "$bundle" "$temporary"
chmod 644 "$temporary"
mv "$temporary" ` + shellQuote(RelayCABundle) + `
trap - EXIT
`
}
