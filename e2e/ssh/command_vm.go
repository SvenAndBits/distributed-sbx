//go:build sandboxvm

package sshproof

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/coder/websocket"
)

// CommandTerminal opens a topic terminal through the hub's terminal API and
// starts the project's paid-harness replacement in it by name, the way an
// operator starts an agent by hand. The project's declared guest PATH selects
// the replacement.
func (p *ProductionSandbox) CommandTerminal(t *testing.T, ctx context.Context, fixture string, contents []byte) *websocket.Conn {
	t.Helper()
	// Fixture identity: do not start a paid harness if the exposed test consumer
	// disappeared or changed across a VM restart.
	staged, err := p.Sandbox.FS().Read(ctx, fixture)
	if err != nil {
		t.Fatalf("read guest command fixture %s: %v", fixture, err)
	}
	if !bytes.Equal(staged, contents) {
		t.Fatalf("guest command fixture %s does not match this checkout", fixture)
	}
	p.Run(t, ctx, "test -x "+ShellQuote(fixture))
	var terminal protocol.TerminalCreationResult
	if err := json.Unmarshal(p.Hub.Request(t, ctx, http.MethodPost, "/api/topics/"+p.TopicID+"/terminals", nil, http.StatusCreated), &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.ID == "" || terminal.TopicID != p.TopicID {
		t.Fatalf("terminal API returned no matching terminal: id=%q topic=%q", terminal.ID, terminal.TopicID)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		p.Hub.Request(t, cleanup, http.MethodDelete, "/api/topics/"+p.TopicID+"/terminals/"+terminal.ID+"?force=true", nil, http.StatusNoContent)
	})
	connection := p.attachProcess(t, ctx, "/terminals/"+terminal.ID+"/attach")
	t.Cleanup(func() {
		if err := connection.CloseNow(); err != nil {
			t.Error(err)
		}
	})
	ready, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if err := connection.Write(ready, websocket.MessageBinary, []byte("cd "+ShellQuote(p.checkout)+" && exec claude\n")); err != nil {
		t.Fatal(err)
	}
	waitEnvironmentMarker(t, ready, connection, "FLEET_COMMAND_READY "+fixture)
	return connection
}

// Command sends a script to the test harness over its real PTY and waits for
// its completion marker. Output files are read separately without exporting
// the session's bearer credential to the test process.
func Command(t *testing.T, ctx context.Context, connection *websocket.Conn, script, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if err := connection.Write(ctx, websocket.MessageBinary, []byte(script+"\n")); err != nil {
		t.Fatal(err)
	}
	waitEnvironmentMarker(t, ctx, connection, marker)
}
