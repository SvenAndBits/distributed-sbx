package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

const testTimeout = 10 * time.Second

func TestVersionFlagPrintsVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if err := run(t.Context(), []string{"--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}

	if got := strings.TrimSpace(stdout.String()); got != version {
		t.Errorf("stdout = %q, want %q", got, version)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// The bare binary is help and nothing else, and it says so successfully: the
// root has no Run, so there is no daemon behind it any more.
//
// Worth pinning because it is the one quiet way this break can bite. A wrong
// flag fails loudly, but an ExecStart or a supervisor entry still running the
// binary with no verb now exits 0 without serving, which looks like health to
// whatever is watching. If that is ever to change, it should change on purpose.
func TestTheBareBinaryPrintsHelpAndDoesNotServe(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if err := run(t.Context(), []string{}, &stdout, &stderr); err != nil {
		t.Fatalf("run with no arguments: %v", err)
	}

	said := stdout.String()
	for _, want := range []string{"serve", "enroll", "reset", "Usage:"} {
		if !strings.Contains(said, want) {
			t.Errorf("help did not mention %q; it said %q", want, said)
		}
	}
	// Nothing was served, so nothing announced an address or a token.
	if strings.Contains(said, "serving on") {
		t.Errorf("the bare binary served: %q", said)
	}
}

func TestUnknownFlagIsAnError(t *testing.T) {
	if err := run(t.Context(), []string{"serve", "--nope"}, io.Discard, io.Discard); err == nil {
		t.Fatal("run with unknown flag: got nil error, want failure")
	}
}

// The daemon takes no positional arguments. Accepting them silently would
// invite the old "distributed-node -- cat" shape, which no longer means
// anything now that harnesses are named rather than spelled out.
func TestPositionalArgumentsAreAnError(t *testing.T) {
	args := []string{"serve", "--addr", "127.0.0.1:0", "--project-dir", t.TempDir(), "--", "cat"}
	if err := run(t.Context(), args, io.Discard, io.Discard); err == nil {
		t.Fatal("run with positional arguments: got nil error, want failure")
	}
}

// The one setting a node cannot be given a default for, refused on the way up.
//
// The address is one no daemon can bind, and the complaint is still about the
// directory: that is the whole of what this proves over the assertion below it.
// A check made after the listen would answer about the port instead, and a
// daemon that took a port and then refused to run has already told a caller it
// was there.
//
// The environment is cleared for the reason enroll_test's does it — a developer
// who exports this gets different behaviour from CI. Here it would be worse
// than a wrong answer: with a directory to run in, `serve` binds and blocks
// until its context ends, and this one ends when the test returns.
func TestServeRefusesWithNoProjectDirectory(t *testing.T) {
	t.Setenv("DISTRIBUTED_PROJECT_DIR", "")

	err := run(t.Context(),
		[]string{"serve", "--addr", "127.0.0.1:not-a-port"}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("the daemon started with nowhere to keep its projects")
	}
	if !strings.Contains(err.Error(), "DISTRIBUTED_PROJECT_DIR") {
		t.Errorf("error = %v, want it to name the setting rather than the address", err)
	}
}

// The data root is where the runtime keeps sandboxes; a relative one would
// depend on the daemon's working directory, so it is refused before the port.
func TestServeRefusesARelativeDataDirectory(t *testing.T) {
	t.Setenv(setup.DataDirEnv, "sandbox-data")

	err := run(t.Context(),
		[]string{"serve", "--addr", "127.0.0.1:not-a-port", "--project-dir", t.TempDir()}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("the daemon started with a relative data directory")
	}
	if !strings.Contains(err.Error(), setup.DataDirEnv) || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("error = %v, want it to state the data directory requirement rather than the address", err)
	}
}

// A configured data directory must exist; the node does not start without it
// and does not create it.
func TestServeRefusesAConfiguredDataDirectoryThatIsNotThere(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv(setup.DataDirEnv, missing)

	err := run(t.Context(),
		[]string{"serve", "--addr", "127.0.0.1:not-a-port", "--project-dir", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("serve with a missing data directory: %v; want a refusal naming %s", err, missing)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("serve created %s: %v", missing, statErr)
	}
}

func TestServeRefusesALogLevelThatIsNotOne(t *testing.T) {
	args := []string{"serve", "--log-level", "chatty", "--project-dir", t.TempDir()}
	err := run(t.Context(), args, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("the daemon started with a log level that is not one")
	}
	if !strings.Contains(err.Error(), "chatty") {
		t.Errorf("error = %v, want it to name the level it refused", err)
	}
}

// A Homebrew node is configured by the file its service names with --env-file,
// and what that file says reaches the flags the way an environment would.
//
// Not parallel: loading the file sets an environment variable, which the whole
// process shares. t.Setenv puts it back afterwards.
func TestServeReadsTheEnvFileItIsNamed(t *testing.T) {
	t.Setenv("DISTRIBUTED_LOG", "")
	envFile := filepath.Join(t.TempDir(), "node.env")
	if err := os.WriteFile(envFile, []byte("DISTRIBUTED_LOG=chatty\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// An address nothing can bind, so a level that went unread fails here
	// rather than serving.
	args := []string{"serve", "--env-file", envFile, "--project-dir", t.TempDir(), "--addr", "127.0.0.1:not-a-port"}
	err := run(t.Context(), args, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "chatty") {
		t.Fatalf("serve refused with %v, want the file's level named", err)
	}
}

// The SBX-17 bounds are refused loudly when malformed — from the flag and
// from the environment alike — never quietly replaced by their defaults.
func TestServeRefusesMalformedSandboxBounds(t *testing.T) {
	dir := t.TempDir()

	err := run(t.Context(),
		[]string{"serve", "--project-dir", dir, "--sandbox-max-vms", "many"},
		io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--sandbox-max-vms") {
		t.Errorf("error = %v, want the cap flag named", err)
	}

	t.Setenv("DISTRIBUTED_SANDBOX_IDLE_HOURS", "-1")
	err = run(t.Context(), []string{"serve", "--project-dir", dir}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--sandbox-idle-hours") {
		t.Errorf("error = %v, want the idle flag named", err)
	}

	// ParseFloat accepts these spellings; a threshold must not.
	for _, hours := range []string{"NaN", "+Inf", "-Inf"} {
		err = run(t.Context(),
			[]string{"serve", "--project-dir", dir, "--sandbox-idle-hours", hours},
			io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--sandbox-idle-hours") {
			t.Errorf("hours %q: error = %v, want the idle flag named", hours, err)
		}
	}
}

func TestServeRejectsAnUnusableAddress(t *testing.T) {
	args := []string{"serve", "--addr", "127.0.0.1:not-a-port", "--project-dir", t.TempDir()}
	if err := run(t.Context(), args, io.Discard, io.Discard); err == nil {
		t.Fatal("serve on a bad address: got nil error, want failure")
	}
}

// syncBuffer collects the command's stdout while it runs on another goroutine.
type syncBuffer struct {
	writes chan string

	// seen is everything taken off writes so far. Kept on the buffer so that a
	// second wait does not have to re-read what the first one consumed.
	seen strings.Builder
}

func newSyncBuffer() *syncBuffer { return &syncBuffer{writes: make(chan string, 8)} }

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.writes <- string(p)
	return len(p), nil
}

var (
	announcement = regexp.MustCompile(`serving on http://(\S+)\ntoken (\S+)`)
	guestLine    = regexp.MustCompile(`guest API on http://(\S+)`)
)

// waitForAnnouncement reads stdout until the command says where it is listening
// and with what credential. That announcement is the only way an operator — or
// this test — learns either, since both default to something generated.
func (b *syncBuffer) waitForAnnouncement(t *testing.T) (addr, token string) {
	t.Helper()

	match := b.waitFor(t, announcement)

	return match[1], match[2]
}

// waitFor reads stdout until it has said something matching, and returns the
// submatches.
func (b *syncBuffer) waitFor(t *testing.T, what *regexp.Regexp) []string {
	t.Helper()

	for {
		if match := what.FindStringSubmatch(b.seen.String()); match != nil {
			return match
		}

		select {
		case chunk := <-b.writes:
			b.seen.WriteString(chunk)
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %s; saw %q", what, b.seen.String())
		}
	}
}

// The command is the only place the daemon is assembled, so this is the one
// test that proves the assembled thing works: a real process, on a real port,
// answering real authenticated requests.
func TestServeExposesTheAuthenticatedAPI(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdout := newSyncBuffer()
	done := make(chan error, 1)
	credentials := filepath.Join(t.TempDir(), "credentials.json")

	go func() {
		done <- run(ctx, []string{
			"serve", "--addr", "127.0.0.1:0", "--credentials", credentials,
			"--project-dir", t.TempDir(),
		}, stdout, io.Discard)
	}()

	addr, token := stdout.waitForAnnouncement(t)

	// Without the generated token the API is closed, which is what makes a node
	// safe to run on a machine other people can reach.
	if status := get(t, "http://"+addr+"/health", "", nil); status != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET /health = %d, want 401", status)
	}

	var health protocol.Health
	if status := get(t, "http://"+addr+"/health", token, &health); status != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200", status)
	}

	// A signal must bring the whole thing down.
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("run did not return after cancellation")
	}
}

// A packaged node is configured by the environment: its unit reads an
// `EnvironmentFile`, and an operator who has to override `ExecStart` to change
// one setting has been given a package that does not work.
//
// Proved on the address, because that is the one setting the daemon announces —
// so this is the environment reaching all the way through to a real socket
// rather than a flag being read back to itself.
func TestFlagsFallBackToTheEnvironment(t *testing.T) {
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	free := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("release the port: %v", err)
	}

	t.Setenv("DISTRIBUTED_ADDR", free)
	t.Setenv("DISTRIBUTED_CREDENTIALS", filepath.Join(t.TempDir(), "credentials.json"))
	t.Setenv("DISTRIBUTED_PROJECT_DIR", t.TempDir())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdout := newSyncBuffer()
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve"}, stdout, io.Discard) }()

	if addr, _ := stdout.waitForAnnouncement(t); addr != free {
		t.Errorf("serving on %q, want the address from the environment, %q", addr, free)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("run did not return after cancellation")
	}
}

