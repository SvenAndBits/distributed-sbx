package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
)

// The diagnostic socket, from the assembled daemon.
//
// The command is the only place the node is put together, so this is the one
// test that proves the socket is actually served by a running node rather than
// by a `diag.Server` a test constructed. What it asserts is the thing the
// doctor depends on: that the report describes *this* daemon — the address it
// really bound, which is not the address it was asked for, since the test asks
// for port 0.
func TestServePublishesItsDiagnostics(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// A short path on purpose: a Unix socket is capped at about 104 bytes and a
	// test's own temporary directory spends most of that on its name.
	socket := filepath.Join(t.TempDir(), "d.sock")
	t.Setenv(diag.SocketEnv, socket)

	stdout := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, []string{
			"serve", "--addr", "127.0.0.1:0",
			"--credentials", filepath.Join(t.TempDir(), "credentials.json"),
			"--project-dir", t.TempDir(),
		}, stdout, io.Discard)
	}()

	addr, _ := stdout.waitForAnnouncement(t)

	report := waitForReport(t, socket)

	if report.Listener != addr {
		t.Errorf("the socket reports listener %q, and the daemon announced %q", report.Listener, addr)
	}
	if report.InstanceID == "" {
		t.Error("the report carries no instance id, so a restart loop is invisible")
	}
	if report.StartedAt.IsZero() {
		t.Error("the report carries no start time")
	}

	// No hub was named, so this node is connected to nothing and says so
	// rather than claiming a state it cannot have.
	if report.Connection.Connected {
		t.Error("a node with no hub reports itself connected")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stop node: %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the daemon did not stop")
	}

	// And the socket goes with it, so a dead node cannot read as a live one.
	//
	// Polled rather than asserted once: `run` returning means the daemon's own
	// servers are down, not that the diagnostic goroutine has finished tidying
	// up after itself. A single Stat here passes because the API server happens
	// to take longer to drain, which is a race this test would lose on a
	// machine where it does not.
	deadline := time.Now().Add(testTimeout)
	for {
		if _, err := os.Stat(socket); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the diagnostic socket outlived the daemon")
		}
		time.Sleep(time.Millisecond)
	}
}

// waitForReport asks the socket until it answers, or the test times out.
func waitForReport(t *testing.T, socket string) diag.Report {
	t.Helper()

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, "unix", socket)
		},
	}}

	deadline := time.Now().Add(testTimeout)
	for {
		response, err := client.Get("http://node/") //nolint:noctx // the test's own deadline bounds this
		if err == nil {
			defer func() { _ = response.Body.Close() }()

			var report diag.Report
			if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
				t.Fatalf("decode the report: %v", err)
			}

			return report
		}

		if time.Now().After(deadline) {
			t.Fatalf("the diagnostic socket at %s never answered: %v", socket, err)
		}
		time.Sleep(time.Millisecond)
	}
}
