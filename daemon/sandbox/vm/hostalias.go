package vm

import (
	"context"
	"fmt"
	"net"
)

// ListenHostAlias binds IPv4 loopback on a kernel-selected port. The VM network
// registers that port in HostAliasIPv4Ports so both guest address families
// reach this listener without selecting an unrelated IPv6 service.
func ListenHostAlias(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	v4, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on 127.0.0.1: %w", err)
	}
	return v4, nil
}
