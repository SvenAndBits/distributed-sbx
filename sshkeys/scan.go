package sshkeys

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// HostKey is one key a server offered, as a known_hosts line the
// operator can adopt once the fingerprint has been checked against what the
// server's owner publishes.
type HostKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Line        string `json:"line"`
}

// ErrScanRefused is a host the hub will not dial: not a name, or an address
// the hub must not be made to probe.
var ErrScanRefused = errors.New("host scan refused")

// ErrScanUnreachable is an endpoint that answered nothing usable.
var ErrScanUnreachable = errors.New("host scan found no SSH host key")

// handshakeTimeout bounds one dial and handshake. Each key type gets its own,
// so a server that stalls one cannot starve the others of theirs, and a list
// that comes back is complete: every type was asked.
const handshakeTimeout = 2 * time.Second

// scanAlgorithms are the host key types a server may hold, one handshake
// each: an SSH handshake negotiates one host key, so the keys a server has
// are found the way ssh-keyscan finds them, by asking once per type. The
// order is the preference the guest's OpenSSH shows for them.
var scanAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256,
	ssh.KeyAlgoECDSA384,
	ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512,
}

// ScanHost dials a host or host:port and answers with every host key it offers.
// Bare host names and IP addresses use port 22; IPv6 with an explicit port uses
// [address]:port. Returned known_hosts lines retain the requested port.
//
// The guard names what it defends: the hub, reachable by an operator's
// session, being pointed at its own loopback or at link-local addresses —
// where a cloud's metadata service answers — and made to report what it
// found there. Private ranges are allowed on purpose: an internal Git host is
// what this is for.
func ScanHost(ctx context.Context, endpoint string) ([]HostKey, error) {
	host, port, err := scanEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	resolveCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: %s did not resolve", ErrScanUnreachable, host)
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		ips = append(ips, address.IP)
	}
	return scanResolved(ctx, host, ips, port)
}

// scanResolved is the guard and the dial, on addresses already resolved: the
// address that was checked is the address that is dialled, so a name whose
// answer changes between the two — a short TTL, a resolver that lies — buys
// nothing. Every address a name resolves to has to pass; one refused address
// refuses the name. The first address is the one dialled: a host key is the
// host's, not an address's, and the resolver's order is its preference.
func scanResolved(ctx context.Context, host string, ips []net.IP, port string) ([]HostKey, error) {
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: %s did not resolve", ErrScanUnreachable, host)
	}
	for _, ip := range ips {
		if refusedAddress(ip) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrScanRefused, host, ip)
		}
	}
	return scanAddress(ctx, scanHostPattern(host, port), net.JoinHostPort(ips[0].String(), port))
}

// dialableName is a host name or an IP literal, and nothing else: no port, no
// user, no brackets, no pattern. A known_hosts pattern is a wider thing than a
// name to dial, so this is not the settings' validator.
func dialableName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
			digit := r >= '0' && r <= '9'
			if !letter && !digit && r != '-' && r != '_' {
				return false
			}
		}
	}
	return true
}

// refusedAddress is the guard: loopback (IPv4-mapped included), link-local,
// multicast and the unspecified address are never dialled on the operator's
// say-so.
func refusedAddress(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

// scanAddress asks address for each host key type in turn. `host` names the
// known_hosts line; the test reaches this past the guard with a loopback
// server.
func scanAddress(ctx context.Context, host, address string) ([]HostKey, error) {
	var found []HostKey
	seen := map[string]bool{}
	for _, algorithm := range scanAlgorithms {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("scan %s: %w", address, ctx.Err())
		}
		key, err := hostKey(ctx, address, algorithm)
		if err != nil {
			// A server without this type refuses the handshake; that is an
			// answer, not a failure.
			continue
		}
		if !supported(key) || seen[key.Type()] {
			continue
		}
		seen[key.Type()] = true
		found = append(found, HostKey{
			Type:        key.Type(),
			Fingerprint: ssh.FingerprintSHA256(key),
			Line:        knownhosts.Line([]string{host}, key),
		})
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrScanUnreachable, address)
	}
	return found, nil
}

// hostKey runs one handshake for one host key type and keeps the key the
// server presented. The callback ends the handshake there: the key is what
// was asked for, and the hub has no user to authenticate as.
func hostKey(ctx context.Context, address, algorithm string) (ssh.PublicKey, error) {
	var presented ssh.PublicKey
	stop := errors.New("host key recorded")
	config := &ssh.ClientConfig{
		User:              "distributed-scan",
		HostKeyAlgorithms: []string{algorithm},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			presented = key
			return stop
		},
		Timeout: handshakeTimeout,
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}
	// The connection has served once the key is recorded; a close error then
	// changes nothing about what was recorded.
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	_, _, _, err = ssh.NewClientConn(conn, address, config)
	if presented == nil {
		if err == nil {
			return nil, errors.New("handshake ended without a host key")
		}
		return nil, fmt.Errorf("handshake with %s: %w", address, err)
	}
	return presented, nil
}
