package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A node remembers its hub in credentials.json, and that is where the hub comes
// from when nothing in the environment says.
//
// It matters because a container has no environment file at all: it is
// configured by `-e`. It already keeps this file — it is what makes a restarted
// one the same node — so it remembers where it enrolled as well as who it is.
func TestANodeDialsTheHubItsCredentialRemembers(t *testing.T) {
	ctx := t.Context()
	var cancel context.CancelFunc
	// Native CLI initialization precedes enrollment. Bound this event wait by
	// the package test deadline, reserving its ordinary shutdown interval.
	if deadline, bounded := t.Deadline(); bounded {
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-testTimeout))
	} else {
		// An explicit `go test -timeout=0` also disables this fixture's deadline.
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	presented := make(chan string, 1)
	var handlers sync.WaitGroup

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)

			return
		}
		defer ws.CloseNow() //nolint:errcheck // the assertion below is what matters

		if _, _, err := ws.Read(ctx); err != nil {
			// Fixture shutdown cancels upgraded connections deliberately.
			if ctx.Err() == nil {
				t.Errorf("read enrollment: %v", err)
			}
			return
		}

		select {
		case presented <- strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "):
		case <-ctx.Done():
			return
		}

		answer, err := json.Marshal(protocol.EnrollResponse{
			NodeID: "nod_remembered", Credential: "ndc_remembered",
		})
		if err != nil {
			t.Errorf("encode: %v", err)

			return
		}
		if err := ws.Write(ctx, websocket.MessageText, answer); err != nil {
			// Cancellation during fixture shutdown is expected, not an enrollment failure.
			if ctx.Err() == nil {
				t.Errorf("write enrollment response: %v", err)
			}
			return
		}

		<-ctx.Done()
	}))
	defer func() {
		cancel()
		hub.Close()
		// httptest does not join connections hijacked by WebSocket upgrades.
		handlers.Wait()
	}()

	dir := t.TempDir()
	projectDir := t.TempDir()
	credentials := filepath.Join(dir, "credentials.json")
	if err := hublink.SaveCredentials(credentials,
		hublink.Credentials{
			Hub: hub.URL, NodeID: "nod_remembered", Credential: "ndc_remembered",
		}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	remembered, err := os.ReadFile(credentials)
	if err != nil {
		t.Fatalf("read saved credentials: %v", err)
	}

	// Nothing names the hub. DISTRIBUTED_HUB is cleared explicitly, because a
	// machine that happens to have one set would make this pass for the wrong
	// reason.
	t.Setenv("DISTRIBUTED_HUB", "")

	done := make(chan error, 1)
	finished := false
	stop := func() {
		cancel()
		if !finished {
			finished = true
			if err := <-done; err != nil {
				t.Errorf("run: %v", err)
			}
		}
	}
	// Join serve on failure too, before t.TempDir removes the diagnostic directory.
	t.Cleanup(stop)
	go func() {
		done <- run(ctx, []string{
			"serve", "--addr", "127.0.0.1:0", "--credentials", credentials,
			"--project-dir", projectDir,
		}, io.Discard, io.Discard)
	}()

	select {
	case secret := <-presented:
		if secret != "ndc_remembered" {
			t.Error("node did not present its remembered credential")
		}
	case err := <-done:
		finished = true
		t.Fatalf("the node stopped before presenting its remembered credential: %v", err)
	case <-ctx.Done():
		t.Fatalf("waiting for the remembered credential: %v", ctx.Err())
	}

	stop()
	handlers.Wait()

	// A returned `serve` has finished with this directory. The diagnostic
	// socket is the one thing here a goroutine used to remove after the
	// command had already returned, which left the socket behind on the way
	// out and made this test's own cleanup a race.
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the credential directory: %v", err)
	}
	// serve and its upgraded handlers are joined above; no asynchronous writer
	// may still own this fixture directory.
	if len(left) != 1 || left[0].Name() != "credentials.json" {
		t.Fatalf("serve returned unexpected credential-directory entries: %v", left)
	}
	preserved, err := os.ReadFile(credentials)
	if err != nil {
		t.Fatalf("read preserved credentials after shutdown: %v", err)
	}
	if !bytes.Equal(remembered, preserved) {
		t.Fatal("serve changed its remembered credentials")
	}
}

// Which is why the reset message changed. It used to say the node would enrol as
// a new one when it next started; with credentials.json gone there is no hub to
// dial and no token to present, so it comes up unclaimed and silent unless
// somebody tells it where to go.
func TestResetSaysTheNodeHasNoHubLeftEither(t *testing.T) {
	dir := t.TempDir()

	var stdout bytes.Buffer
	err := run(t.Context(),
		[]string{"reset", "--credentials", filepath.Join(dir, "credentials.json"), "--data-dir", t.TempDir()}, &stdout, io.Discard)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}

	said := stdout.String()
	if strings.Contains(said, "will enrol as a new one") {
		t.Errorf("said %q, which is not true without a hub or a token", said)
	}
	if !strings.Contains(said, "distributed-node enroll") {
		t.Errorf("said %q, want it to name the way back", said)
	}
}