// A node given a hub enrolls with it and hands back a way in. This is the whole
// point of the --hub flag, so it is checked against a real socket rather than by
// reading the flag back.
func TestServeEnrollsWithTheHubItIsGiven(t *testing.T) {
	enrolled := make(chan protocol.EnrollRequest, 1)
	reconnect := make(chan struct{})

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret := r.Header.Get("Authorization")
		if secret != "Bearer enr_token" && secret != "Bearer ndc_issued" {
			t.Errorf("Authorization = %q, want the enrollment token or issued credential", secret)
		}

		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer ws.CloseNow() //nolint:errcheck // the assertions below are what matter

		_, raw, err := ws.Read(r.Context())
		if err != nil {
			return
		}

		var described protocol.EnrollRequest
		if err := json.Unmarshal(raw, &described); err != nil {
			t.Errorf("parse enrollment request: %v", err)
			return
		}
		enrolled <- described

		answer, err := json.Marshal(protocol.EnrollResponse{
			NodeID:     "nod_hub",
			Credential: "ndc_issued",
		})
		if err != nil {
			t.Errorf("encode enrollment response: %v", err)
			return
		}
		_ = ws.Write(r.Context(), websocket.MessageText, answer)
		if secret == "Bearer enr_token" {
			select {
			case <-reconnect:
			case <-r.Context().Done():
			}
			return
		}

		<-r.Context().Done()
	}))
	defer hub.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dir := t.TempDir()
	stdout := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, []string{
			"serve",
			"--addr", "127.0.0.1:0",
			"--credentials", filepath.Join(dir, "credentials.json"),
			"--project-dir", t.TempDir(),
			"--hub", hub.URL,
			"--enroll-token", "enr_token",
			"--name", "test node",
		}, stdout, io.Discard)
	}()

	select {
	case described := <-enrolled:
		if described.Name != "test node" {
			t.Errorf("name = %q, want %q", described.Name, "test node")
		}
		if described.Version != version {
			t.Errorf("version = %q, want %q", described.Version, version)
		}
	case <-time.After(testTimeout):
		t.Fatal("the node never enrolled")
	}

	// The credential lands beside the state file, because that directory is the
	// one an operator has to keep for the node to come back as itself.
	credentials := filepath.Join(dir, "credentials.json")
	waitForFile(t, credentials)

	saved, err := hublink.LoadCredentials(credentials)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if saved.Credential != "ndc_issued" {
		t.Errorf("saved credential = %q, want the issued one", saved.Credential)
	}

	// The node reconnects with the issued credential and describes itself again.
	close(reconnect)
	select {
	case described := <-enrolled:
		if described.Name != "test node" {
			t.Errorf("reconnect name = %q, want %q", described.Name, "test node")
		}
	case <-time.After(testTimeout):
		t.Fatal("the node never reconnected")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("run did not return after cancellation")
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("%s never appeared", path)
}

