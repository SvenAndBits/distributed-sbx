package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// packagedPort are the copies an operator receives, and the exact lines each
// one has to carry. The env file is what the .deb's unit reads, and the
// Dockerfile both sets the address and EXPOSEs it.
//
// The Dockerfile is why these are lines rather than a search for the port:
// it names the port twice, so "the file mentions 29300 somewhere" passes on an
// image whose ENV moved and whose EXPOSE did not — which is an image that
// publishes nothing, the one failure this is here for. The port is
// api.DefaultAddr's, also where the container binds every interface; the port
// a node probes on loopback is hublink.DefaultHubPort, held to it by
// hublink's own test.
func packagedPort(defaultPort string) map[string][]string {
	return map[string][]string{
		"../../../packaging/hubd.env": {"DISTRIBUTED_ADDR=127.0.0.1:" + defaultPort},
		"../../../packaging/docker/hubd.Dockerfile": {
			"ENV DISTRIBUTED_ADDR=0.0.0.0:" + defaultPort,
			"EXPOSE " + defaultPort,
		},
	}
}

// TestThePackagedHubCarriesTheDefaultPort holds the shipped copies to it.
func TestThePackagedHubCarriesTheDefaultPort(t *testing.T) {
	_, port, err := net.SplitHostPort(api.DefaultAddr)
	if err != nil {
		t.Fatalf("split %s: %v", api.DefaultAddr, err)
	}

	for path, lines := range packagedPort(port) {
		raw, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, line := range lines {
			if !strings.Contains(string(raw), line) {
				t.Errorf("%s does not contain %q; `serve` binds %s by default",
					path, line, api.DefaultAddr)
			}
		}
	}
}
