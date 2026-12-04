// Package e2e is the tests that need more than one process.
//
// Everything here builds real binaries, runs them, and talks to them the way
// the thing they are for does. They live apart from the packages they exercise
// because what they test is the seam between processes, which belongs to no
// package: a tunnel is only proved by having something at each end that does
// not know it is there.
package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// The gate for the tunnel: plain HTTP, end to end, with nothing of ours at
// either end.
//
// A stock `python -m http.server` answers, the real tunnel client carries it,
// the real hub listener terminates it, and Go's HTTP client asks. Every other
// tunnel test has one half of the pair standing in for the other; this one has
// none, which is why it is worth the subprocesses. If HTTP does not survive
// here, no amount of daemon traffic on top of it will.

const (
	// ready is how long a subprocess gets to be usable.
	ready = 30 * time.Second
	// patience is how long a request through the tunnel may take.
	patience = 20 * time.Second
)

// big is large enough to be chopped into many frames on the way through.
var big = func() []byte {
	body := make([]byte, 3*1024*1024)
	for i := range body {
		body[i] = byte(i*31 + i>>11)
	}

	return body
}()

// parallel files are distinct so a stream that delivered another's bytes is
// visible in what came back.
var parallel = func() map[string]string {
	files := make(map[string]string, 12)
	for i := range 12 {
		files[fmt.Sprintf("parallel-%d.txt", i)] = strings.Repeat(fmt.Sprintf("%d:", i), 4096)
	}

	return files
}()

func TestPlainHTTPThroughTheTunnel(t *testing.T) {
	t.Parallel()

	origin := tunnelled(t)
	client := &http.Client{Transport: &http.Transport{}, Timeout: patience}
	t.Cleanup(client.CloseIdleConnections)

	t.Run("fetches a file from a server that knows nothing about any of this", func(t *testing.T) {
		t.Parallel()

		response := get(t, client, origin+"/hello.txt")
		defer response.Body.Close() //nolint:errcheck // reading is all this needs

		if response.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", response.StatusCode)
		}
		if got := response.Header.Get("Content-Length"); got != "18" {
			t.Errorf("content-length = %q, want 18", got)
		}
		if body := read(t, response.Body); body != "hello from python\n" {
			t.Errorf("body = %q", body)
		}
	})

	t.Run("carries a body far larger than one frame, byte for byte", func(t *testing.T) {
		t.Parallel()

		response := get(t, client, origin+"/big.bin")
		defer response.Body.Close() //nolint:errcheck // reading is all this needs

		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the body: %v", err)
		}

		if len(body) != len(big) {
			t.Fatalf("length = %d, want %d", len(body), len(big))
		}
		if digest(body) != digest(big) {
			t.Error("the bytes that came back are not the bytes that went in")
		}
	})

	t.Run("keeps concurrent requests on their own streams", func(t *testing.T) {
		t.Parallel()

		var wg sync.WaitGroup
		for name, want := range parallel {
			wg.Add(1)
			go func() {
				defer wg.Done()

				response := get(t, client, origin+"/"+name)
				defer response.Body.Close() //nolint:errcheck // reading is all this needs

				if body := read(t, response.Body); body != want {
					t.Errorf("%s came back as another file's contents", name)
				}
			}()
		}
		wg.Wait()
	})

	t.Run("serves one request after another over the same port", func(t *testing.T) {
		t.Parallel()

		for range 5 {
			response := get(t, client, origin+"/hello.txt")
			body := read(t, response.Body)
			response.Body.Close() //nolint:errcheck // reading is all this needs

			if body != "hello from python\n" {
				t.Fatalf("body = %q", body)
			}
		}
	})

	t.Run("brings back a refusal as faithfully as a success", func(t *testing.T) {
		t.Parallel()

		missing := get(t, client, origin+"/nothing-here")
		missing.Body.Close() //nolint:errcheck // the status is the whole assertion
		if missing.StatusCode != http.StatusNotFound {
			t.Errorf("status = %d, want 404", missing.StatusCode)
		}

		// python's file server does not implement POST, so this is its own 501
		// and not something invented on the way through.
		request, err := http.NewRequestWithContext(t.Context(),
			http.MethodPost, origin+"/hello.txt", strings.NewReader("ignored"))
		if err != nil {
			t.Fatalf("build a request: %v", err)
		}
		request.Header.Set("Content-Type", "text/plain")

		posted, err := client.Do(request)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer posted.Body.Close() //nolint:errcheck // the status is the whole assertion

		if posted.StatusCode != http.StatusNotImplemented {
			t.Errorf("status = %d, want 501", posted.StatusCode)
		}
	})

	t.Run("lists the directory it was pointed at", func(t *testing.T) {
		t.Parallel()

		response := get(t, client, origin+"/")
		defer response.Body.Close() //nolint:errcheck // reading is all this needs

		if got := response.Header.Get("Content-Type"); !strings.Contains(got, "text/html") {
			t.Errorf("content-type = %q", got)
		}
		if body := read(t, response.Body); !strings.Contains(body, "hello.txt") {
			t.Errorf("the listing does not mention the file that is there: %q", body)
		}
	})
}