// get performs a GET and returns its status, decoding the body into `into` when
// the request succeeded.
func get(t *testing.T, url, token string, into any) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck // the status has already been read

	if resp.StatusCode == http.StatusOK && into != nil {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			t.Fatalf("decode body: %v", err)
		}
	}

	return resp.StatusCode
}

func TestResetDeletesTheCredential(t *testing.T) {
	dir := t.TempDir()
	credentials := filepath.Join(dir, "credentials.json")

	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write %s: %v", credentials, err)
	}

	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"reset", "--credentials", credentials, "--data-dir", t.TempDir()}, &stdout, io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}

	// Named as they go, because an operator running this wants to know what
	// went — and a path that was not there usually means a wrong flag.
	if !strings.Contains(stdout.String(), credentials) {
		t.Errorf("output = %q, want it to name what it deleted", stdout.String())
	}
}

// fakeReaper is a machine's sandbox resources without a runtime holding them:
// an inventory to hand over, the topics that were deleted, and a way to make
// one of them refuse.
type fakeReaper struct {
	owned   []vm.TopicResources
	deleted []vm.TopicResources
	refuse  map[string]error
}

func (f *fakeReaper) Inventory(context.Context) ([]vm.TopicResources, error) {
	return f.owned, nil
}

func (f *fakeReaper) Delete(_ context.Context, topic string, generation uint64) error {
	if err := f.refuse[topic]; err != nil {
		return err
	}
	f.deleted = append(f.deleted, vm.TopicResources{Topic: topic, Generation: generation})

	return nil
}

// TestResetReapsEverySandboxOnTheMachine is SBX-19's authoritative reset:
// startup deliberately deletes nothing, so this is the one thing that ever
// removes a topic's VM, its snapshot and the volume the runtime keeps under
// it. Every topic in the manager's own inventory goes, and the operator is
// told which identities went.
func TestResetReapsEverySandboxOnTheMachine(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	reaper := &fakeReaper{owned: []vm.TopicResources{
		{Topic: "tpc_live", Generation: 0, Sandbox: "distributed-topic-tpc_live"},
		{Topic: "tpc_archived", Generation: 0, Snapshot: "distributed-topic-tpc_archived"},
		{
			Topic: "tpc_both", Generation: 0,
			Sandbox:  "distributed-topic-tpc_both",
			Snapshot: "distributed-topic-tpc_both",
		},
		{Topic: "tpc_both", Generation: 1, Sandbox: "distributed-topic-tpc_both-g1"},
	}}

	var stdout bytes.Buffer
	if _, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), built(reaper), &stdout); err != nil {
		t.Fatalf("reset: %v", err)
	}

	want := []vm.TopicResources{
		{Topic: "tpc_live", Generation: 0},
		{Topic: "tpc_archived", Generation: 0},
		{Topic: "tpc_both", Generation: 0},
		{Topic: "tpc_both", Generation: 1},
	}
	if !reflect.DeepEqual(reaper.deleted, want) {
		t.Fatalf("deleted %v, want %v", reaper.deleted, want)
	}
	// An archived topic has no sandbox and a running one may have no snapshot:
	// both shapes are reaped, and both are named.
	for _, identity := range []string{
		"distributed-topic-tpc_live",
		"distributed-topic-tpc_archived",
		"distributed-topic-tpc_both",
		"distributed-topic-tpc_both",
		"distributed-topic-tpc_both-g1",
	} {
		if !strings.Contains(stdout.String(), identity) {
			t.Errorf("output = %q, want it to name %s", stdout.String(), identity)
		}
	}
	// And the credential still goes: the reap is beside the old behaviour, not
	// instead of it.
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}
}

