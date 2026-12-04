package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/relayhttp"
)

// RelayDestination belongs to one request, not a browser lease. Its address
// is resolved once; a later request may reach another address or VM run.
type RelayDestination struct {
	Address string
	node    *Node
	target  protocol.RelayTarget
	guest   vm.RelayTarget
}

// Resolve validates the hub's target and confirms its current local listener.
// The caller must cancel ctx when the request ends, including upgraded traffic.
func (n *Node) Resolve(ctx context.Context, target protocol.RelayTarget) (*RelayDestination, error) {
	// Validate every request: only the hub may select a topic-owned local port.
	if target.TopicID == "" || target.Port < 1 || target.Port > 65535 {
		return nil, fmt.Errorf("%w: invalid relay topic or port", ErrInvalid)
	}
	if err := validateRelayPublicHost(target.PublicHost); err != nil {
		return nil, err
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, fmt.Errorf("%w: relay scheme must be http or https", ErrInvalid)
	}
	n.prepMu.Lock()
	preparation := n.prep[target.TopicID]
	n.prepMu.Unlock()
	manager, _, _, _, _, _, _ := n.sandboxManager()
	// A topic whose VM is not here is refused; nothing is relayed from this host.
	if preparation == nil || manager == nil {
		return nil, ErrSandboxNotReady
	}
	guest, ok := manager.GuestRelay(target.TopicID, preparation.generation)
	if !ok {
		return nil, ErrSandboxNotReady
	}
	d := &RelayDestination{node: n, target: target, guest: guest}
	go func() {
		<-ctx.Done()
		if err := guest.Close(); err != nil {
			n.log().Warn("closing guest relay request", "topic", target.TopicID, "error", err)
		}
	}()
	address, err := d.confirm(ctx)
	if err != nil {
		return nil, err
	}
	d.Address = address
	return d, nil
}

// ProbeRelay checks a target without retaining any state. An empty scheme asks
// the socket whether it speaks HTTP or HTTPS.
func (n *Node) ProbeRelay(ctx context.Context, target protocol.RelayTarget) (protocol.RelayProbeResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	scheme := target.Scheme
	if scheme == "" {
		target.Scheme = "http"
	}
	d, err := n.Resolve(ctx, target)
	if err != nil {
		return protocol.RelayProbeResult{}, err
	}
	if scheme == "" {
		publicHost := target.PublicHost
		if target.RewriteHost {
			publicHost = ""
		}
		scheme, err = relayhttp.ProbeScheme(ctx, d.DialContext, d.Address, publicHost)
		if err != nil {
			return protocol.RelayProbeResult{}, fmt.Errorf("detect relay protocol: %w", err)
		}
	}
	return protocol.RelayProbeResult{Scheme: scheme}, nil
}

func guestRelayError(err error) error {
	if err == nil {
		return nil
	}
	// A closed or replaced run is unavailable, not a missing application port.
	if errors.Is(err, net.ErrClosed) || strings.Contains(err.Error(), "relay VM run was replaced") || strings.Contains(err.Error(), "relay guest boot identity changed") {
		return fmt.Errorf("%w: %w", ErrSandboxNotReady, err)
	}
	return fmt.Errorf("%w: checking guest relay listener: %w", ErrNotFound, err)
}

// DialContext ignores the caller's destination. GuestRelay checks the pinned
// address before and after connect.
func (d *RelayDestination) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c, err := d.guest.DialContext(ctx, "tcp", d.Address)
	if err != nil {
		return nil, guestRelayError(err)
	}
	return &guestRelayConnection{Conn: c}, nil
}

type guestRelayConnection struct{ net.Conn }

func (c *guestRelayConnection) ioError(err error) error {
	// A VM stopped after connect must remain unavailable through HTTP response
	// header reads, not become a generic gateway error in ReverseProxy.
	if errors.Is(err, net.ErrClosed) {
		return errors.Join(ErrSandboxNotReady, err)
	}
	return err
}

func (c *guestRelayConnection) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, c.ioError(err)
}

func (c *guestRelayConnection) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, c.ioError(err)
}

func (c *guestRelayConnection) CloseWrite() error {
	conn, ok := c.Conn.(interface{ CloseWrite() error })
	// Only TCP connections can perform directional shutdown for an upgrade.
	if !ok {
		return errors.New("guest relay connection cannot close its write half")
	}
	return c.ioError(conn.CloseWrite())
}

func (d *RelayDestination) confirm(ctx context.Context) (string, error) {
	address, err := d.guest.Confirm(ctx, d.target.Port)
	return address, guestRelayError(err)
}

// validateRelayPublicHost accepts ASCII DNS names, IPv4, and bracketed IPv6,
// optionally with a decimal port. It never resolves the public name.
func validateRelayPublicHost(authority string) error {
	invalid := fmt.Errorf("%w: publicHost must be a DNS name or IP authority with an optional port (1-65535)", ErrInvalid)
	host := authority
	bracketed := strings.HasPrefix(authority, "[")
	if strings.Contains(authority, ":") && (!bracketed || !strings.HasSuffix(authority, "]")) {
		var port string
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil || port == "" {
			return invalid
		}
		for _, c := range port {
			if c < '0' || c > '9' {
				return invalid
			}
		}
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return invalid
		}
	} else if bracketed && strings.HasSuffix(authority, "]") {
		host = authority[1 : len(authority)-1]
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.Is6() != bracketed {
			return invalid
		}
		return nil
	}
	// Reject malformed IP brackets and DNS punctuation before HTTP transport.
	host = strings.TrimSuffix(host, ".")
	if bracketed || len(host) == 0 || len(host) > 253 {
		return invalid
	}
	nonNumeric := false
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return invalid
		}
		for _, c := range label {
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				nonNumeric = true
			default:
				return invalid
			}
		}
	}
	if !nonNumeric {
		return invalid
	}
	return nil
}
