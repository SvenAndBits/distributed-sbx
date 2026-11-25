package node

import (
	"errors"
	"strings"
	"testing"
)

func TestRelayPublicHostAuthority(t *testing.T) {
	for _, host := range []string{"localhost", "relay.example", "A-b.example.", "127.0.0.1", "127.0.0.1:1", "relay.example:65535", "[::1]", "[2001:db8::1]:443", "[::ffff:192.0.2.1]:443"} {
		t.Run(host, func(t *testing.T) {
			if err := validateRelayPublicHost(host); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, host := range []string{"", "bad\x00host", "bad\x7fhost", "bad\r\nhost", "bad host", "host/path", "host?query", "host#fragment", "user@host", "https://host", "bad_host", "-bad.example", "bad-.example", "bad..example", ".example", "999.1.1.1", "host:", "host:0", "host:65536", "host:-1", "host:+80", "host:http", "host:1:2", "::1", "[::1", "[::1]suffix", "[::1]:", "[::1]:http", "[127.0.0.1]", "[host]:80", "[fe80::1%eth0]", ":80", strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "com", "caf\u00e9.example"} {
		t.Run(host, func(t *testing.T) {
			if err := validateRelayPublicHost(host); !errors.Is(err, ErrInvalid) {
				t.Fatalf("authority accepted: %v", err)
			}
		})
	}
}