// A reset that cannot reap everything fails loudly and names what is left
// (SBX-19). The topics that could go still go: an operator finishing the job
// by hand needs the short list, not all of it back.
func TestResetReportsTheResourcesItCouldNotReap(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	reaper := &fakeReaper{
		owned: []vm.TopicResources{
			{Topic: "tpc_stuck", Generation: 0, Sandbox: "distributed-topic-tpc_stuck"},
			{Topic: "tpc_fine", Generation: 0, Sandbox: "distributed-topic-tpc_fine"},
		},
		refuse: map[string]error{"tpc_stuck": errors.New("the VM would not stop")},
	}

	var stdout bytes.Buffer
	_, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), built(reaper), &stdout)
	if err == nil {
		t.Fatal("reset succeeded with a sandbox still on the machine, want a failure")
	}
	if !strings.Contains(err.Error(), "distributed-topic-tpc_stuck") {
		t.Errorf("error = %v, want it to name the resource that is still there", err)
	}
	if !strings.Contains(err.Error(), "the VM would not stop") {
		t.Errorf("error = %v, want it to carry why", err)
	}
	if !reflect.DeepEqual(reaper.deleted, []vm.TopicResources{{Topic: "tpc_fine", Generation: 0}}) {
		t.Errorf("deleted %v, want the sweep to have finished past the refusal", reaper.deleted)
	}
}

// A node built without the sandbox SDK never created a sandbox, and says so
// about its build rather than about this machine.
//
// The real newSandboxReaper, not a stand-in: this file compiles against the
// untagged build, which is the one whose honest answer is "there was never one
// to reap", and the point of the test is that this build still reaches that
// answer through the wiring the operator's command uses. A tagged build cannot
// answer this way — it can create sandboxes, so a runtime it cannot find is a
// refusal (reaper_test.go).
func TestResetSaysThisBuildNeverMadeASandbox(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	var stdout bytes.Buffer
	if _, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), newSandboxReaper, &stdout); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if !strings.Contains(stdout.String(), "nothing to reap") {
		t.Errorf("output = %q, want it to say there was nothing to reap", stdout.String())
	}
	// And it is the build that is named, not the machine. "No sandbox runtime
	// on this machine" was what this used to print, and it is a claim about a
	// disk this build never looked at.
	if !strings.Contains(stdout.String(), sandboxcap.UnsupportedBuildReason) {
		t.Errorf("output = %q, want it to name the build as the reason", stdout.String())
	}
}

// A sandbox-capable node that cannot reach its runtime must not report an empty
// machine. The reaper's construction is where that is decided, so a constructor
// that fails ends the reset — loudly, with its own sentence — and the sweep
// never runs.
//
// The identity still goes. An operator whose runtime is broken has to be able
// to de-enrol the node, and the failure they read is about the machine they
// still have to clean up rather than a refusal to do the half that worked.
func TestResetRefusesWhenTheReaperCannotBeBuilt(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	cannotLook := errors.New("this node cannot tell what sandboxes are on this machine")
	var stdout bytes.Buffer
	_, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), func(context.Context, setup.DataRoot) (sandboxReaper, error) {
		return nil, cannotLook
	}, &stdout)
	if !errors.Is(err, cannotLook) {
		t.Fatalf("reset = %v, want the reaper's own refusal", err)
	}
	if strings.Contains(stdout.String(), "nothing to reap") ||
		strings.Contains(stdout.String(), "no sandbox resources") {
		t.Errorf("output = %q, want no claim about a machine that was never listed", stdout.String())
	}
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived a reset whose reap failed: %v", credentials, err)
	}
}

// A scripted caller has to be able to tell "the identity is gone and your VMs
// are still here" from "nothing happened", and under --json a bare error
// document says neither. So the reset that deleted the credential and then
// could not sweep prints its result — with the refusal inside it — and still
// exits non-zero.
//
// Driven through the reset command itself rather than through reset(), because
// what is under test is the verb's output contract: which document reaches
// stdout, and whether the failure still fails. Not through run() — that wires
// the production newSandboxReaper, which on this build cannot fail — so run()'s
// own `!out.wrote` guard is checked here by asserting the flag it reads.
// TestJSONResetWithNoCredentialNamedIsAnOrdinaryError covers the other half of
// the contract through run() end to end.
func TestJSONResetReportsAnIdentityGoneAndAMachineNotSwept(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	var stdout bytes.Buffer
	cannotLook := errors.New("this node cannot tell what sandboxes are on this machine")
	out, err := runReset(t, &stdout, credentials, func(context.Context, setup.DataRoot) (sandboxReaper, error) {
		return nil, cannotLook
	})
	if err == nil {
		t.Fatal("reset succeeded with a machine it could not sweep")
	}
	// Non-zero exit is the half a script checks first, and it survives the
	// document being written.
	if !errors.Is(err, cannotLook) {
		t.Fatalf("reset = %v, want the reaper's own refusal", err)
	}

	var result resetResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout = %q, which is not the one JSON document --json promises: %v", stdout.String(), err)
	}
	if result.Credentials != credentials || !result.Deleted {
		t.Errorf("result = %+v, want it to say the credential is gone", result)
	}
	if result.Reaped {
		t.Errorf("result = %+v, want it to say the machine was not swept", result)
	}
	if !strings.Contains(result.Error, cannotLook.Error()) {
		t.Errorf("result.Error = %q, want the refusal that ended the reset", result.Error)
	}
	// One document, not two. run() adds an error document of its own for a
	// failing command that wrote nothing, and it decides that on out.wrote —
	// so the flag is asserted here rather than the absence of a second line
	// alone, which would still pass if the write had gone somewhere else.
	if !out.wrote {
		t.Error("the result was not recorded as written, so run() would append a second document")
	}
	if strings.Count(strings.TrimSpace(stdout.String()), "\n") != 0 {
		t.Errorf("stdout = %q, want exactly one JSON document", stdout.String())
	}
}

