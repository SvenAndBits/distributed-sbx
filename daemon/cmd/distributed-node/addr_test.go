package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// defaultAddr is where a node listens when nobody says otherwise. It is written
// here as a literal rather than read from the flag, because a test that asks
// the code what it does agrees with itself by construction: the point is that
// moving this port is a deliberate act with a diff on this line.
const defaultAddr = "127.0.0.1:29777"

// packagedAddr are the copies of that default an operator or a harness author
// receives, and every one of them is a place it can drift. The env file is what
// the .deb's unit reads.
//
// api.node.yaml is here because it is a contract rather than a configuration:
// it is what somebody writing against a node reads, its example server is this
// address, and AGENTS.md has it checked against the code rather than against
// anybody remembering. Each of these names the port once, so the port
// alone is enough to find a copy that stayed behind.
var packagedAddr = []string{
	"../../../packaging/node.env",
	"../../../api.node.yaml",
}

// TestServeListensOnTheDefaultPort pins the port a node comes up on.
//
// It moved once, from 7777, because that is a port a development server on the
// same machine takes first. What it cost was not the edit — it was every other
// copy of 7777 in the tree, and an enrolled node that could no longer find its
// hub. This is here so the next move is seen rather than discovered.
func TestServeListensOnTheDefaultPort(t *testing.T) {
	t.Setenv("DISTRIBUTED_ADDR", "")

	got := newServeCommand(nil).Flags().Lookup("addr").DefValue
	if got != defaultAddr {
		t.Fatalf("default --addr is %q, want %q", got, defaultAddr)
	}
}

// TestThePackagedNodeCarriesTheDefaultPort holds the shipped copies to it.
//
// The env file sets DISTRIBUTED_ADDR explicitly, so a default that moved
// without it would leave an operator on the old port and every document describing
// the new one — the kind of disagreement nobody finds until a node is somewhere
// the hub is not.
func TestThePackagedNodeCarriesTheDefaultPort(t *testing.T) {
	for _, path := range packagedAddr {
		raw, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(raw), defaultAddr) {
			t.Errorf("%s does not mention %s, which is the port `serve` binds by default",
				path, defaultAddr)
		}
	}
}
