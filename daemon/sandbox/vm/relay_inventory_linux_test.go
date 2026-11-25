package vm

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// listenersOn counts the listening sockets a sampled table holds on one port,
// across every address. The inventory picks the lowest address among them, so
// a second listener on the same port — another test in this run, on another
// loopback address — would decide the answer instead of this test's own
// socket. Counting is how the fixture tells that collision from a fault.
func listenersOn(table string, port int) int {
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(table), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[3] != "0A" {
			continue
		}
		_, service, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(service, 16, 16); err == nil && int(n) == port {
			seen++
		}
	}

	return seen
}

// sampleListener binds the address and reads the four kernel tables the
// inventory is computed from, on a port no other listener in this run holds.
// The kernel hands ports out freely and this suite is not the only thing
// listening, so a shared port is asked for again rather than asserted against.
func sampleListener(t *testing.T, binding string) ([4]string, int) {
	t.Helper()

	for attempt := range 8 {
		lc := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
			var sockErr error
			if err := raw.Control(func(fd uintptr) { sockErr = unix.SetsockoptInt(int(fd), unix.SOL_IP, unix.IP_FREEBIND, 1) }); err != nil {
				return err
			}
			return sockErr
		}}
		listener, err := lc.Listen(t.Context(), "tcp4", net.JoinHostPort(binding, "0"))
		if err != nil {
			t.Fatal(err)
		}
		var tables [4]string
		for i, path := range []string{"/proc/net/tcp", "/proc/net/tcp6", "/proc/net/fib_trie", "/proc/net/if_inet6"} {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tables[i] = string(data)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		if listenersOn(tables[0], port)+listenersOn(tables[1], port) == 1 {
			t.Cleanup(func() {
				if err := listener.Close(); err != nil {
					t.Error(err)
				}
			})

			return tables, port
		}
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		t.Logf("attempt %d: port %d is held by another listener in this run", attempt+1, port)
	}
	t.Fatal("no port free of other listeners in eight attempts")

	return [4]string{}, 0
}

func TestGuestRelayInventory(t *testing.T) {
	for _, binding := range []string{"127.0.0.1", "127.0.0.2", "0.0.0.0", "192.0.2.123"} {
		t.Run(binding, func(t *testing.T) {
			tables, port := sampleListener(t, binding)
			address, err := guestRelayAddress(tables[0], tables[1], tables[2], tables[3], port)
			if binding == "192.0.2.123" {
				if err == nil {
					t.Fatalf("FREEBIND authorized a nonlocal destination %s", address)
				}
			} else {
				if binding == "0.0.0.0" {
					binding = "127.0.0.1"
				}
				if err != nil || address != net.JoinHostPort(binding, strconv.Itoa(port)) {
					t.Fatalf("address=%s error=%v", address, err)
				}
			}
			if _, err := guestRelayAddress(tables[0]+"truncated\n", tables[1], tables[2], tables[3], port); err == nil {
				t.Fatal("truncated inventory authorized a listener")
			}
		})
	}
}