// A credential that was already gone is still a reset that went on to sweep, so
// a sweep that then fails owes the caller the same document with `deleted:
// false`. The distinction the caller needs is "was this machine touched", not
// "was a file removed", and this is the case where the two differ.
func TestJSONResetReportsAnUnsweptMachineWithNoCredentialToDelete(t *testing.T) {
	// Named but never created: the ErrNotExist arm.
	credentials := filepath.Join(t.TempDir(), "credentials.json")

	var stdout bytes.Buffer
	cannotLook := errors.New("this node cannot tell what sandboxes are on this machine")
	_, err := runReset(t, &stdout, credentials, func(context.Context, setup.DataRoot) (sandboxReaper, error) {
		return nil, cannotLook
	})
	if err == nil {
		t.Fatal("reset succeeded with a machine it could not sweep")
	}

	var result resetResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout = %q: %v", stdout.String(), err)
	}
	if result.Credentials != credentials || result.Deleted || result.Reaped {
		t.Errorf("result = %+v, want the credential named, nothing deleted and nothing reaped", result)
	}
	if !strings.Contains(result.Error, cannotLook.Error()) {
		t.Errorf("result.Error = %q, want the refusal that ended the reset", result.Error)
	}
}

// And the other side of the same contract: a reset that changed nothing on this
// machine prints the plain error document, because there is no half-done state
// to report and inventing one would tell a script the credential was considered.
func TestJSONResetWithNoCredentialNamedIsAnOrdinaryError(t *testing.T) {
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"--json", "reset", "--credentials", "", "--data-dir", t.TempDir()},
		&stdout, io.Discard); err == nil {
		t.Fatal("reset with empty --credentials succeeded")
	}

	var failure protocol.ErrorResponse
	if err := json.Unmarshal(stdout.Bytes(), &failure); err != nil {
		t.Fatalf("stdout = %q: %v", stdout.String(), err)
	}
	if failure.Error == "" {
		t.Errorf("stdout = %q, want the error document", stdout.String())
	}
	// Not a resetResult: a document with `deleted` in it would say this command
	// looked at a credential file, and it did not.
	if strings.Contains(stdout.String(), "deleted") {
		t.Errorf("stdout = %q, want no claim about a credential", stdout.String())
	}
}

