package fleetagent

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
)

func TestGuestIndependentMachineSockets(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	finished := make(chan error, 1)
	go func() { err := RunGuest(ctx, root, writer); finished <- errors.Join(err, writer.CloseWithError(err)) }()
	defer reader.Close() //nolint:errcheck // test announcement pipe.
	defer writer.Close() //nolint:errcheck // test announcement pipe.
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, AnnouncementPrefix) {
		t.Fatal("unexpected helper announcement")
	}
	address := "127.0.0.1:" + strings.TrimSpace(strings.TrimPrefix(line, AnnouncementPrefix))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := ConnectGuest(ctx, conn); err != nil {
		t.Fatal(err)
	}
	a, open := wireFixture(t)
	broker := &Broker{Open: open}
	peer := NewPeer(ctx, conn, broker.Handle)
	target := testTarget(t, "one")
	target.PublicKey = a.key.PublicKey
	second := target
	second.ID = "two"
	packet, err := peer.Call(ctx, Packet{Operation: "configure", Targets: []fleet.Target{target, second}})
	if err != nil {
		t.Fatal(err)
	}
	if packet.Path == "" {
		t.Fatal("helper returned entries before publishing files")
	}
	config, err := os.ReadFile(packet.Path)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{fleet.TargetAgentPath(filepath.Join(root, "agents"), "one"), fleet.TargetAgentPath(filepath.Join(root, "agents"), "two")}
	for _, path := range paths {
		if !strings.Contains(string(config), path) {
			t.Fatal("config did not use per-machine agent")
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatal("guest agent socket is not private")
		}
	}
	proveIndependentClients(t, ctx, paths, a)
	again, err := peer.Call(ctx, Packet{Operation: "configure", Targets: []fleet.Target{target, second}})
	if err != nil {
		t.Fatal(err)
	}
	if again.Path != packet.Path {
		t.Fatal("unchanged inventory created another public generation")
	}
	for _, label := range []string{"aliases", "description"} {
		if label == "aliases" {
			target.Aliases = []string{"primary", "production"}
		} else {
			target.Description = "Production machine"
		}
		labeled, err := peer.Call(ctx, Packet{Operation: "configure", Targets: []fleet.Target{target, second}})
		if err != nil {
			t.Fatal(err)
		}
		if labeled.Path != packet.Path {
			t.Fatalf("changed %s created another guest public generation", label)
		}
	}
	reduced, err := peer.Call(ctx, Packet{Operation: "configure", Targets: []fleet.Target{second}})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(reduced.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "Host fleet-one\n") || !strings.Contains(string(updated), "Host fleet-two\n") {
		t.Fatal("live inventory refresh did not replace the public target set")
	}
	if _, err := os.Lstat(paths[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed machine kept an agent socket: %v", err)
	}
	if _, err := os.Stat(paths[1]); err != nil {
		t.Fatal("unchanged machine lost its live agent socket")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := broker.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("guest helper did not retire")
	}
}
