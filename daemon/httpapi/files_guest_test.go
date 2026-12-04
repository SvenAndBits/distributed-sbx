package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// recordingFiles is a guest backend that writes down what it was asked and
// answers a recognisable listing, so a wire test can tell the guest's answer
// from anything read off this machine's disk.
type recordingFiles struct {
	mu    sync.Mutex
	calls []fileCall
	moves []string

	// moveErr, when set, is what Move fails with — a guest backend refusing a
	// destination, so a wire test can see which status the handler maps a
	// files sentinel onto.
	moveErr error

	// headErr, when set, is what Head fails with: the guest saying the file
	// is not tracked at HEAD, which the head route has to answer as a 404.
	headErr error

	// writeErr, when set, is what Write fails with — moveErr's twin for the
	// route with a precondition on it.
	writeErr error

	// wrote is the version Write answers for what it landed.
	wrote string

	// etags is every etag the write route handed the guest, in order: the
	// precondition as the backend receives it, which is the half no fileCall
	// carries.
	etags        []string
	rangeErr     error
	clipboardDir string
}

func (r *recordingFiles) WriteClipboardImage(_ context.Context, ext string, content []byte) (string, error) {
	at := filepath.Join(r.clipboardDir, "clipboard"+ext)
	if err := os.WriteFile(at, content, 0o600); err != nil {
		return "", err
	}
	return at, nil
}

func (r *recordingFiles) PinPath(context.Context, string, string) (files.PinnedPath, error) {
	panic("not called")
}

func (r *recordingFiles) ResolvePath(_ context.Context, _, p string) (string, error) {
	return p, nil
}

func (r *recordingFiles) StatRange(context.Context, string, string) (files.RangeInfo, error) {
	return files.RangeInfo{Size: int64(len("guest bytes"))}, nil
}

func (r *recordingFiles) OpenRange(_ context.Context, _, _ string, offset, length int64) (io.ReadCloser, error) {
	if r.rangeErr != nil {
		return nil, r.rangeErr
	}
	return io.NopCloser(strings.NewReader("guest bytes"[offset : offset+length])), nil
}

func TestGuestFileRangeMissingMtimeAndAgentRefusal(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			backend := &recordingFiles{}
			if refusal {
				backend.rangeErr = fmt.Errorf("open range in sandbox: unknown request fs_read_range_stream; offset reads require the current guest agent")
			}
			server, topic := guestFilesAPI(t, backend)
			for _, validator := range []string{"", `"stat-1-b-123"`} {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+fileURL("/files/content", "/workspace", "/workspace/a", "topic", topic), nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+testToken)
				req.Header.Set("Range", "bytes=2-5")
				req.Header.Set("If-Range", validator)
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case validator != "":
					if resp.StatusCode != http.StatusOK || string(body) != "guest bytes" {
						t.Fatalf("stale If-Range: %d %s", resp.StatusCode, body)
					}
				case refusal:
					if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "current guest agent") {
						t.Fatalf("old agent: %d %s", resp.StatusCode, body)
					}
				default:
					if resp.StatusCode != http.StatusPartialContent || string(body) != "est " || resp.Header.Get("ETag") != "" || resp.Header.Get("Last-Modified") != "" {
						t.Fatalf("missing mtime: %d %v %s", resp.StatusCode, resp.Header, body)
					}
				}
			}
		})
	}
}

func guestFilesStamp(t *testing.T, checkout string) *protocol.EffectiveSandboxConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(checkout, ".distributed", "sandbox.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	hash, err := sandbox.RuntimeConfigHash(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &protocol.EffectiveSandboxConfig{YAML: raw, RuntimeConfigHash: hash}
}

type fileCall struct {
	op, root, path string
}

func (r *recordingFiles) Create(_ context.Context, root, path string, dir bool) error {
	r.record(fmt.Sprintf("create:%t", dir), root, path)
	return nil
}

func (r *recordingFiles) record(op, root, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fileCall{op: op, root: root, path: path})
}

func (r *recordingFiles) recorded() []fileCall {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]fileCall{}, r.calls...)
}

func (r *recordingFiles) List(_ context.Context, root, path string) (protocol.FileList, error) {
	r.record("list", root, path)

	return protocol.FileList{Entries: []protocol.FileEntry{{Name: "from-the-guest.txt"}}}, nil
}

func (r *recordingFiles) Open(_ context.Context, root, path string) (io.ReadCloser, int64, error) {
	r.record("open", root, path)
	content := "guest bytes"

	return io.NopCloser(strings.NewReader(content)), int64(len(content)), nil
}