// reset sweeps the runtime home under the node's configured data root, the
// one serve uses, and resolves it before the credential goes.
func TestResetSweepsTheConfiguredDataRoot(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	writeCredential := func() {
		t.Helper()
		if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func(m *machine) (setup.DataRoot, error) {
		t.Helper()
		writeCredential()
		var swept setup.DataRoot
		_, err := runResetOn(t, m, io.Discard, credentials, func(_ context.Context, root setup.DataRoot) (sandboxReaper, error) {
			swept = root
			return nil, nil
		})
		return swept, err
	}
	nodeEnv := func(m *machine, settings map[string]string) {
		t.Helper()
		path, err := m.host.EnvPath(setup.Node, setup.User)
		if err != nil {
			t.Fatal(err)
		}
		if err := setup.MergeEnv(path, settings); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("node.env alone", func(t *testing.T) {
		m := newTestMachine(t)
		configured := t.TempDir()
		nodeEnv(m, map[string]string{setup.DataDirEnv: configured})
		swept, err := sweep(m)
		if err != nil || string(swept) != configured {
			t.Fatalf("reset swept %q, %v; want the node.env root %s", swept, err, configured)
		}
	})
	t.Run("the environment over node.env", func(t *testing.T) {
		m := newTestMachine(t)
		nodeEnv(m, map[string]string{setup.DataDirEnv: t.TempDir()})
		exported := t.TempDir()
		t.Setenv(setup.DataDirEnv, exported)
		swept, err := sweep(m)
		if err != nil || string(swept) != exported {
			t.Fatalf("reset swept %q, %v; want the exported root %s", swept, err, exported)
		}
	})
	t.Run("nothing configured", func(t *testing.T) {
		m := newTestMachine(t)
		swept, err := sweep(m)
		if want := setup.DefaultDataRoot(m.host.Home); err != nil || swept != want {
			t.Fatalf("reset swept %q, %v; want the default %s", swept, err, want)
		}
	})
	t.Run("a relative root", func(t *testing.T) {
		m := newTestMachine(t)
		nodeEnv(m, map[string]string{setup.DataDirEnv: "relative"})
		if _, err := sweep(m); err == nil || !strings.Contains(err.Error(), setup.DataDirEnv) {
			t.Fatalf("reset with a relative data root: %v; want the requirement stated", err)
		}
		if _, err := os.Stat(credentials); err != nil {
			t.Fatalf("a refused reset deleted the credential: %v", err)
		}
	})
}

// runReset runs the real reset verb with --json, against a reaper constructor
// the test chooses. The command itself, not a copy of what its RunE does: what
// these tests are about is which document reaches stdout, and a test that
// rebuilt that decision would pass with the call site deleted.
func runReset(t *testing.T, stdout io.Writer, credentials string, newReaper reaperFor) (*output, error) {
	t.Helper()

	return runResetOn(t, newTestMachine(t), stdout, credentials, newReaper)
}

// runResetOn is runReset on a machine the test arranged: its units and its
// node.env, rather than whatever the machine running the suite has.
func runResetOn(t *testing.T, m *machine, stdout io.Writer, credentials string, newReaper reaperFor) (*output, error) {
	t.Helper()

	out := &output{stdout: stdout, json: true}
	cmd := newResetCommand(out, newReaper, m.host)
	cmd.SetArgs([]string{"--credentials", credentials})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true

	return out, cmd.ExecuteContext(t.Context())
}

// built hands reset a reaper that is already there, for the tests about the
// sweep rather than about reaching this machine's runtime.
func built(reaper sandboxReaper) reaperFor {
	return func(context.Context, setup.DataRoot) (sandboxReaper, error) { return reaper, nil }
}

// The path goes after --credentials, not after the word. Taking it as a positional
// would delete the default credential while the operator watched the path they
// named go untouched — and this is the one command here that destroys
// something.
func TestResetRefusesAPathItWasNotAskedFor(t *testing.T) {
	dir := t.TempDir()
	credentials := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	err := run(t.Context(), []string{"reset", credentials}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("reset with a stray argument succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "--credentials") {
		t.Errorf("error = %v, want it to say how to name the file", err)
	}

	// And nothing was deleted, here or anywhere else.
	if _, err := os.Stat(credentials); err != nil {
		t.Errorf("the named file was deleted anyway: %v", err)
	}
}

func TestResetRefusesAnEmptyCredentialPath(t *testing.T) {
	dir := t.TempDir()
	beside := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(beside, []byte("not this node's"), 0o600); err != nil {
		t.Fatalf("write %s: %v", beside, err)
	}

	t.Chdir(dir)

	err := run(t.Context(), []string{"reset", "--credentials", "", "--data-dir", t.TempDir()}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("reset with empty --credentials succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "--credentials") {
		t.Errorf("error = %v, want it to say how to name the file", err)
	}

	if _, err := os.Stat(beside); err != nil {
		t.Errorf("%s was deleted anyway: %v", beside, err)
	}
}

func TestResetSaysWhenThereWasNothingToDelete(t *testing.T) {
	var stdout bytes.Buffer
	credentials := filepath.Join(t.TempDir(), "nothing-here.json")

	if err := run(t.Context(), []string{"reset", "--credentials", credentials, "--data-dir", t.TempDir()}, &stdout, io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if !strings.Contains(stdout.String(), "nothing at "+credentials) {
		t.Errorf("output = %q, want it to say the file was not there", stdout.String())
	}
}

// The guest-facing listener is what a sandboxed topic's VM will reach, so it
// carries the guest routes and not the plane that opens terminals. Checked on a
// real second socket, because the whole point of the flag is that there are two.
func TestTheGuestListenerIsASecondSocketWithoutTheHubPlane(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdout := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, []string{
			"serve", "--addr", "127.0.0.1:0", "--guest-listener",
			"--credentials", filepath.Join(t.TempDir(), "credentials.json"),
			"--project-dir", t.TempDir(),
		}, stdout, io.Discard)
	}()

	main, token := stdout.waitForAnnouncement(t)
	guest := stdout.waitFor(t, guestLine)[1]

	if main == guest {
		t.Fatal("guest API did not get its own socket")
	}
	if status := get(t, "http://"+main+"/inventory", token, nil); status != http.StatusOK {
		t.Fatalf("hub inventory route is missing on the main listener: %d", status)
	}
	if status := get(t, "http://"+main+"/vault/profiles", token, nil); status != http.StatusNotFound {
		t.Errorf("vault route leaked onto the main listener: %d", status)
	}
	// GuestHandler mounts the bearer-authenticated guest routes. Inventory and
	// the removed session routes are absent (404), not registered behind a
	// bearer check (401).
	// This standalone node has no sandbox bearer; the valid topic-bearer matrix
	// is exercised by TestVaultGuestHTTPAndOperatorTerminalShareRuntimeAndTopicAuthority.
	// Both guest families are mapped by the runtime to this IPv4 listener.
	host, _, err := net.SplitHostPort(guest)
	if err != nil {
		t.Fatalf("guest address %q: %v", guest, err)
	}
	if host != "127.0.0.1" {
		t.Fatalf("guest listener host = %q, want IPv4 loopback", host)
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: testTimeout}
	t.Cleanup(client.CloseIdleConnections)
	for _, credential := range []struct{ name, bearer string }{
		{"none", ""}, {"hub", token}, {"unissued vault", "vlt_unissued"},
	} {
		for _, route := range []struct {
			path   string
			status int
		}{
			{"/inventory", http.StatusNotFound},
			{"/session", http.StatusNotFound},
			{"/vault/profiles", http.StatusUnauthorized},
		} {
			if status := get(t, "http://"+guest+route.path, credential.bearer, nil); status != route.status {
				t.Errorf("guest GET %s with %s credential = %d, want %d", route.path, credential.name, status, route.status)
			}
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+guest+"/vault/token", strings.NewReader(`{"grantId":"grant_probe"}`))
		if err != nil {
			t.Fatal(err)
		}
		if credential.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+credential.bearer)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
		if response.StatusCode != http.StatusUnauthorized {
			t.Errorf("guest POST /vault/token with %s credential = %d, want 401", credential.name, response.StatusCode)
		}
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("run did not return after cancellation")
	}
}

// And without the flag there is no second socket at all. A default that quietly
// listened somewhere would be the feature shipping to every node that never
// asked for it.
//
// Read off the announcement, which is where the daemon says what it brought up
// and is written in one call: the line arrives whole, so a guest listener that
// had been started would already be in what was read, and its absence here is
// not merely a line that has not been printed yet.
func TestWithoutTheFlagNothingElseListens(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdout := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, []string{
			"serve", "--addr", "127.0.0.1:0",
			"--credentials", filepath.Join(t.TempDir(), "credentials.json"),
			"--project-dir", t.TempDir(),
		}, stdout, io.Discard)
	}()

	// The precondition: something was announced, so the absence below is a node
	// that came up without a guest listener rather than a node that has not come
	// up at all.
	stdout.waitForAnnouncement(t)

	if strings.Contains(stdout.seen.String(), "guest API") {
		t.Errorf("the daemon announced a guest listener nobody asked for: %q", stdout.seen.String())
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("run did not return after cancellation")
	}
}