// tunnelled builds the whole arrangement and returns the hub's local origin for
// the node — what everything above the tunnel talks to.
func tunnelled(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	writeFiles(t, dir)

	files := servePython(t, dir)

	db := storetest.Open(t)

	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	mux.Handle(nodes.Path, &nodes.Enroller{Store: db, Registry: registry, Logger: quiet})
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)

	issued, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatalf("mint an enrollment token: %v", err)
	}

	probe := filepath.Join(dir, "tunnel-probe")
	build(t, "./daemon/cmd/tunnel-probe", probe)

	// Started with the test's own context, so it goes when the test does.
	run(
		t, probe,
		"--hub", "ws"+strings.TrimPrefix(hub.URL, "http")+nodes.Path,
		"--target", files,
		"--token", issued.Token,
		"--credentials", filepath.Join(dir, "probe.json"),
	)

	var base string
	waitFor(t, "the probe to enroll", func() bool {
		connected := registry.List()
		if len(connected) == 0 {
			return false
		}
		base = connected[0].BaseURL

		return true
	})

	return base
}

// writeFiles puts everything the tests ask for into the directory python will
// serve.
func writeFiles(t *testing.T, dir string) {
	t.Helper()

	write := func(name string, body []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	write("hello.txt", []byte("hello from python\n"))
	write("big.bin", big)
	for name, body := range parallel {
		write(name, []byte(body))
	}
}

// servePython starts a stock file server and returns the address it announced.
//
// The port is read off its output rather than chosen here, because a port
// picked in advance is a port something else may take first.
func servePython(t *testing.T, root string) string {
	t.Helper()

	// -u so the announcement is not sitting in a buffer, and 0 so the OS picks.
	python := exec.CommandContext(t.Context(), //nolint:gosec // the arguments are all constants
		"python3", "-u", "-m", "http.server", "0", "--bind", "127.0.0.1")
	python.Dir = root

	said, err := python.StdoutPipe()
	if err != nil {
		t.Fatalf("read python's output: %v", err)
	}
	if err := python.Start(); err != nil {
		t.Fatalf("start python: %v", err)
	}
	t.Cleanup(func() { _ = python.Wait() })

	port := make(chan string, 1)
	go func() {
		var seen bytes.Buffer
		buffer := make([]byte, 512)
		for {
			n, err := said.Read(buffer)
			seen.Write(buffer[:n])
			if found := announced.FindStringSubmatch(seen.String()); found != nil {
				port <- found[1]

				return
			}
			if err != nil {
				close(port)

				return
			}
		}
	}()

	select {
	case found, ok := <-port:
		if !ok {
			t.Fatal("python never announced a port")
		}

		return "127.0.0.1:" + found
	case <-time.After(ready):
		t.Fatal("python never announced a port in time")

		return ""
	}
}

// announced is python's "Serving HTTP on 127.0.0.1 port 41235 (...)" line.
var announced = regexp.MustCompile(`port (\d+)`)

// build compiles a command into `into`.
//
// Built here rather than taken from `make build`, because the tests run before
// the build does and a stale binary would prove something about last week.
func build(t *testing.T, pkg, into string) {
	t.Helper()

	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("find the repository: %v", err)
	}

	//nolint:gosec // pkg and into are this file's own constants
	compile := exec.CommandContext(t.Context(), "go", "build", "-o", into, pkg)
	compile.Dir = repo
	if output, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, output)
	}
}

// run starts a command that is expected to outlive the call, and stops it when
// the test ends.
func run(t *testing.T, command string, args ...string) {
	t.Helper()

	//nolint:gosec // the command is one this test just built
	child := exec.CommandContext(t.Context(), command, args...)
	// Killed rather than asked: the test's context is cancelled during cleanup
	// and there is nothing left for a polite shutdown to do.
	child.Cancel = func() error { return child.Process.Kill() }

	if err := child.Start(); err != nil {
		t.Fatalf("start %s: %v", command, err)
	}
	t.Cleanup(func() { _ = child.Wait() })
}

// waitFor polls until something is true, which is the only synchronisation
// available across a process boundary.
func waitFor(t *testing.T, whatFor string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(ready)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", whatFor)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func get(t *testing.T, client *http.Client, url string) *http.Response {
	t.Helper()

	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build a request: %v", err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}

	return response
}

func read(t *testing.T, body io.Reader) string {
	t.Helper()

	all, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}

	return string(all)
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)

	return hex.EncodeToString(sum[:])
}