// Head answers bytes no working copy could have, so a wire test can tell the
// committed face from the file itself.
func (r *recordingFiles) Head(_ context.Context, root, path string) (io.ReadCloser, int64, error) {
	r.record("head", root, path)
	if r.headErr != nil {
		return nil, 0, r.headErr
	}
	content := "guest bytes at HEAD"

	return io.NopCloser(strings.NewReader(content)), int64(len(content)), nil
}

func (r *recordingFiles) Token(_ context.Context, root, path string) (string, error) {
	r.record("token", root, path)
	return files.ContentToken([]byte("guest bytes")), nil
}

func (r *recordingFiles) Write(
	_ context.Context, root, path string, body io.Reader, _ bool, etag string,
) (string, error) {
	r.record("write", root, path)
	r.mu.Lock()
	r.etags = append(r.etags, etag)
	r.mu.Unlock()

	if _, err := io.Copy(io.Discard, body); err != nil {
		return "", err
	}
	if r.writeErr != nil {
		return "", r.writeErr
	}
	return r.wrote, nil
}

func (r *recordingFiles) Delete(_ context.Context, root, path string, _ bool) error {
	r.record("delete", root, path)

	return nil
}

func (r *recordingFiles) Move(_ context.Context, root, path, to string, _ bool) error {
	r.record("move", root, path)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves = append(r.moves, to)

	return r.moveErr
}

// preconditions is what the write route handed the guest as its etag.
func (r *recordingFiles) preconditions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string{}, r.etags...)
}

// destinations is what the move route handed the guest as its `to`, which is
// the half no fileCall carries.
func (r *recordingFiles) destinations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string{}, r.moves...)
}

// readySandbox is the shared ready sandbox manager: every topic has a running
// VM, argv runs on this machine and the file browser lands on Files.
type readySandbox = nodetest.ReadySandbox

// guestFilesAPI is the REST surface over a node whose sandbox manager is the
// ready fake above, with the topic's VM already reattached — the state a
// sandboxed topic is in once its preparation finished.
func guestFilesAPI(t *testing.T, backend node.GuestFiles) (*httptest.Server, string) {
	t.Helper()

	const topic = "tpc_guest_files_api"
	api := nodeAPI(t, nil)
	api.Node.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	api.Node.UseSandbox(readySandbox{Files: backend, Topics: []string{topic}}, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Repo: "acme/widgets", Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	if err := api.Node.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	checkout := checkoutOf(t, t.TempDir(), "widgets", "# sandboxed\n")
	stamp := guestFilesStamp(t, checkout)
	// readySandbox reattaches legacy generation-zero resources; the reconnect
	// metadata and the following launch must name that same generation.
	inventory := api.Node.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 0, Dir: checkout, EffectiveSandboxConfig: stamp}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceLegacy {
		t.Fatalf("reconnect did not identify the legacy guest fixture: %+v", inventory)
	}
	return server, topic
}

// A file request in a sandboxed topic is answered from the
// guest backend, and a guest-rooted request reaches it with root and path
// exactly as the client sent them.
func TestASandboxedTopicsFilesComeFromTheGuest(t *testing.T) {
	backend := &recordingFiles{}
	server, topic := guestFilesAPI(t, backend)

	var list protocol.FileList
	decodeBody(t,
		do(t, server, http.MethodGet,
			fileURL("/files", "/workspace/widgets", "/workspace/widgets/pkg",
				"topic", topic),
			nil),
		http.StatusOK, &list)

	if len(list.Entries) != 1 || list.Entries[0].Name != "from-the-guest.txt" {
		t.Fatalf("listing = %+v, want the guest backend's answer", list.Entries)
	}
	calls := backend.recorded()
	if len(calls) != 1 || calls[0] != (fileCall{op: "list", root: "/workspace/widgets", path: "/workspace/widgets/pkg"}) {
		t.Errorf("the guest backend saw %+v, want one list with the request's own root and path", calls)
	}
}

// A request for a topic this node holds no preparation record for is refused
// rather than answered from the node's own disk: the VM was reaped or the node
// was reinstalled, and the operator asking to see a guest's workspace must not
// be handed the machine's copy of the checkout.
func TestASandboxedTopicWithNoRecordIsRefused(t *testing.T) {
	server := api(t)
	root := t.TempDir()

	resp := do(t, server, http.MethodGet,
		fileURL("/files", root, root, "topic", "tpc_lost"), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("GET /files for a sandboxed topic with no record = %d, want 400", resp.StatusCode)
	}
}