// The cold start the packaged smoke's predecessor found, installing the node
// on a machine nobody had enrolled.
//
// `~/.distributed` is made by enrolling, and enrolling goes through a daemon
// that is already running — so on a machine nobody has enrolled yet the daemon
// is what meets the empty directory. A sandbox-capable build binds its OAuth
// grant broker there before anything else, and until it made the directory
// itself that bind failed with `no such file or directory`: five restarts in six
// seconds, and then systemd gave up on the unit permanently.
//
// The whole sequence a sandbox-capable serve runs, on a real temporary machine
// and through the function serve calls: the directory, the catalog a fresh
// machine has no file for, the store, the socket, and the sentinels.
//
// Not through `serve` itself, and that is a real limit on what this proves. The
// block is behind the sandbox build tags and only runs when a sandbox manager
// was built, which needs the SDK compiled in and the runtime provisioned on the
// machine — so a test that called `serve` would take the nil path and assert
// nothing. That the daemon reaches this is the packaged smoke's
// (`make e2e-sandbox-package`), which installs the package on a fresh machine
// and starts its unit.
func TestASandboxCapableNodeMakesTheStateDirectoryItBindsIn(t *testing.T) {
	// Keep the fixture name short: t.TempDir includes this test's full name,
	// leaving too little Unix socket path space when TMPDIR is nested.
	home, err := os.MkdirTemp("", "node-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	credentialPath := filepath.Join(home, ".distributed", "credentials.json")
	stateDir := filepath.Dir(credentialPath)

	// The precondition, asserted rather than assumed: nothing has made it, so a
	// pass here cannot be a directory that was already there.
	if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lstat %s = %v, want it to be absent before the daemon starts", stateDir, err)
	}

	made, err := nodeStateDir(credentialPath)
	if err != nil {
		t.Fatalf("nodeStateDir(%s): %v", credentialPath, err)
	}
	if made != stateDir {
		t.Fatalf("nodeStateDir made %s, want the credential's own directory %s", made, stateDir)
	}

	// 0700, because the credential and the grant sentinels live here and nobody
	// else on the machine has business reading them.
	info, err := os.Lstat(stateDir)
	if err != nil {
		t.Fatalf("lstat %s: %v", stateDir, err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("%s is %v, want a 0700 directory", stateDir, info.Mode())
	}

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	grants, err := oauthgrant.NewStore(catalog, home, nil)
	if err != nil {
		t.Fatalf("grant store: %v", err)
	}

	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}

	minted, err := oauthgrant.NewMintStore(stateDir)
	if err != nil {
		t.Fatalf("minted secret store: %v", err)
	}

	// The call that failed on the real machine.
	broker, err := oauthgrant.Listen(t.Context(), filepath.Join(stateDir, oauthgrant.SocketName), grants, sentinels, minted)
	if err != nil {
		t.Fatalf("oauth grant broker: %v", err)
	}
	t.Cleanup(func() { _ = broker.Close() })

	// A second start finds it there and takes it as it is, which is every start
	// after the first. The socket above is still bound in it, so a start that
	// remade or replaced the directory would be losing what is already there.
	if _, err := nodeStateDir(credentialPath); err != nil {
		t.Fatalf("nodeStateDir on the second start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, oauthgrant.SocketName)); err != nil {
		t.Errorf("the broker socket did not survive a second start: %v", err)
	}
}

// And what it refuses. A path that is not a plain directory of the node's own is
// a path somebody else has arranged, on a machine where the daemon's own user is
// the one arbitrary agent programs run as — and the shared helper is reached as
// root by `sudo distributed-node enroll`, where following it would hand root's
// authority over whatever it points at. Each one stops with the path named
// rather than being worked around.
func TestTheStateDirectoryIsNotFollowedOrWrittenThrough(t *testing.T) {
	elsewhere := t.TempDir()

	linked := filepath.Join(t.TempDir(), ".distributed")
	if err := os.Symlink(elsewhere, linked); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	file := filepath.Join(t.TempDir(), ".distributed")
	if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}

	for _, hostile := range []struct {
		what string
		path string
		says string
	}{
		{what: "a symbolic link", path: linked, says: "symbolic link"},
		{what: "a file", path: file, says: "not a directory"},
	} {
		// Through what the daemon calls, with the credential where it would be.
		dir, err := nodeStateDir(filepath.Join(hostile.path, "credentials.json"))
		if err == nil {
			t.Errorf("the daemon accepted %s at %s as its state directory", hostile.what, hostile.path)
			continue
		}
		if dir != "" {
			t.Errorf("nodeStateDir returned %s for %s", dir, hostile.what)
		}
		if !strings.Contains(err.Error(), hostile.path) {
			t.Errorf("error for %s does not name the path: %v", hostile.what, err)
		}
		if !strings.Contains(err.Error(), hostile.says) {
			t.Errorf("error for %s does not say what it found: %v", hostile.what, err)
		}
	}

	// And the directory the link pointed at is untouched: nothing was created
	// through it, and it was not replaced.
	entries, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatalf("read %s: %v", elsewhere, err)
	}
	if len(entries) != 0 {
		t.Errorf("%s gained %d entries through the link", elsewhere, len(entries))
	}
}

