package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

// Run the actual probe as a separate process: its inherited environment, SSH
// signature and published facts are all exercised.
func TestCompanionRuntimeObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	directory := t.TempDir()
	binary := filepath.Join(directory, "environment-probe")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build environment probe: %v\n%s", err, output)
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(directory, "agent.sock")
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			connection, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Errorf("accept proof agent connection: %v", err)
				}
				return
			}
			serveErr := agent.ServeAgent(keyring, connection)
			closeErr := connection.Close()
			if errors.Is(serveErr, io.EOF) { // The probe closes its agent connection after verifying the signature.
				serveErr = nil
			}
			if serveErr != nil || closeErr != nil {
				t.Errorf("serve proof agent: %v", errors.Join(serveErr, closeErr))
			}
		}
	}()
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		<-finished
	})
	for _, scenario := range []struct {
		name      string
		inherited string
	}{
		{name: "inherited-one", inherited: "runtime-one"},
		{name: "inherited-two", inherited: "runtime-two"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			process := exec.CommandContext(ctx, binary, "terminal")
			process.Dir = t.TempDir()
			process.Env = []string{
				"COMPANION_RUNTIME=" + scenario.inherited,
				"SSH_AUTH_SOCK=" + socket,
				"GIT_CONFIG_GLOBAL=/public/proof-gitconfig",
			}
			// EOF ends the real probe only after it publishes its signed facts.
			process.Stdin = strings.NewReader("")
			output, err := process.CombinedOutput()
			if err != nil || !strings.Contains(string(output), "SSH_ENV_READY_terminal") {
				t.Fatalf("run environment probe: %v\n%s", err, output)
			}
			data, err := os.ReadFile(filepath.Join(process.Dir, ".ssh-env-terminal.json"))
			if err != nil {
				t.Fatal(err)
			}
			var facts struct {
				CompanionRuntime string `json:"companionRuntime"`
				Signed           bool   `json:"signed"`
			}
			if err := json.Unmarshal(data, &facts); err != nil {
				t.Fatal(err)
			}
			if facts.CompanionRuntime != scenario.inherited || !facts.Signed {
				t.Fatalf("process observations = %+v, want runtime=%q and signed", facts, scenario.inherited)
			}
		})
	}
}
