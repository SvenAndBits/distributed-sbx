package sshkeys

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh/knownhosts"
)

// scanEndpoint accepts a host or an explicit TCP endpoint. Bare IPv6 addresses
// use port 22; an IPv6 address with a port must use brackets. It never accepts
// SSH configuration syntax, usernames or URLs from an operator request.
func scanEndpoint(value string) (host, port string, err error) {
	value = strings.TrimSpace(value)
	host, port = value, "22"
	if net.ParseIP(value) == nil && strings.ContainsAny(value, ":[]") {
		host, port, err = net.SplitHostPort(value)
		if err != nil {
			return "", "", fmt.Errorf("%w: use a host, host:port or [IPv6]:port", ErrScanRefused)
		}
	}
	// Protect the dial and generated known_hosts syntax from caller-controlled
	// patterns, options, ports outside the TCP range and ambiguous port spelling.
	number, parseErr := strconv.ParseUint(port, 10, 16)
	if !dialableName(host) || strings.HasPrefix(value, "[") && !strings.Contains(host, ":") || parseErr != nil || number == 0 || port != strconv.FormatUint(number, 10) {
		return "", "", fmt.Errorf("%w: a host and TCP port from 1 to 65535 are required", ErrScanRefused)
	}
	return host, port, nil
}

// scanHostPattern scopes trust to the same host and port the hub dialled.
// OpenSSH omits the port only for 22, and brackets other endpoints.
func scanHostPattern(host, port string) string {
	return knownhosts.Normalize(net.JoinHostPort(host, port))
}
