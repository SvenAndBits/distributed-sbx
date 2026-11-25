package main

import (
	"strings"
	"testing"
)

// The registry credential travels on every request to these origins, so a
// plaintext one is refused unless it names this machine — which is where the
// fixtures that stand a registry on loopback live. A hub told to reach its
// registry over http on a real host would put the operator's PAT on the wire
// in the clear, and refusing at startup is the only place that is visible.
func TestRegistryOriginsRefusePlaintextOffLoopback(t *testing.T) {
	t.Parallel()

	for _, origin := range []string{
		"http://registry.example",
		"http://mirror.internal:5000",
		"http://10.0.0.5:5000",
		"http://[2001:db8::1]:5000",
	} {
		if _, err := registryOrigins([]string{"docker.io=" + origin}); err == nil {
			t.Errorf("%s was accepted, want it refused as plaintext", origin)
		} else if !strings.Contains(err.Error(), "https") {
			t.Errorf("%s error = %v, want it naming https", origin, err)
		}
	}
}

// https anywhere, and plaintext on this machine, are both ordinary.
func TestRegistryOriginsAcceptHTTPSAndLoopback(t *testing.T) {
	t.Parallel()

	origins, err := registryOrigins([]string{
		"registry-1.docker.io=http://127.0.0.1:5000",
		"auth.docker.io=http://localhost:5001",
		"mirror.example=https://mirror.example",
		"ipv6.example=http://[::1]:5002",
	})
	if err != nil {
		t.Fatalf("registryOrigins: %v", err)
	}
	if len(origins) != 4 || origins["registry-1.docker.io"] != "http://127.0.0.1:5000" ||
		origins["mirror.example"] != "https://mirror.example" {
		t.Fatalf("origins = %v", origins)
	}
}

// A setting that is not host=origin, or not a URL at all, stops the daemon
// rather than being dropped: a hub missing one of these asks the real registry
// with a credential meant for somewhere else.
func TestRegistryOriginsRefuseMalformedSettings(t *testing.T) {
	t.Parallel()

	for _, setting := range []string{"docker.io", "=https://example", "docker.io=", "docker.io=not a url"} {
		if _, err := registryOrigins([]string{setting}); err == nil {
			t.Errorf("%q was accepted, want it refused", setting)
		}
	}
	origins, err := registryOrigins(nil)
	if err != nil || origins != nil {
		t.Fatalf("no settings = %v, %v; want no map and no error", origins, err)
	}
}
