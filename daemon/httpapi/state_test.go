package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// What a node says about itself, which is the hub's only way to know a machine
// can do the job before it asks it to.
//
// The directory checks are done against real directories rather than a mocked
// filesystem, and the unwritable one is unwritable for everybody: a file where
// a directory should be. Permission bits would have made this a test that
// passes as a person and fails in a container running as root, which is the
// worst kind — it would have gone green here and never run in CI.

func TestHealthReportsAWritableProjectDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "projects")
	started := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

	var health protocol.Health
	get(t, serverWith(t, dir, started), "/health", &health)

	if health.ProjectDir != dir {
		t.Errorf("project dir = %q, want %q", health.ProjectDir, dir)
	}
	if !health.Writable {
		t.Errorf("writable = false (%q), want true", health.Trouble)
	}
	if health.Trouble != "" {
		t.Errorf("trouble = %q, want none", health.Trouble)
	}
	if health.FreeBytes == 0 {
		t.Error("free bytes = 0, want the room left on a filesystem that exists")
	}
	if !health.StartedAt.Equal(started) {
		t.Errorf("started at = %s, want %s", health.StartedAt, started)
	}
	// Created by the check, because a node that has been told where projects go
	// and has not made the directory yet is a node that will make it. The check
	// is the same act as the clone, so it leaves the same thing behind.
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the project directory was not created: %v", err)
	}
}

func TestHealthSaysWhyItCannotWrite(t *testing.T) {
	t.Parallel()

	// A file where the directory should be. Unwritable for root as well, which
	// is what makes this test mean the same thing everywhere it runs.
	blocked := filepath.Join(t.TempDir(), "projects")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write the file in the way: %v", err)
	}

	var health protocol.Health
	get(t, serverWith(t, blocked, time.Now()), "/health", &health)

	if health.Writable {
		t.Fatal("writable = true, want false: the project directory is a file")
	}
	if health.Trouble == "" {
		t.Error("trouble is empty, and an operator has to be told what to fix")
	}
	// Nothing, rather than the size of the disk that file happens to be on.
	// Statfs answers perfectly well about a regular file, so a machine with
	// nowhere to put projects would otherwise report room it cannot use.
	if health.FreeBytes != 0 {
		t.Errorf("free bytes = %d, want 0: there is nowhere here to put anything",
			health.FreeBytes)
	}
}

func TestHealthOnANodeToldNothing(t *testing.T) {
	t.Parallel()

	var health protocol.Health
	get(t, serverWith(t, "", time.Now()), "/health", &health)

	if health.Writable {
		t.Error("writable = true, want false: there is nowhere to write")
	}
	if health.Trouble == "" {
		t.Error("a node with no project directory should say so")
	}
	if health.FreeBytes != 0 {
		t.Errorf("free bytes = %d, want 0: there is no directory to ask about", health.FreeBytes)
	}
}

// Not parallel: it replaces this process's PATH, which is one PATH shared by
// every test in the package.
func TestInventoryReportsTheCheckoutCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	server := serverWith(t, filepath.Join(t.TempDir(), "projects"), time.Now())

	var missing protocol.Inventory
	get(t, server, "/inventory", &missing)
	if missing.Checkout.Command != "gh repo clone" {
		t.Errorf("command = %q, want the argv it was configured with", missing.Checkout.Command)
	}
	if missing.Checkout.Present {
		t.Error("present = true, want false: gh is not on this PATH")
	}

	install(t, dir, "gh")

	var found protocol.Inventory
	get(t, server, "/inventory", &found)
	if !found.Checkout.Present {
		t.Error("present = false after gh was installed, want true")
	}
}

// serverWith is a node API over a real node, with the project directory and
// start time a test cares about.
func serverWith(t *testing.T, projectDir string, started time.Time) *httptest.Server {
	t.Helper()

	n, err := node.New(node.Config{
		ID:   "nod_state",
		Cols: 80,
		Rows: 24,
	})
	if err != nil {
		t.Fatalf("new node: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	server := httptest.NewServer((&httpapi.Server{
		Node:      n,
		Token:     testToken,
		Projects:  &projects.Checkout{Dir: projectDir, Argv: []string{"gh", "repo", "clone"}},
		StartedAt: started,
	}).Handler())
	t.Cleanup(server.Close)

	return server
}

// install puts an executable of that name on the PATH this test set.
func install(t *testing.T, dir, name string) {
	t.Helper()

	testexec.Write(t, filepath.Join(dir, name), "#!/bin/sh\n")
}

// get asks the node API a question, as the hub does, and reads the answer.
func get(t *testing.T, server *httptest.Server, path string, into any) {
	t.Helper()

	answer := do(t, server, http.MethodGet, path, nil)
	defer func() { _ = answer.Body.Close() }()

	if answer.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", path, answer.StatusCode)
	}
	if err := json.NewDecoder(answer.Body).Decode(into); err != nil {
		t.Fatalf("read the answer to GET %s: %v", path, err)
	}
}
