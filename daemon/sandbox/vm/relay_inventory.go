//go:build linux || sandboxvm

package vm

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// guestRelayAddress consumes guest init's kernel tables, not a process-filtered
// dashboard. Every listener in this namespace belongs to this topic's VM. In
// particular a container-private listener does not appear here. NAT-only Docker
// publication is not inferred from a container IP or a daemon's configuration.
func guestRelayAddress(tcp, tcp6, fib, inet6 string, port int) (string, error) {
	local := make(map[netip.Addr]bool)
	var previous string
	for _, line := range strings.Split(fib, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "/32" && fields[1] == "host" && fields[2] == "LOCAL" {
			ip, err := netip.ParseAddr(previous)
			if err != nil {
				return "", fmt.Errorf("invalid guest local route: %w", err)
			}
			local[ip] = true
		}
		if len(fields) > 0 {
			previous = fields[len(fields)-1]
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(inet6), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 6 {
			return "", fmt.Errorf("invalid guest IPv6 interface row")
		}
		raw, err := hex.DecodeString(fields[0])
		ip, ok := netip.AddrFromSlice(raw)
		if err != nil || !ok || !ip.Is6() {
			return "", fmt.Errorf("invalid guest IPv6 interface address")
		}
		local[ip] = true
	}
	var selected string
	for family, table := range []string{tcp, tcp6} {
		lines := strings.Split(strings.TrimSpace(table), "\n")
		// A failed or truncated kernel read must not authorize the caller.
		if len(lines) == 0 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "sl") {
			return "", fmt.Errorf("guest TCP table has no header")
		}
		for _, line := range lines[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				return "", fmt.Errorf("incomplete guest TCP row")
			}
			if fields[3] != "0A" {
				continue
			}
			host, service, ok := strings.Cut(fields[1], ":")
			n, err := strconv.ParseUint(service, 16, 16)
			if !ok || err != nil {
				return "", fmt.Errorf("invalid guest TCP port")
			}
			raw, err := hex.DecodeString(host)
			if err != nil || (family == 0 && len(raw) != 4) || (family == 1 && len(raw) != 16) {
				return "", fmt.Errorf("invalid guest TCP address")
			}
			// Supported guest architectures are little-endian; proc prints words.
			for i := 0; i < len(raw); i += 4 {
				raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
			}
			ip, _ := netip.AddrFromSlice(raw)
			ip = ip.Unmap()
			inode, err := strconv.ParseUint(fields[9], 10, 64)
			if err != nil || inode == 0 {
				return "", fmt.Errorf("unattributed guest TCP listener")
			}
			if int(n) != port {
				continue
			}
			// FREEBIND can name a nonlocal IP. Do not turn a sampled socket into
			// permission to reach an arbitrary destination through the guest.
			if !ip.IsLoopback() && !ip.IsUnspecified() && !local[ip] {
				continue
			}
			if ip.IsUnspecified() {
				if ip.Is4() {
					ip = netip.MustParseAddr("127.0.0.1")
				} else {
					ip = netip.IPv6Loopback()
				}
			}
			address := net.JoinHostPort(ip.String(), strconv.Itoa(port))
			if selected == "" || address < selected {
				selected = address
			}
		}
	}
	if selected == "" {
		return "", fmt.Errorf("port %d has no listener at a local address in the guest root network namespace", port)
	}
	return selected, nil
}
