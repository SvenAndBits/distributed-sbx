package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestSetupWritesTheConfigurationAndTurnsTheUnitOn(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runSetupNode(t.Context(), "", map[string]string{
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}, m.host, &out)
	if err != nil {
		t.Fatalf("runSetupNode: %v\n%s", err, out.String())
	}

	env := m.env(t)
	if env["DISTRIBUTED_HUB"] != "wss://hub.example/enroll" {
		t.Errorf("DISTRIBUTED_HUB = %q, want the hub", env["DISTRIBUTED_HUB"])
	}
	if env["DISTRIBUTED_PROJECT_DIR"] != "/srv/work" {
		t.Errorf("DISTRIBUTED_PROJECT_DIR = %q, want /srv/work", env["DISTRIBUTED_PROJECT_DIR"])
	}

	if changed := m.changes(); len(changed) != 1 ||
		strings.Join(changed[0], " ") != "systemctl --user enable --now distributed-node" {
		t.Errorf("did %v, want one enable of the user unit", changed)
	}
}

// On a Mac the node is Homebrew's service, which reads the same user-scope file
// with --env-file, so setup writes it there and restarts the service to read it.
func TestSetupOnAMacWritesTheFileTheServiceReadsAndRestartsIt(t *testing.T) {
	m := newTestMachine(t)
	m.host.GOOS = "darwin"

	var out bytes.Buffer
	if err := runSetupNode(t.Context(), "", map[string]string{
		"DISTRIBUTED_PROJECT_DIR": "/Users/you/projects",
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupNode: %v\n%s", err, out.String())
	}

	if env := m.env(t); env["DISTRIBUTED_PROJECT_DIR"] != "/Users/you/projects" {
		t.Errorf("DISTRIBUTED_PROJECT_DIR = %q, want it in the user-scope file", env["DISTRIBUTED_PROJECT_DIR"])
	}
	want := "brew list --formula distributed-node | brew services restart distributed-node"
	var ran []string
	for _, command := range m.commands() {
		ran = append(ran, strings.Join(command, " "))
	}
	if got := strings.Join(ran, " | "); got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
}

func TestSetupReturnsItsJSONOutcome(t *testing.T) {
	m := newTestMachine(t)
	result, err := setupNode(t.Context(), "", map[string]string{
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}, m.host, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if result.Service != setup.User || !result.Started || !result.HubConfigured {
		t.Errorf("result = %+v", result)
	}
	if result.Configuration == "" || result.Command != "systemctl --user enable --now distributed-node" {
		t.Errorf("result = %+v", result)
	}
}

// A node with no hub is a node nobody has claimed. That is a legitimate way to
// install one — it serves its own API and waits — and it is worth saying, or the
// operator goes looking for it in a fleet it is not in.
func TestSetupSaysWhenThereIsNoHub(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	if err := runSetupNode(t.Context(), "", map[string]string{
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupNode: %v", err)
	}

	if !strings.Contains(out.String(), "distributed-node enroll") {
		t.Errorf("said %q, want it to name the command that claims this node", out.String())
	}
}

// Where a node keeps its checkouts is the node's own to decide and nothing
// guesses it, so a machine that has not been told is not set up. The unit is
// left alone: a command that enabled a daemon which then refused the same
// configuration would report success and leave a failed service behind.
func TestSetupRefusesAMachineWithNoProjectDirectory(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runSetupNode(t.Context(), "", map[string]string{
		"DISTRIBUTED_HUB": "wss://hub.example/enroll",
	}, m.host, &out)
	if err == nil {
		t.Fatal("runSetupNode set up a machine with nowhere to keep its projects")
	}
	if !strings.Contains(err.Error(), "DISTRIBUTED_PROJECT_DIR") {
		t.Errorf("error = %v, want it to name the setting", err)
	}

	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want the unit left alone", changed)
	}

	// The settings it was given are written even so — the check reads the file
	// back, so there is nothing to judge until they are in it. Asserted rather
	// than left implied, because "the unit is untouched" reads as "nothing
	// happened" and they are not the same.
	if env := m.env(t); env["DISTRIBUTED_HUB"] != "wss://hub.example/enroll" {
		t.Errorf("DISTRIBUTED_HUB = %q, want what this run was given", env["DISTRIBUTED_HUB"])
	}
}

// A data directory the daemon would refuse — relative, not there, or, on a
// node that boots VMs, too long for the runtime's sockets — is refused here
// too, before the unit is touched; an existing absolute one is written for the
// daemon to read.
func TestSetupWritesOnlyAnAbsoluteDataDirectory(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runSetupNode(t.Context(), setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": t.TempDir(),
		setup.DataDirEnv:          "sandbox-data",
	}, m.host, &out)
	if err == nil || !strings.Contains(err.Error(), setup.DataDirEnv) {
		t.Fatalf("runSetupNode with a relative data directory: %v; want the requirement stated", err)
	}
	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want the unit left alone", changed)
	}

	missing := filepath.Join(t.TempDir(), "missing")
	if err := runSetupNode(t.Context(), setup.User, map[string]string{setup.DataDirEnv: missing}, m.host, &out); err == nil ||
		!strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("runSetupNode with a missing data directory: %v; want it refused", err)
	}

	long := filepath.Join(t.TempDir(), strings.Repeat("d", 60))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := setupNode(t.Context(), setup.User, map[string]string{setup.DataDirEnv: long}, m.host, true, &out); err == nil ||
		!strings.Contains(err.Error(), "too long") {
		t.Fatalf("setup on a sandbox-capable node with a data directory too long for the runtime's sockets: %v; want it refused", err)
	}
	// A node that boots no VMs starts with it, and is told what a capable one would do.
	var warned bytes.Buffer
	if _, err := setupNode(t.Context(), setup.User, map[string]string{setup.DataDirEnv: long}, m.host, false, &warned); err != nil {
		t.Fatalf("setup on a node without sandbox support refused a long data directory: %v", err)
	}
	if !strings.Contains(warned.String(), "warning:") || !strings.Contains(warned.String(), "too long") {
		t.Fatalf("setup without sandbox support said %q, want a warning about the length", warned.String())
	}

	dir := sandboxtest.ShortDir(t)
	if err := runSetupNode(t.Context(), setup.User, map[string]string{setup.DataDirEnv: dir}, m.host, &out); err != nil {
		t.Fatal(err)
	}
	if got := m.env(t)[setup.DataDirEnv]; got != dir {
		t.Errorf("%s = %q, want %q", setup.DataDirEnv, got, dir)
	}
}

// Run again with one setting, it must not blank the ones the first run made.
func TestSetupLeavesTheSettingsItWasNotGiven(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	if err := runSetupNode(t.Context(), setup.User, map[string]string{
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupNode: %v", err)
	}

	if err := runSetupNode(t.Context(), setup.User, map[string]string{
		"DISTRIBUTED_NAME": "beefy-vm",
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupNode: %v", err)
	}

	env := m.env(t)
	for name, want := range map[string]string{
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
		"DISTRIBUTED_NAME":        "beefy-vm",
	} {
		if env[name] != want {
			t.Errorf("%s = %q, want %q", name, env[name], want)
		}
	}
}
