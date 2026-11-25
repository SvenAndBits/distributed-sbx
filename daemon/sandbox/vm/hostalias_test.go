package vm

import (
	"net"
	"testing"
)

func TestListenHostAliasServesIPv4Loopback(t *testing.T) {
	listener, err := ListenHostAlias(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	address := listener.Addr().(*net.TCPAddr)
	if !address.IP.Equal(net.IPv4(127, 0, 0, 1)) || address.Port == 0 {
		t.Fatalf("listener = %s, want IPv4 loopback with an allocated port", address)
	}
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			err = conn.Close()
		}
		accepted <- err
	}()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp4", address.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}
}