// deferredGuestFilesAPI is guestFilesAPI's sibling where lifecycle preparation
// records the topic's host checkout before a terminal is opened.
func deferredGuestFilesAPI(t *testing.T, backend *recordingFiles) (*httptest.Server, string) {
	t.Helper()

	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/widgets"}
	source := &protocol.RepositorySource{SSHCloneURL: "git@github.com:acme/widgets.git", HTTPSCloneURL: "https://github.com/acme/widgets.git"}
	api := nodeAPI(t, nil)
	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	api.Node.UseSandbox(readySandbox{Files: backend}, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Project: project, Source: source, Repo: project.Namespace, Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	useSandboxOAuth(t, api.Node)
	api.Node.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)

	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	checkout := checkoutOf(t, t.TempDir(), "widgets", "# sandboxed\n")
	lifecycle := command(checkout, "opn_deferred_files", protocol.OperationPrepare)
	lifecycle.Project, lifecycle.Repo = project, project.Namespace
	lifecycle.Source = source
	lifecycle.TopicID = "tpc_deferred_files"

	// The checkout's config declares no image, so the hub's pin is what boots.
	lifecycle.ImageTag = "2.1.0"
	lifecycle.EffectiveSandboxConfig = guestFilesStamp(t, checkout)
	if err := api.Node.AcceptLifecycleCommand(lifecycle); err != nil {
		t.Fatalf("accept lifecycle preparation: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		prep, ok := api.Node.TopicPreparation("tpc_deferred_files")
		if ok && prep.Status == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lifecycle preparation did not reach ready: %+v", prep)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return server, checkout
}

// useSandboxOAuth is the OAuth wiring every sandbox-capable node has:
// distributed-node builds the sentinel and mint stores and opens the broker
// socket whenever it has a sandbox manager at all, so "can sandbox, cannot
// broker" is a shape production never takes. A topic composes the logins its
// harnesses sign in through, so a preparation that gets as far as a VM needs
// it.
func useSandboxOAuth(t *testing.T, n *node.Node) {
	t.Helper()

	dir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(dir)
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}
	minted, err := oauthgrant.NewMintStore(dir)
	if err != nil {
		t.Fatalf("mint store: %v", err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(dir, "oauth.sock"), nil, minted)
}

// Move and create land on the guest for a sandboxed topic, and a guest-rooted
// request reaches it with root, path and the destination exactly as sent.
func TestMoveAndCreateReachTheGuest(t *testing.T) {
	backend := &recordingFiles{}
	server, topic := guestFilesAPI(t, backend)

	if resp := do(t, server, http.MethodPost,
		fileURL("/files/move", "/workspace/widgets", "/workspace/widgets/a.txt",
			"to", "/workspace/widgets/pkg/a.txt", "topic", topic),
		nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /files/move = %d, want 204", resp.StatusCode)
	}
	if resp := do(t, server, http.MethodPost,
		fileURL("/files/create", "/workspace/widgets", "/workspace/widgets/docs",
			"dir", "true", "topic", topic),
		nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /files/create = %d, want 204", resp.StatusCode)
	}

	want := []fileCall{
		{op: "move", root: "/workspace/widgets", path: "/workspace/widgets/a.txt"},
		{op: "create:true", root: "/workspace/widgets", path: "/workspace/widgets/docs"},
	}
	if calls := backend.recorded(); !slices.Equal(calls, want) {
		t.Errorf("the guest backend saw %+v, want %+v", calls, want)
	}
	if dest := backend.destinations(); !slices.Equal(dest, []string{"/workspace/widgets/pkg/a.txt"}) {
		t.Errorf("the guest backend was moved to %v, want the request's own destination", dest)
	}
}

func TestCreateValidatesBeforeReaimingIntoGuest(t *testing.T) {
	backend := &recordingFiles{}
	server, checkout := deferredGuestFilesAPI(t, backend)
	for _, suffix := range []string{"/a/../new.txt", "/./new.txt"} {
		resp := do(t, server, http.MethodPost,
			fileURL("/files/create", checkout, checkout+suffix,
				"topic", "tpc_deferred_files"), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("traversal = %d", resp.StatusCode)
		}
	}
	resp := do(t, server, http.MethodPost,
		fileURL("/files/create", checkout, filepath.Join(checkout, "notes", "new.txt"),
			"topic", "tpc_deferred_files"), nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("new file = %d", resp.StatusCode)
	}
	clone := filepath.Base(checkout)
	want := []fileCall{{op: "create:false", root: clone, path: filepath.Join(clone, "notes", "new.txt")}}
	if calls := backend.recorded(); !slices.Equal(calls, want) {
		t.Fatalf("guest calls = %v, want %v", calls, want)
	}
}

// A move whose root is still the topic's host checkout — the state before the
// in-guest harness has reported where it is — reaches the guest with all
// three paths re-aimed at the clone. One host path among two guest ones would
// be a move out of the workspace the guest refuses for the wrong reason.
func TestAMovesDestinationIsReaimedIntoTheGuestToo(t *testing.T) {
	backend := &recordingFiles{}
	server, checkout := deferredGuestFilesAPI(t, backend)

	if resp := do(t, server, http.MethodPost,
		fileURL("/files/move", checkout, filepath.Join(checkout, "a.txt"),
			"to", filepath.Join(checkout, "docs", "a.txt"),
			"topic", "tpc_deferred_files"),
		nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /files/move = %d, want 204", resp.StatusCode)
	}

	clone := filepath.Base(checkout)
	want := fileCall{op: "move", root: clone, path: filepath.Join(clone, "a.txt")}
	if calls := backend.recorded(); len(calls) != 1 || calls[0] != want {
		t.Fatalf("the guest backend saw %+v, want %+v", calls, want)
	}
	if dest, wanted := backend.destinations(), filepath.Join(clone, "docs", "a.txt"); len(dest) != 1 || dest[0] != wanted {
		t.Errorf("the guest was moved to %v, want the re-aimed %q", dest, wanted)
	}
}

// A guest backend's refusal reaches the operator as a conflict: the
// directory-destination rule is the backend's, and the handler maps its
// sentinel to 409.
func TestAGuestMoveRefusalIsAConflict(t *testing.T) {
	backend := &recordingFiles{
		moveErr: fmt.Errorf("%q is a directory: %w", "/workspace/widgets/docs", files.ErrExists),
	}
	server, topic := guestFilesAPI(t, backend)

	var refusal protocol.ErrorResponse
	decodeBody(t, do(t, server, http.MethodPost,
		fileURL("/files/move", "/workspace/widgets", "/workspace/widgets/a.txt",
			"to", "/workspace/widgets/docs", "topic", topic),
		nil), http.StatusConflict, &refusal)
	if refusal.Error == "" {
		t.Error("the 409 carried no message")
	}
}

// A sandboxed read's ETag is the guest's own token, and the save that names
// it reaches the guest with that token unwrapped from the header's quotes.
func TestASandboxedReadAnswersTheGuestsTokenAndTheSaveCarriesItBack(t *testing.T) {
	backend := &recordingFiles{
		wrote: files.ContentToken([]byte("an edit")),
	}
	server, topic := guestFilesAPI(t, backend)

	served := do(t, server, http.MethodGet,
		fileURL("/files/content", "/workspace/widgets", "/workspace/widgets/a.txt",
			"topic", topic), nil)
	if served.StatusCode != http.StatusOK {
		t.Fatalf("GET content = %d, want 200", served.StatusCode)
	}
	etag := served.Header.Get("ETag")
	token := files.ContentToken([]byte("guest bytes"))
	if etag != `"`+token+`"` {
		t.Fatalf("ETag = %q, want the guest's token quoted", etag)
	}

	saved := upload(t, server,
		fileURL("/files", "/workspace/widgets", "/workspace/widgets/a.txt",
			"etag", etag, "topic", topic), "an edit")
	if saved.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT = %d, want 204", saved.StatusCode)
	}
	if got := backend.preconditions(); len(got) != 1 || got[0] != token {
		t.Errorf("the guest backend saw etags %q, want just the unquoted token", got)
	}
	// The write answers the version the guest backend reported for what it
	// landed — the backend's own answer, not a second call from the route.
	if got := saved.Header.Get("ETag"); got != `"`+backend.wrote+`"` {
		t.Errorf("the PUT answered ETag %q, want the version the guest wrote %q", got, backend.wrote)
	}

	// The read hashes the one opened stream; the write returns its own token.
	calls := backend.recorded()
	wantOps := []string{"open", "write"}
	if len(calls) != len(wantOps) {
		t.Fatalf("the guest backend saw %+v, want %v", calls, wantOps)
	}
	for i, op := range wantOps {
		if calls[i].op != op {
			t.Errorf("call %d was %q, want %q", i, calls[i].op, op)
		}
	}
}

// A guest backend refusing a precondition is a 412 over the wire, message and
// all.
func TestAGuestStaleSaveIsAPreconditionFailure(t *testing.T) {
	backend := &recordingFiles{
		writeErr: files.Stale("/workspace/widgets/a.txt", "1700000000999999999-14"),
	}
	server, topic := guestFilesAPI(t, backend)

	var refusal protocol.StaleFile
	decodeBody(t, upload(t, server,
		fileURL("/files", "/workspace/widgets", "/workspace/widgets/a.txt",
			"etag", `"1700000000123456789-11"`, "topic", topic),
		"an edit"), http.StatusPreconditionFailed, &refusal)
	if refusal.ETag != `"1700000000999999999-14"` {
		t.Errorf("the 412 named version %q, want the one the guest reported", refusal.ETag)
	}
	if !strings.Contains(refusal.Error, "1700000000999999999-14") {
		t.Errorf("the 412 said %q, which does not name the token the guest reported", refusal.Error)
	}
}

// A guest backend refusing a save onto a symlink is a 400 naming the target.
func TestAGuestSymlinkSaveIsRefusedWithItsTarget(t *testing.T) {
	backend := &recordingFiles{
		writeErr: files.Symlink("/workspace/widgets/a.txt",
			"/workspace/widgets/vendor/a.txt"),
	}
	server, topic := guestFilesAPI(t, backend)

	var refusal protocol.ErrorResponse
	decodeBody(t, upload(t, server,
		fileURL("/files", "/workspace/widgets", "/workspace/widgets/a.txt",
			"etag", `"1700000000123456789-11"`, "topic", topic),
		"an edit"), http.StatusBadRequest, &refusal)
	if !strings.Contains(refusal.Error, "/workspace/widgets/vendor/a.txt") {
		t.Errorf("the refusal %q does not name the link's target", refusal.Error)
	}
}

// The head route lands on the guest for a sandboxed topic, with root and path
// exactly as sent, and the bytes it answers are the guest's — a sandboxed
// topic's Changes face compares two guest faces of a file, never the host's
// copy of the checkout with the guest's.
func TestTheHeadRouteReachesTheGuest(t *testing.T) {
	backend := &recordingFiles{}
	server, topic := guestFilesAPI(t, backend)

	resp := do(t, server, http.MethodGet,
		fileURL("/files/head", "/workspace/widgets", "/workspace/widgets/notes.txt",
			"topic", topic),
		nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /files/head = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	if string(body) != "guest bytes at HEAD" {
		t.Errorf("body = %q, want the guest backend's committed answer", body)
	}

	want := fileCall{op: "head", root: "/workspace/widgets", path: "/workspace/widgets/notes.txt"}
	if calls := backend.recorded(); len(calls) != 1 || calls[0] != want {
		t.Errorf("the guest backend saw %+v, want %+v", calls, want)
	}
}

// A guest saying the file is not tracked at HEAD reaches the operator as a
// 404 carrying the guest's own sentence.
func TestAGuestUntrackedFileIsA404(t *testing.T) {
	backend := &recordingFiles{
		headErr: fmt.Errorf("%q is not tracked at HEAD: %w",
			"/workspace/widgets/fresh.txt", files.ErrNotFound),
	}
	server, topic := guestFilesAPI(t, backend)

	resp := do(t, server, http.MethodGet,
		fileURL("/files/head", "/workspace/widgets", "/workspace/widgets/fresh.txt",
			"topic", topic),
		nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /files/head for an untracked guest file = %d, want 404", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the refusal: %v", err)
	}
	if !strings.Contains(string(body), "not tracked at HEAD") {
		t.Errorf("the refusal said %s, want the guest's own sentence", body)
	}
}

// hostShell runs a guest script on this machine, which is where the readySandbox
// fake runs every guest argv.
type hostShell struct{}

func (hostShell) Run(ctx context.Context, script, cwd string, env map[string]string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), 0, err
}

// Every file route names the topic whose guest answers it; a request without
// one is refused rather than answered from this machine's files.
func TestAFileRequestWithoutATopicIsRefused(t *testing.T) {
	server := api(t)
	root := t.TempDir()
	for _, request := range []struct{ method, target string }{
		{http.MethodGet, fileURL("/files", root, root)},
		{http.MethodGet, fileURL("/files/content", root, filepath.Join(root, "a.txt"))},
		{http.MethodGet, fileURL("/files/head", root, filepath.Join(root, "a.txt"))},
		{http.MethodDelete, fileURL("/files", root, filepath.Join(root, "a.txt"))},
		{http.MethodPost, fileURL("/files/move", root, filepath.Join(root, "a.txt"), "to", filepath.Join(root, "b.txt"))},
		{http.MethodPost, fileURL("/files/create", root, filepath.Join(root, "docs"), "dir", "true")},
	} {
		resp := do(t, server, request.method, request.target, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %s without a topic = %d, want 400", request.method, request.target, resp.StatusCode)
		}
	}
}
