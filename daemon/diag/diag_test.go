package diag_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
)

// The socket's own lifecycle, which is this package's to keep.
//
// Both cases here are about a file rather than a document: a Unix socket is one,
// and the two ways it goes wrong are that it outlives the daemon or that it
// stops a restarted daemon binding at all.

// waitForSocket blocks until the socket is there, or says why it never will be.
func waitForSocket(t *testing.T, path string, done <-chan error) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("the socket stopped before it was created: %v", err)
		default:
		}

		if time.Now().After(deadline) {
			t.Fatalf("the socket at %s was never created", path)
		}
		time.Sleep(time.Millisecond)
	}
}

// The socket is removed when the daemon stops, so a stale file cannot make a
// dead node look like a live one.
func TestTheSocketGoesWithTheDaemon(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, diag.SocketName)

	ctx, cancel := context.WithCancel(t.Context())
	server := &diag.Server{Path: path, Facts: func() diag.Report { return diag.Report{} }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()

	waitForSocket(t, path, done)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}

	if _, err := os.Stat(path); err == nil {
		t.Error("the socket outlived the daemon, so a dead node would read as a live one")
	}
}

// A daemon killed with SIGKILL leaves its socket behind, and bind on an
// existing path fails — so a node that crashed once would never serve this
// again if the stale file were not cleared.
func TestAStaleSocketIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, diag.SocketName)

	var config net.ListenConfig

	stale, err := config.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatalf("make a stale socket: %v", err)
	}
	// Closed without removing the file, which is what a killed process leaves.
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the stale file is not there, so this test proves nothing: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	server := &diag.Server{Path: path, Facts: func() diag.Report { return diag.Report{Version: "7.2.0"} }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		// Serve normalizes http.ErrServerClosed after context cancellation.
		if err := <-done; err != nil {
			t.Errorf("stop diagnostic server: %v", err)
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		var dialer net.Dialer

		conn, err := dialer.DialContext(t.Context(), "unix", path)
		if err == nil {
			_ = conn.Close()

			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a stale socket file stopped the daemon serving diagnostics")
		}
		time.Sleep(time.Millisecond)
	}
}

// A mistyped DISTRIBUTED_DIAG_SOCKET must not make the daemon delete somebody's
// file. The stale-socket recovery removes a socket; anything else is refused
// with the path named, which is the same rule the node's state directory uses
// for a path that has been replaced.
func TestAFileThatIsNotASocketIsNotRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "important.txt")

	if err := os.WriteFile(path, []byte("somebody's data\n"), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	server := &diag.Server{Path: path, Facts: func() diag.Report { return diag.Report{} }}
	if err := server.Serve(t.Context()); err == nil {
		t.Fatal("the daemon served a diagnostic socket over a regular file")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the file was removed: %v", err)
	}
	if string(content) != "somebody's data\n" {
		t.Errorf("the file was rewritten: %q", content)
	}
}
