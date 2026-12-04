//go:build sandboxvm

package smoke

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

// cloneToken is the credential the git server demands. Every assertion about
// where it must not appear is written against this value.
const cloneToken = "s3cret-clone-token-8f2c1d"

// gitRepo builds a repository with one commit on main and returns its path.
func gitRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "suite@example.com")
	run("config", "user.name", "The Suite")
	if err := os.WriteFile(dir+"/README.md", []byte("the repository the topic is born from\n"), 0o644); err != nil {
		t.Fatalf("writing the fixture: %v", err)
	}
	run("add", "README.md")
	run("commit", "-m", "the first commit")
	return dir
}

// serveRepo serves a repository over git's smart HTTP protocol behind a
// credential, and answers the URL the guest clones from.
//
// Everything unauthenticated is refused, so a clone that lands proves the token
// reached the server — and it could only have got there through the runtime's
// wire substitution, since the guest holds a placeholder. The URL names the
// runtime's host alias: the runtime substitutes an exact-host secret only
// toward a destination the guest can prove, and a raw IP proves nothing. The
// VM's explicit host-alias mapping routes both guest families to IPv4 loopback.
func serveRepo(t *testing.T, repo, token string) string {
	t.Helper()

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening for the guest: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: repositoryHTTP(t, repo, token)}
	go func() { _ = server.Serve(listener) }()
	// Close the upstream before repositoryHTTP's diagnostic cleanup runs.
	t.Cleanup(func() { _ = server.Close() })
	return fmt.Sprintf("http://%s:%d/topic.git", vm.RuntimeHostAlias, port)
}

// repositoryHTTP is the shared smart-HTTP Git upstream for the plain GitHub
// fixture and the TLS GitLab deployment fixture.
func repositoryHTTP(t *testing.T, repo, token string) http.Handler {
	t.Helper()

	// The handlers run on the server's goroutines, which outlive a step that
	// fails early; they record, and the recording is read once the server is
	// shut.
	var (
		mu       sync.Mutex
		problems []string
	)
	failed := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, problem := range problems {
			t.Errorf("the git server: %s", problem)
		}
	})

	uploadPack := func(w http.ResponseWriter, r *http.Request, args ...string) {
		cmd := exec.Command("git", append([]string{"upload-pack"}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		if version := r.Header.Get("Git-Protocol"); version != "" {
			cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+version)
		}
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			unzipped, err := gzip.NewReader(r.Body)
			if err != nil {
				failed("reading a gzipped request: %v", err)
				return
			}
			defer unzipped.Close()
			body = unzipped
		}
		cmd.Stdin = body
		cmd.Stdout = w
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			failed("git upload-pack: %v: %s", err, stderr.String())
		}
	}

	authenticated := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, password, ok := r.BasicAuth(); !ok || password != token {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/topic.git/info/refs", authenticated(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("service") != "git-upload-pack" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		header := "# service=git-upload-pack\n"
		fmt.Fprintf(w, "%04x%s0000", len(header)+4, header)
		uploadPack(w, r, "--stateless-rpc", "--advertise-refs", repo)
	}))
	mux.HandleFunc("/topic.git/git-upload-pack", authenticated(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		uploadPack(w, r, "--stateless-rpc", repo)
	}))

	return mux
}

// cloneSecret shapes the server's URL and a token into the create-time secret
// the production path registers.
func cloneSecret(t *testing.T, repoURL, token string) *vm.CloneSecret {
	t.Helper()

	secret, err := vm.NewCloneSecret(repoURL, token)
	if err != nil {
		t.Fatalf("shaping the clone secret for %s: %v", repoURL, err)
	}
	return secret
}

// recorder collects what a preparation or a reset reports. It is called back
// on the preparation's own goroutine, so it is guarded.
type recorder struct {
	mu   sync.Mutex
	seen []vm.Progress
}

func (r *recorder) report(p vm.Progress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, p)
}

// phases is each phase once, in the order it was first reported.
func (r *recorder) phases() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var order []string
	for _, p := range r.seen {
		if len(order) == 0 || order[len(order)-1] != p.Phase {
			order = append(order, p.Phase)
		}
	}
	return order
}

func (r *recorder) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var b strings.Builder
	for _, p := range r.seen {
		b.WriteString(p.Phase)
		b.WriteString(p.Output)
	}
	return b.String()
}

// awaitFixtureExit waits for a guest fixture whose stdin the step has closed,
// its signal to finish, to exit 0.
//
// A step never closes the handle of a guest process that is still running:
// closing it has the runtime kill the process, and the step would no longer
// prove the fixture finished its work.
func awaitFixtureExit(t *testing.T, ctx context.Context, handle *microsandbox.ExecHandle) {
	t.Helper()

	var stderr bytes.Buffer
	exited := false
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			t.Fatalf("waiting for the fixture to exit: %v; its stderr:\n%s", err, stderr.Bytes())
		}
		switch event.Kind {
		case microsandbox.ExecEventStderr:
			stderr.Write(event.Data)
		case microsandbox.ExecEventExited:
			if event.ExitCode != 0 {
				t.Fatalf("the guest fixture exited %d: %s", event.ExitCode, stderr.Bytes())
			}
			exited = true
		case microsandbox.ExecEventFailed:
			t.Fatalf("the guest fixture failed: %+v", event.Failure)
		case microsandbox.ExecEventDone:
			if !exited {
				t.Fatalf("the guest fixture's stream ended without its exit: %s", stderr.Bytes())
			}
			return
		}
	}
}

// endFixture closes a guest fixture's stdin, its signal to finish, and waits
// for it to exit 0.
func endFixture(t *testing.T, ctx context.Context, handle *microsandbox.ExecHandle) {
	t.Helper()

	stdin := handle.TakeStdin()
	if stdin == nil {
		t.Fatal("the guest fixture has no stdin")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	awaitFixtureExit(t, ctx, handle)
}

// startupLine is the first line a guest fixture prints on stdout.
func startupLine(t *testing.T, ctx context.Context, handle *microsandbox.ExecHandle) string {
	t.Helper()

	var line bytes.Buffer
	for !bytes.Contains(line.Bytes(), []byte{'\n'}) {
		event, err := handle.Recv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		switch event.Kind {
		case microsandbox.ExecEventStarted:
		case microsandbox.ExecEventStdout:
			line.Write(event.Data)
		default:
			t.Fatalf("the guest fixture's startup: %+v %s", event, event.Data)
		}
	}
	return line.String()
}