// The node's children see the runtime home the node chose — only where VMs
// live in it — never one the daemon inherited.
func TestNodeEnvironNamesOnlyTheNodesRuntimeHome(t *testing.T) {
	base := []string{"PATH=/usr/bin", setup.RuntimeHomeEnv + "=/home/op/.microsandbox", "HOME=/home/op"}

	capable := nodeEnviron(base, "/data/runtime")
	if !slices.Contains(capable, setup.RuntimeHomeEnv+"=/data/runtime") || slices.Contains(capable, setup.RuntimeHomeEnv+"=/home/op/.microsandbox") {
		t.Fatalf("sandbox-capable environment = %v, want only the node's runtime home", capable)
	}
	without := nodeEnviron(base, "")
	for _, entry := range without {
		if strings.HasPrefix(entry, setup.RuntimeHomeEnv+"=") {
			t.Fatalf("environment without sandbox support kept %s", entry)
		}
	}
	if !slices.Contains(without, "PATH=/usr/bin") || !slices.Contains(without, "HOME=/home/op") {
		t.Fatalf("environment lost unrelated entries: %v", without)
	}
}

// With --service system and no --credentials, reset deletes the system daemon's
// credential under its home, as enroll writes it, and sweeps that daemon's data
// root — not root's own ~/.distributed.
func TestResetServiceSystemResolvesTheSystemDaemonsCredentialAndDataRoot(t *testing.T) {
	// The invoking user's home, which a wrong default would delete from.
	t.Setenv("HOME", t.TempDir())

	m := newTestMachine(t)
	daemonHome, err := daemonHome(m.host, setup.System)
	if err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(daemonHome, ".distributed", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(credentials), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var swept setup.DataRoot
	out := &output{stdout: io.Discard, json: true}
	cmd := newResetCommand(out, func(_ context.Context, root setup.DataRoot) (sandboxReaper, error) {
		swept = root
		return nil, nil
	}, m.host)
	cmd.SetArgs([]string{"--service", "system"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if _, err := os.Stat(credentials); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the system daemon's credential is still there: %v", err)
	}
	if want := setup.DefaultDataRoot(daemonHome); swept != want {
		t.Errorf("reset swept %q, want the system daemon's %s", swept, want)
	}
}

// --data-dir alone names what reset sweeps outright: no daemon is chosen and
// none of its configuration read, so a machine whose service cannot be
// resolved still resets. The credential is this shell's DISTRIBUTED_CREDENTIALS.
func TestResetWithADataDirAloneConsultsNoService(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISTRIBUTED_CREDENTIALS", credentials)
	dataDir := t.TempDir()

	var asked [][]string
	host := setup.Host{
		Root: t.TempDir(), Home: t.TempDir(), GOOS: "linux",
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			asked = append(asked, append([]string{name}, args...))
			return "", errors.New("systemctl is not available")
		},
	}

	var swept setup.DataRoot
	out := &output{stdout: io.Discard, json: true}
	cmd := newResetCommand(out, func(_ context.Context, root setup.DataRoot) (sandboxReaper, error) {
		swept = root
		return nil, nil
	}, host)
	cmd.SetArgs([]string{"--data-dir", dataDir})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if len(asked) != 0 {
		t.Errorf("reset asked the service manager %v", asked)
	}
	if _, err := os.Stat(credentials); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the credential is still there: %v", err)
	}
	want, err := setup.ResolveDataRoot(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if swept != want {
		t.Errorf("reset swept %q, want %q", swept, want)
	}
}

// Reset run as root for the system daemon drops to the account that owns that
// daemon's home. Root is injected as the caller, so the test's own account
// stands in for the daemon's; with no home there is nobody to drop to.
func TestResetTargetNamesTheOwnerOfTheSystemDaemonsHome(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the test's account must differ from the injected root caller")
	}
	for _, tc := range []struct {
		name   string
		exists bool
	}{
		{"another account's home", true},
		{"no home", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMachine(t)
			root := 0
			m.host.Euid = &root
			home, err := daemonHome(m.host, setup.System)
			if err != nil {
				t.Fatal(err)
			}
			var want *hublink.Ownership
			if tc.exists {
				if err := os.MkdirAll(home, 0o700); err != nil {
					t.Fatal(err)
				}
				var stat syscall.Stat_t
				if err := syscall.Stat(home, &stat); err != nil {
					t.Fatal(err)
				}
				want = &hublink.Ownership{UID: int(stat.Uid), GID: int(stat.Gid)}
			}

			target, err := resetTargetFor(t.Context(), m.host, setup.System, "", "", false)
			if err != nil {
				t.Fatalf("resetTargetFor: %v", err)
			}
			if (target.owner == nil) != (want == nil) || (want != nil && *target.owner != *want) {
				t.Errorf("owner = %+v, want %+v", target.owner, want)
			}
		})
	}
}

// A home root owns needs no drop when root runs reset: "/" is root's on every
// machine this runs on, and a test cannot make another root-owned directory.
func TestResetTargetDropsNothingForARootOwnedHome(t *testing.T) {
	owner, err := ownerOf(string(filepath.Separator), 0)
	if err != nil {
		t.Fatal(err)
	}
	if owner != nil {
		t.Errorf("a root-owned home names owner %+v for root, want none", owner)
	}
}
