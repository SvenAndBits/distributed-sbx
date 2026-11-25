package sshkeys

import (
	"errors"
	"testing"
)

func TestScanEndpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input, host, port, pattern string
	}{
		{"git.enterprise.test", "git.enterprise.test", "22", "git.enterprise.test"},
		{" git.enterprise.test:2222 ", "git.enterprise.test", "2222", "[git.enterprise.test]:2222"},
		{"git.enterprise.test:22", "git.enterprise.test", "22", "git.enterprise.test"},
		{"10.0.0.5:65535", "10.0.0.5", "65535", "[10.0.0.5]:65535"},
		{"2001:db8::1", "2001:db8::1", "22", "2001:db8::1"},
		{"[2001:db8::1]:2222", "2001:db8::1", "2222", "[2001:db8::1]:2222"},
		{"[2001:db8::1]:22", "2001:db8::1", "22", "2001:db8::1"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			host, port, err := scanEndpoint(tc.input)
			if err != nil || host != tc.host || port != tc.port {
				t.Fatalf("endpoint = %q, %q, %v; want %q, %q", host, port, err, tc.host, tc.port)
			}
			if got := scanHostPattern(host, port); got != tc.pattern {
				t.Fatalf("known_hosts pattern = %q; want %q", got, tc.pattern)
			}
		})
	}
}

func TestScanEndpointRejectsConfigurationSyntaxAndInvalidPorts(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"", "host:", "host:0", "host:-1", "host:+22", "host:022", "host:65536", "host:ssh", "host:22:22",
		"[2001:db8::1]", "[2001:db8::1]:", "[2001:db8::1]:0", "[host]:2222", ":2222",
		"user@host:22", "ssh://git@host:22/repo.git", "host/repo:22", "host:22\nProxyCommand malicious",
		"-oProxyCommand=malicious", "*.example.test:22", "!example.test:22", "host,other:22",
		"host :22", "host: 22", "host:2 2", "host\x00:22", "host\nother:22",
	} {
		t.Run(input, func(t *testing.T) {
			if _, _, err := scanEndpoint(input); !errors.Is(err, ErrScanRefused) {
				t.Fatalf("endpoint %q: got %v; want refusal", input, err)
			}
		})
	}
}
