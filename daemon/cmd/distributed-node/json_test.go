package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestEveryProductCommandDeclaresJSONSupport(t *testing.T) {
	t.Parallel()

	root := newRoot(io.Discard, io.Discard, strings.NewReader(""))
	for _, cmd := range root.Commands() {
		if policy := cmd.Annotations[jsonAnnotation]; policy != "true" && policy != "false" {
			t.Errorf("%s has no explicit JSON output policy", cmd.Name())
		}
	}
}

func TestJSONErrorsAreOneDocumentOnStdout(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "not-a-command"},
		{"stats", "unexpected", "--json"},
		{"sandbox-capability", "--bad", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runWith(t.Context(), args, &stdout, &stderr, strings.NewReader(""))
			if err == nil {
				t.Fatal("run succeeded")
			}
			if displayError(err) {
				t.Fatalf("error was not marked rendered: %v", err)
			}
			var problem protocol.ErrorResponse
			if decodeErr := json.Unmarshal(stdout.Bytes(), &problem); decodeErr != nil {
				t.Fatalf("stdout is not one JSON error: %v: %q", decodeErr, stdout.String())
			}
			if problem.Error == "" {
				t.Fatal("JSON error is empty")
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("writer closed") }

type partialWriter struct {
	bytes.Buffer
	writes int
}

func (w *partialWriter) Write(value []byte) (int, error) {
	w.writes++
	n, _ := w.Buffer.Write(value)
	return n, errors.New("writer closed")
}

func TestJSONWriterFailureIsReturned(t *testing.T) {
	err := run(t.Context(), []string{"--json", "--version"}, failingWriter{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "writer closed") {
		t.Fatalf("error = %v", err)
	}
}

func TestJSONDoesNotAppendAnErrorAfterAPartialWriteFailure(t *testing.T) {
	stdout := &partialWriter{}
	err := run(t.Context(), []string{"--json", "--version"}, stdout, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "writer closed") {
		t.Fatalf("error = %v", err)
	}
	if stdout.writes != 1 {
		t.Fatalf("writes = %d, want 1", stdout.writes)
	}
}

func TestJSONFlagUsedAsAStringValueDoesNotEnableJSON(t *testing.T) {
	var stdout bytes.Buffer
	err := run(t.Context(), []string{"serve", "--project-dir", "--json", "unexpected"}, &stdout, io.Discard)
	if err == nil {
		t.Fatal("serve accepted a positional argument")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestJSONVersionAndReset(t *testing.T) {
	var versionOut bytes.Buffer
	if err := run(t.Context(), []string{"--json", "--version"}, &versionOut, io.Discard); err != nil {
		t.Fatal(err)
	}
	if want := `{"version":"` + version + `"}
`; versionOut.String() != want {
		t.Errorf("version = %q, want %q", versionOut.String(), want)
	}

	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte("identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	var resetOut bytes.Buffer
	if err := run(t.Context(), []string{"--json", "reset", "--credentials", credentials, "--data-dir", t.TempDir()},
		&resetOut, io.Discard); err != nil {
		t.Fatal(err)
	}
	var reset resetResult
	if err := json.Unmarshal(resetOut.Bytes(), &reset); err != nil {
		t.Fatal(err)
	}
	if reset.Credentials != credentials || !reset.Deleted {
		t.Errorf("reset = %+v", reset)
	}
}

func TestJSONServeAnnouncesOneStartupObject(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, []string{
			"--json", "serve", "--addr", "127.0.0.1:0", "--guest-listener",
			"--credentials", filepath.Join(t.TempDir(), "credentials.json"),
			"--project-dir", t.TempDir(),
		}, out, io.Discard)
	}()

	var started serveResult
	select {
	case raw := <-out.writes:
		if err := json.Unmarshal([]byte(raw), &started); err != nil {
			t.Fatalf("startup is not JSON: %v: %q", err, raw)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for JSON startup")
	}
	if started.NodeID == "" || started.Token == "" || started.Credentials == "" {
		t.Fatalf("startup = %+v", started)
	}
	// The guest listener is the second socket a sandbox-capable node opens, and
	// it is in the object the same way it is on the human line.
	if !strings.HasPrefix(started.GuestAPI, "http://127.0.0.1:") {
		t.Errorf("guestApi = %q, want the guest listener's address", started.GuestAPI)
	}
	if status := get(t, started.Endpoint+"/health", started.Token, nil); status != http.StatusOK {
		t.Errorf("GET /health = %d, want 200", status)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve returned %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("serve did not stop")
	}
}
